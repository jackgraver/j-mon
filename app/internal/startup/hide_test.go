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

func TestHideCommands(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for _, tc := range []struct {
		args string
		code int
		want string
	}{
		{"hide", 0, ""},
		{"hide do-agent backup-*", 0, ""},
		{"hide", 0, "do-agent\nbackup-*\n"},
		{"unhide do-agent", 0, ""},
		{"unhide do-agent", 1, ""},
		{"unhide", 2, ""},
		{"hide", 0, "backup-*\n"},
	} {
		app, stdout, stderr := testApp(t, nil)
		if code := app.Run(strings.Fields(tc.args)); code != tc.code || stdout.String() != tc.want {
			t.Errorf("%s: exit %d, want %d; printed %q%s", tc.args, code, tc.code, stdout, stderr)
		}
	}
}

func TestHiddenServicesInHost(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "j-mon.db")
	store, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	service := func(name string) protocol.Service {
		return protocol.Service{Name: name, ID: name + ".service", Kind: protocol.KindSystemd, State: protocol.StateRunning}
	}
	now := time.Now()
	r := &protocol.Report{Host: protocol.Host{ID: "web-01"}, Samples: []protocol.Sample{{
		At: now, Memory: protocol.Memory{TotalBytes: 100, UsedBytes: 10},
		Services: []protocol.Service{service("backend"), service("do-agent")},
	}}}
	if _, err := store.SaveReport(context.Background(), r, now); err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) string {
		app, stdout, stderr := testApp(t, nil)
		if code := app.Run(args); code != 0 {
			t.Fatalf("%q: exit %d: %s", args, code, stderr)
		}
		return stdout.String()
	}
	if out := run("host", "-db", path, "web-01"); !strings.Contains(out, "do-agent") {
		t.Errorf("hidden with no rule:\n%s", out)
	}
	run("hide", "do-*")
	if out := run("host", "-db", path, "web-01"); strings.Contains(out, "do-agent  ") || !strings.Contains(out, "Hidden: do-agent") || !strings.Contains(out, "backend") {
		t.Errorf("not hidden:\n%s", out)
	}
	if out := run("host", "-all", "-db", path, "web-01"); !strings.Contains(out, "do-agent  ") {
		t.Errorf("-all does not show it:\n%s", out)
	}
}
