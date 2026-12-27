package view

import (
	"strings"
	"testing"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

func ptr[T any](v T) *T { return &v }

func service(name, container string, state protocol.ServiceState) query.Service {
	s := query.Service{
		ServiceIdentity: query.ServiceIdentity{Key: "container/" + container, Kind: protocol.KindContainer, Name: name, Container: container},
		ServiceReading: query.ServiceReading{
			State: state, StartedAt: ptr(now.Add(-3 * time.Hour)), Restarts: ptr(uint64(0)),
			CPUPct: ptr(12.5), MemBytes: ptr(uint64(64 << 20)),
		},
	}
	if container == "" {
		s.Key, s.Kind, s.Restarts = "systemd/"+name+".service", protocol.KindSystemd, nil
	}
	return s
}

func withServices(list query.ServiceList) query.HostStatus {
	h := host("web-01", 5*time.Second, 10, 40, 40)
	if list.At.IsZero() {
		list.At = h.Samples[0].At
	}
	h.Services = &list
	return h
}

func overview(t *testing.T, h query.HostStatus) string {
	t.Helper()
	return render(t, func(b *strings.Builder) error { return Overview(b, []query.HostStatus{h}, testOptions()) })
}

func detail(t *testing.T, h query.HostStatus) string {
	t.Helper()
	return render(t, func(b *strings.Builder) error { return Detail(b, &h, testOptions()) })
}

func TestOverviewFlagsServices(t *testing.T) {
	failed := service("backend", "shop-backend-1", protocol.StateExited)
	failed.ExitCode, failed.FinishedAt = ptr(1), ptr(now)
	oom := service("db", "db", protocol.StateRunning)
	oom.OOMKillsDelta = ptr(uint64(1))
	looping := service("web", "web", protocol.StateRestarting)
	healthy := service("cache", "cache", protocol.StateRunning)

	for _, tc := range []struct {
		name string
		list query.ServiceList
		want string
		sum  string
	}{
		{"healthy", query.ServiceList{Services: []query.Service{healthy}}, "", "all healthy"},
		{"down", query.ServiceList{Services: []query.Service{failed, healthy}}, "backend down", "1 critical"},
		{"restarting", query.ServiceList{Services: []query.Service{looping}}, "web restarting", "1 critical"},
		{"gone", query.ServiceList{Gone: []query.Service{service("caddy", "", protocol.StateRunning)}}, "caddy down", "1 critical"},
		{"restarted", query.ServiceList{Services: []query.Service{healthy}, RecentRestarts: map[string]uint64{healthy.Key: 4}}, "cache restarted x4", "1 warning"},
		{"oom", query.ServiceList{Services: []query.Service{oom}}, "db out of memory", "1 warning"},
		{"many", query.ServiceList{Services: []query.Service{looping, looping, looping, looping, looping}}, "+2 more", "1 critical"},
		{"old news", query.ServiceList{At: now.Add(-time.Hour), Services: []query.Service{failed}}, "", "all healthy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := overview(t, withServices(tc.list))
			if !strings.Contains(out, tc.want) || !strings.Contains(out, tc.sum) {
				t.Errorf("want %q and %q in:\n%s", tc.want, tc.sum, out)
			}
			if tc.want == "" && strings.Contains(out, "down") {
				t.Errorf("flagged:\n%s", out)
			}
		})
	}
}

func TestDetailServices(t *testing.T) {
	limited := service("backend", "shop-backend-1", protocol.StateRunning)
	limited.MemLimitBytes = ptr(uint64(128 << 20))
	limited.Restarts = ptr(uint64(7))
	twin := service("backend", "blog-backend-1", protocol.StateExited)
	twin.ExitCode, twin.FinishedAt, twin.StoppedByUser = ptr(0), ptr(now.Add(-10*time.Minute)), true
	twin.CPUPct, twin.MemBytes = nil, nil
	gone := service("worker", "", protocol.StateRunning)
	gone.At = now.Add(-20 * time.Minute)

	out := detail(t, withServices(query.ServiceList{
		Services:       []query.Service{twin, limited, service("caddy", "", protocol.StateRunning)},
		Gone:           []query.Service{gone},
		RecentRestarts: map[string]uint64{limited.Key: 2},
	}))
	row := func(start string) string {
		for line := range strings.Lines(out) {
			if strings.HasPrefix(line, start) {
				return strings.Join(strings.Fields(line), " ")
			}
		}
		t.Fatalf("no row %q in:\n%s", start, out)
		return ""
	}
	for start, want := range map[string]string{
		"backend (shop": "backend (shop-backend-1) running 3h 12.5 64M 50% of 128M 7 (+2) container",
		"backend (blog": "backend (blog-backend-1) exited (0, stopped by hand) 10m — — — 0 container",
		"caddy":         "caddy running 3h 12.5 64M — — systemd",
		"worker":        "worker gone 20m — — — — systemd",
	} {
		if got := row(start); got != want {
			t.Errorf("row\n got %q\nwant %q", got, want)
		}
	}
}

func TestDetailTellsNoServicesFromUnknown(t *testing.T) {
	if out := detail(t, withServices(query.ServiceList{})); !strings.Contains(out, "none running") {
		t.Errorf("empty list:\n%s", out)
	}
	if out := detail(t, host("web-01", 0, 1, 1, 1)); strings.Contains(out, "SERVICES") {
		t.Errorf("an agent that reports none:\n%s", out)
	}
	if out := detail(t, withServices(query.ServiceList{At: now.Add(-time.Hour)})); !strings.Contains(out, "as of 1h ago") {
		t.Errorf("old list:\n%s", out)
	}
}

func TestDetailNamesHiddenServices(t *testing.T) {
	h := host("web-01", time.Second, 10, 20, 30)
	h.Services = &query.ServiceList{At: h.Samples[0].At, Hidden: []string{"do-agent"}}
	out := render(t, func(b *strings.Builder) error { return Detail(b, &h, testOptions()) })
	if !strings.Contains(out, "none running") || !strings.Contains(out, "Hidden: do-agent") {
		t.Errorf("hidden services not named:\n%s", out)
	}
}
