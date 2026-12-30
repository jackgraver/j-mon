package view

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"j-mon/internal/problems"
	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

func decode(t *testing.T, f func(*strings.Builder) error) map[string]any {
	t.Helper()
	var out map[string]any
	text := render(t, f)
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%v in:\n%s", err, text)
	}
	return out
}

func TestOverviewJSON(t *testing.T) {
	busy := host("web-01", time.Second, 95, 40, 50)
	noCPU := host("web-02", time.Second, 10, 40, 50)
	noCPU.Samples[0].CPU = query.CPUUsage{}
	stale := host("web-03", time.Hour, 95, 40, 50)
	silent := query.HostStatus{Host: protocol.Host{ID: "web-04"}}

	out := decode(t, func(b *strings.Builder) error {
		return OverviewJSON(b, []query.HostStatus{busy, noCPU, stale, silent}, nil, testOptions())
	})
	if out["collector_problems"] != nil {
		t.Errorf("collector_problems = %v without a remote collector", out["collector_problems"])
	}
	servers := out["servers"].([]any)
	for i, want := range []string{"critical", "ok", "stale", "stale"} {
		if got := servers[i].(map[string]any)["status"]; got != want {
			t.Errorf("server %d: status %v, want %s", i, got, want)
		}
	}
	if got := servers[0].(map[string]any)["cpu"].(map[string]any)["busy_pct"]; got != 95.0 {
		t.Errorf("busy_pct = %v", got)
	}
	if cpu, ok := servers[1].(map[string]any)["cpu"]; !ok || cpu != nil {
		t.Errorf("underived CPU should be null, got %v", cpu)
	}
	if memory := servers[3].(map[string]any)["memory"]; memory != nil {
		t.Errorf("memory = %v without samples", memory)
	}
}

func TestOverviewJSONWithoutServersIsAnEmptyList(t *testing.T) {
	got := render(t, func(b *strings.Builder) error { return OverviewJSON(b, nil, []string{}, testOptions()) })
	if want := `{"servers":[],"collector_problems":[]}`; strings.TrimSpace(got) != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestDetailJSONServices(t *testing.T) {
	h := host("web-01", time.Second, 10, 40, 50)
	started, code, restarts, cpu := now.Add(-time.Minute), 1, uint64(4), 12.5
	at := h.Samples[0].At
	h.Services = &query.ServiceList{
		At: at,
		Services: []query.Service{{
			ServiceIdentity: query.ServiceIdentity{Key: "container/api", Name: "api", Kind: protocol.KindContainer},
			ServiceReading:  query.ServiceReading{At: at, State: protocol.StateExited, StartedAt: &started, ExitCode: &code, Restarts: &restarts},
		}},
		Gone: []query.Service{{
			ServiceIdentity: query.ServiceIdentity{Key: "systemd/caddy", Name: "caddy"},
			ServiceReading:  query.ServiceReading{At: at, State: protocol.StateRunning, CPUPct: &cpu},
		}},
		RecentRestarts: map[string]uint64{"container/api": 2},
		Hidden:         []string{"do-agent"},
	}
	out := decode(t, func(b *strings.Builder) error { return DetailJSON(b, &h, testOptions()) })

	services := out["services"].([]any)
	gone, api := services[0].(map[string]any), services[1].(map[string]any)
	if gone["state"] != "gone" || gone["problem"] != "down" || gone["cpu_pct"] != nil || gone["restarts"] != nil {
		t.Errorf("gone service: %v", gone)
	}
	if api["state"] != "exited" || api["problem"] != "down" || api["restarts"] != 4.0 || api["recent_restarts"] != 2.0 ||
		api["started_at"] != started.UTC().Format(time.RFC3339Nano) {
		t.Errorf("exited service: %v", api)
	}
	if hidden := out["hidden_services"].([]any); len(hidden) != 1 || hidden[0] != "do-agent" {
		t.Errorf("hidden_services = %v", hidden)
	}
	if got := len(out["history"].([]any)); got != len(h.Samples) {
		t.Errorf("%d samples of history, want %d", got, len(h.Samples))
	}
	if out["status"] != "critical" {
		t.Errorf("status = %v", out["status"])
	}
}

func TestProblemsJSON(t *testing.T) {
	disk := problems.Problem{ID: "disk-bytes/web-01/%2F", Kind: problems.KindDiskBytes, Severity: levelCrit, Host: "web-01", Subject: "disk /", Detail: "95% of space used"}
	cpu := problems.Problem{ID: "cpu/web-01/", Kind: problems.KindCPU, Severity: levelWarn, Host: "web-01", Since: now, OrEarlier: true}
	burst := problems.Problem{ID: "error-burst/web-01/caddy", Kind: problems.KindErrorBurst, Severity: levelWarn, Host: "web-01", Subject: "caddy", Since: now}
	out := decode(t, func(b *strings.Builder) error {
		return ProblemsJSON(b, problems.Report{
			LogsAt: now, Seen: 1, Unseen: 1, Problems: []problems.Problem{disk}, Bursts: []problems.Problem{burst}, Muted: []problems.Problem{cpu},
			Unchecked: []problems.Unchecked{{Host: "db-01", Why: "no samples"}, {Host: "web-01", What: "logs", Why: "denied"}},
		})
	})
	found := out["problems"].([]any)[0].(map[string]any)
	if found["id"] != disk.ID || found["short_id"] != problems.ShortID(disk.ID) || found["severity"] != "critical" || found["since"] != nil {
		t.Errorf("problem: %v", found)
	}
	if got := out["error_bursts"].([]any)[0].(map[string]any); got["id"] != burst.ID {
		t.Errorf("burst: %v", got)
	}
	muted := out["muted"].([]any)[0].(map[string]any)
	if muted["severity"] != "warning" || muted["since"] != now.UTC().Format(time.RFC3339Nano) || muted["since_or_earlier"] != true {
		t.Errorf("muted: %v", muted)
	}
	unchecked := out["unchecked"].([]any)
	if unchecked[0].(map[string]any)["what"] != nil || unchecked[1].(map[string]any)["what"] != "logs" {
		t.Errorf("unchecked: %v", unchecked)
	}
	if out["servers_checked"] != 1.0 || out["servers_not_checked"] != 1.0 || out["logs_read"] != true {
		t.Errorf("counts: %v", out)
	}
}
