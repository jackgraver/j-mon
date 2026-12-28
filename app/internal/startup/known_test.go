package startup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"j-mon/internal/storage"
)

func dbPulledFrom(t *testing.T, targets ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "j-mon.db")
	store, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, target := range targets {
		if err := store.SaveHostTarget(context.Background(), "id-of-"+target, target, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestBarePullUsesTheKnownServers(t *testing.T) {
	t.Setenv("J_MON_REMOTE", "")
	// "local" runs the agent command here; the other fails without a network,
	// since ssh refuses the port.
	const unreachable = "ssh://nobody@127.0.0.1:1"
	db := dbPulledFrom(t, "local", unreachable)
	for _, tc := range []struct{ args, env string }{
		{"status -pull", ""},
		{"status -pull -o json", ""},
		{"status -pull", "elsewhere"},
		{"status", "known"},
		{"problems -pull", ""},
		{"host web-01 -pull", ""},
		{"pull", ""},
		{"pull", "known"},
	} {
		t.Setenv("J_MON_PULL", tc.env)
		app, stdout, stderr := testApp(t, map[string]string{
			"J_MON_DB": db, "J_MON_PULL": tc.env, "J_MON_AGENT_CMD": "false", "J_MON_LOG_FILE": "off",
		})
		app.Run(strings.Fields(tc.args))
		out := stdout.String() + stderr.String()
		for _, target := range []string{"local", unreachable} {
			if !strings.Contains(out, "pull "+target+" failed") {
				t.Errorf("%s, J_MON_PULL=%q: %s was not pulled\n%s", tc.args, tc.env, target, out)
			}
		}
		if strings.Contains(out, "elsewhere") {
			t.Errorf("%s: -pull should override J_MON_PULL\n%s", tc.args, out)
		}
	}
}

func TestBarePullWithNoKnownServers(t *testing.T) {
	t.Setenv("J_MON_REMOTE", "")
	t.Setenv("J_MON_PULL", "")
	missing := filepath.Join(t.TempDir(), "none.db")
	for _, db := range []string{missing, dbPulledFrom(t)} {
		for _, cmd := range []string{"status -pull", "watch -pull", "problems -watch -pull", "pull", "pull -follow"} {
			app, _, stderr := testApp(t, map[string]string{"J_MON_DB": db, "J_MON_LOG_FILE": "off"})
			if code := app.Run(strings.Fields(cmd)); code != 1 || !strings.Contains(stderr.String(), "no servers to pull from") {
				t.Errorf("%s: exit %d, %q", cmd, code, stderr)
			}
		}
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("a database was created: %v", err)
	}
}

func TestBarePullIsRefusedWhileReadingAnotherCollector(t *testing.T) {
	app, _, stderr := testApp(t, map[string]string{"J_MON_REMOTE": "http://127.0.0.1:1", "J_MON_DB": dbPulledFrom(t, "local")})
	if code := app.Run([]string{"status", "-pull"}); code != 1 || !strings.Contains(stderr.String(), "refusing to pull") {
		t.Errorf("exit %d, %q", code, stderr)
	}
}

func TestServeNeedsItsServersNamed(t *testing.T) {
	db := dbPulledFrom(t, "local")
	app, _, stderr := testApp(t, map[string]string{"J_MON_DB": db})
	if code := app.Run([]string{"serve", "-pull"}); code != 2 {
		t.Errorf("serve -pull: exit %d, %q", code, stderr)
	}
	app, _, stderr = testApp(t, map[string]string{"J_MON_DB": db, "J_MON_PULL": "known"})
	if code := app.Run([]string{"serve", "-addr", "127.0.0.1:0"}); code != 1 || !strings.Contains(stderr.String(), "needs its servers named") {
		t.Errorf("J_MON_PULL=known serve: exit %d, %q", code, stderr)
	}
}
