package startup

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/storage"
)

func TestMuteLength(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"1h": time.Hour, "4h": 4 * time.Hour, "1d": day, "7d": 7 * day, "1d12h": 36 * time.Hour, "90m": 90 * time.Minute, "forever": 0,
	} {
		var l muteLength
		if err := l.Set(in); err != nil || time.Duration(l) != want {
			t.Errorf("%s: got %v, %v", in, time.Duration(l), err)
		}
	}
	for _, in := range []string{"", "0", "0d", "-1h", "-1d", "1d-2h", "d", "week", "99999999d", "3650d1h"} {
		var l muteLength
		if err := l.Set(in); err == nil {
			t.Errorf("%q: took it as %v", in, time.Duration(l))
		}
	}
}

func TestMuteCommands(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "j-mon.db")
	store, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	disk := func(at time.Time, pct uint64) {
		r := &protocol.Report{Host: protocol.Host{ID: "web-01"}, Samples: []protocol.Sample{{
			At: at, Memory: protocol.Memory{TotalBytes: 100, UsedBytes: 10},
			Filesystems: []protocol.Filesystem{{MountPoint: "/", TotalBytes: 100, UsedBytes: pct, AvailableBytes: 100 - pct}},
		}}}
		if _, err := store.SaveReport(context.Background(), r, at); err != nil {
			t.Fatal(err)
		}
	}
	run := func(want int, args ...string) string {
		t.Helper()
		app, stdout, stderr := testApp(t, nil)
		if code := app.Run(args); code != want {
			t.Fatalf("%q: exit %d, want %d: %s%s", args, code, want, stdout, stderr)
		}
		return stdout.String()
	}
	check := []string{"problems", "-exit-code", "-db", path}

	now := time.Now()
	disk(now.Add(-2*time.Second), 80)
	found := regexp.MustCompile(`80% of space used.* ([0-9a-f]{5})\n`).FindStringSubmatch(run(exitProblems, check...))
	if found == nil {
		t.Fatal("no ID beside the problem")
	}
	id := found[1]

	run(2, "mute", "-for", "0", id)
	run(1, "mute", "zzzzz")
	run(0, "mute", "-for", "1d", id)
	if out := run(0, check...); strings.Contains(out, "80%") || !strings.Contains(out, "1 muted") {
		t.Errorf("not muted:\n%s", out)
	}
	if out := run(0, append(check, "-all")...); !strings.Contains(out, "MUTED") || !strings.Contains(out, "80%") {
		t.Errorf("-all does not show it:\n%s", out)
	}
	if out := run(0, "mute"); !strings.Contains(out, id) || !strings.Contains(out, "web-01") {
		t.Errorf("not listed:\n%s", out)
	}

	disk(now, 95)
	run(exitProblems, check...)
	run(0, "mute", id)
	run(0, check...)
	run(0, "unmute", id)
	run(exitProblems, check...)
	run(1, "unmute", id)
}
