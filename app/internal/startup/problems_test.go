package startup

import (
	"context"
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
		{"problems -exit-code -db " + fine, 0, "Nothing wrong on 1 host."},
		{"problems -exit-code -db " + broken, exitProblems, "95% of space used"},
		{"problems -db " + broken, 0, "95% of space used"},
		{"problems -exit-code -db " + stale, exitUnchecked, "could not be checked"},
		{"problems -db " + stale, 0, "could not be checked"},
		{"problems -exit-code -db " + filepath.Join(t.TempDir(), "none.db"), 1, ""},
		{"problems -watch -logs -db " + fine, 2, ""},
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
