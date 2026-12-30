package startup

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/storage"
)

func TestProblemsExitCode(t *testing.T) {
	seed := func(at time.Time, diskPct uint64) string {
		path := filepath.Join(t.TempDir(), "j-mon.db")
		store, err := storage.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		r := &protocol.Report{Host: protocol.Host{ID: "web-01"}, Samples: []protocol.Sample{{
			At:          at,
			Memory:      protocol.Memory{TotalBytes: 100, UsedBytes: 10},
			Filesystems: []protocol.Filesystem{{MountPoint: "/", TotalBytes: 100, UsedBytes: diskPct, AvailableBytes: 100 - diskPct}},
		}}}
		if _, err := store.SaveReport(context.Background(), r, at); err != nil {
			t.Fatal(err)
		}
		return path
	}
	fine := seed(time.Now(), 10)
	broken := seed(time.Now(), 95)
	stale := seed(time.Now().Add(-time.Hour), 10)

	cases := []struct {
		args string
		code int
		want string
	}{
		{"problems -exit-code -db " + fine, 0, "No problems on web-01 as of"},
		{"problems -exit-code -db " + broken, exitProblems, "95% of space used"},
		{"problems -db " + broken, 0, "95% of space used"},
		{"problems -exit-code -db " + stale, exitUnchecked, "No problems on web-01 as of"},
		{"problems -db " + stale, 0, "nothing has been pulled in the last 60 minutes"},
		{"problems -exit-code -db " + filepath.Join(t.TempDir(), "none.db"), 1, ""},
		{"problems -watch -logs -db " + fine, 2, ""},
		{"problems -o json -exit-code -db " + fine, 0, `{"problems":[],"error_bursts":[],"muted":[],"unchecked":[`},
		{"problems -o json -exit-code -db " + broken, exitProblems, `"kind":"disk-bytes","severity":"critical","server":"web-01"`},
		{"status -o json -db " + broken, 0, `"used_pct":95`},
		{"host web-01 -o json -db " + broken, 0, `{"id":"web-01"`},
		{"host nope -o json -db " + fine, 1, `"kind":"failed"`},
		{"problems -watch -o json -db " + fine, 2, `"kind":"usage"`},
		{"status -o yaml -db " + fine, 2, ""},
	}
	for _, tc := range cases {
		app, stdout, stderr := testApp(t, nil)
		if code := app.Run(strings.Fields(tc.args)); code != tc.code || !strings.Contains(stdout.String(), tc.want) {
			t.Errorf("%s: exit %d, want %d\n%s%s", tc.args, code, tc.code, stdout, stderr)
		}
	}
}

// A pull says whether the host was reached, which is what turns old samples
// from unknown into a finding.
func TestProblemsUsesItsOwnPull(t *testing.T) {
	app, stdout, _ := testApp(t, map[string]string{
		"J_MON_DB": filepath.Join(t.TempDir(), "j-mon.db"), "J_MON_PULL": "local", "J_MON_AGENT_CMD": "echo broken >&2; false",
	})
	if code := app.Run([]string{"problems", "-exit-code"}); code != exitProblems || !strings.Contains(stdout.String(), "can't be pulled (1 failed try)") {
		t.Errorf("exit %d\n%s", code, stdout)
	}
}

// The rules' windows must fit in what is read of samples taken at the default
// interval, and at the 2s older installs set.
func TestProblemsReachBackFarEnoughAtInstalledIntervals(t *testing.T) {
	for _, interval := range []time.Duration{10 * time.Second, 2 * time.Second} {
		t.Run(interval.String(), func(t *testing.T) { testProblemsAtInterval(t, interval) })
	}
}

func testProblemsAtInterval(t *testing.T, interval time.Duration) {
	path := filepath.Join(t.TempDir(), "j-mon.db")
	store, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	started := now.Add(-24 * time.Hour)
	n := int(time.Hour / interval)
	report := &protocol.Report{Host: protocol.Host{ID: "web-01", Cores: 1}}
	for i := range n {
		at := now.Add(-time.Duration(n-1-i) * interval)
		restarts := uint64(0)
		if now.Sub(at) < 50*time.Minute {
			restarts = 1
		}
		busy := float64(i) * interval.Seconds()
		report.Samples = append(report.Samples, protocol.Sample{
			At: at, UptimeSecs: 86400 + uint64(busy),
			CPU:    protocol.CPU{Time: protocol.CPUTime{User: busy, Idle: 1}},
			Memory: protocol.Memory{TotalBytes: 100, UsedBytes: 10},
			Services: []protocol.Service{{
				Kind: protocol.KindContainer, ID: strings.Repeat("a", 64), Name: "backend", Container: "backend",
				State: protocol.StateRunning, StartedAt: &started, Restarts: &restarts,
			}},
		})
	}
	if _, err := store.SaveReport(context.Background(), report, now); err != nil {
		t.Fatal(err)
	}
	store.Close()

	app, stdout, stderr := testApp(t, nil)
	app.Run([]string{"problems", "-db", path})
	out := stdout.String()
	if !strings.Contains(out, "restarted") || !strings.Contains(out, "CPU") || strings.Contains(out, "needs readings") {
		t.Errorf("want CPU and restart problems, and enough readings to judge:\n%s%s", out, stderr)
	}
}

// The quiet service logged nothing in the lines read for errors, so only the
// database can say that it is there to ask about.
func TestProblemsReadsRequestLogs(t *testing.T) {
	ctx, now, dir := context.Background(), time.Now(), t.TempDir()
	path := filepath.Join(dir, "j-mon.db")
	store, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	started := now.Add(-time.Hour)
	report := &protocol.Report{Host: protocol.Host{ID: "web-01", Cores: 1}, Samples: []protocol.Sample{{
		At: now, Memory: protocol.Memory{TotalBytes: 100, UsedBytes: 10},
		Services: []protocol.Service{{
			Kind: protocol.KindContainer, ID: "a", Name: "quiet", Container: "shop-quiet-1", State: protocol.StateRunning, StartedAt: &started,
		}},
	}}}
	if _, err := store.SaveReport(ctx, report, now); err != nil {
		t.Fatal(err)
	}
	if err := store.SetTargets(ctx, []string{"local"}); err != nil {
		t.Fatal(err)
	}
	if err := store.PullSucceeded(ctx, "local", "web-01", 1, now); err != nil {
		t.Fatal(err)
	}
	store.Close()

	var journal strings.Builder
	log := func(ago time.Duration, tookMs int) {
		fmt.Fprintf(&journal, `{"cursor":"c","t":%d,"src":"shop-quiet-1","msg":"{\"method\":\"GET\",\"route\":\"/orders\",\"status\":200,\"latency_ms\":%d}"}`+"\n",
			now.Add(-ago).UnixMicro(), tookMs)
	}
	for i := range 40 {
		log(72*time.Hour-time.Duration(i)*time.Minute, 20)
	}
	for i := range 12 {
		log(5*time.Hour-time.Duration(i)*time.Minute, 900)
	}
	if err := os.WriteFile(filepath.Join(dir, "journal"), []byte(journal.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	agent := "#!/bin/sh\ncase \"$*\" in *'--source quiet --source shop-quiet-1'*) cat " + filepath.Join(dir, "journal") + ";; esac\n"
	if err := os.WriteFile(filepath.Join(dir, "j-mon-agent"), []byte(agent), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))

	app, stdout, stderr := testApp(t, nil)
	app.Run([]string{"problems", "-logs", "-db", path})
	if want := "quiet GET /orders  usually takes 900ms over the last 24 hours (12 requests), against 20ms"; !strings.Contains(stdout.String(), want) {
		t.Errorf("want %q in:\n%s%s", want, stdout, stderr)
	}

	// What the logs said is kept, so it needs neither -logs nor the server.
	if err := os.Remove(filepath.Join(dir, "j-mon-agent")); err != nil {
		t.Fatal(err)
	}
	app, stdout, stderr = testApp(t, nil)
	app.Run([]string{"problems", "-db", path})
	if want := "quiet GET /orders  usually takes 900ms"; !strings.Contains(stdout.String(), want) {
		t.Errorf("without -logs, want %q in:\n%s%s", want, stdout, stderr)
	}
}

func TestProblemsOfOneServer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j-mon.db")
	store, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, now := context.Background(), time.Now()
	for id, used := range map[string]uint64{"web-01": 95, "db-01": 10} {
		r := &protocol.Report{Host: protocol.Host{ID: id}, Samples: []protocol.Sample{{
			At: now, Memory: protocol.Memory{TotalBytes: 100, UsedBytes: 10},
			Filesystems: []protocol.Filesystem{{MountPoint: "/", TotalBytes: 100, UsedBytes: used, AvailableBytes: 100 - used}},
		}}}
		if _, err := store.SaveReport(ctx, r, now); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveHostTarget(ctx, id, "ssh://nobody-"+id+"@127.0.0.1:1", now); err != nil {
			t.Fatal(err)
		}
	}
	store.Close()

	for _, tc := range []struct {
		args      string
		code      int
		want, not string
	}{
		{"problems -exit-code", exitProblems, "j-mon problems <server>", "fullest is"},
		{"problems web-01 -exit-code", exitProblems, "95% of space used", "db-01"},
		{"problems db-01 -exit-code", 0, "fullest is / at 10%", "web-01"},
		{"problems ssh://nobody-db-01@127.0.0.1:1", 0, "No problems on db-01", "web-01"},
		{"problems db-01 -pull", 0, "pull ssh://nobody-db-01@127.0.0.1:1 failed", "web-01"},
		{"problems nope", 1, `no server "nope"`, "No problems"},
	} {
		app, stdout, stderr := testApp(t, map[string]string{"J_MON_DB": path, "J_MON_LOG_FILE": "off"})
		code := app.Run(strings.Fields(tc.args))
		out := stdout.String() + stderr.String()
		if code != tc.code || !strings.Contains(out, tc.want) || strings.Contains(out, tc.not) {
			t.Errorf("%s: exit %d, want %d\n%s", tc.args, code, tc.code, out)
		}
	}
}
