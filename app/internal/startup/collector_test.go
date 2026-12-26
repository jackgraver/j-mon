package startup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"j-mon/internal/config"
)

func TestServeTakesPullTargets(t *testing.T) {
	env := map[string]string{"J_MON_PULL": "a@x, b", "J_MON_AGENT_CMD": "agent"}
	o := parse[serveOpts](t, env, "serve")
	if got := config.SplitTargets(o.Pull); len(got) != 2 || o.AgentCommand != "agent" {
		t.Errorf("serve = %+v", o)
	}
	if o := parse[serveOpts](t, env, "serve", "-pull", ""); o.Pull != "" {
		t.Errorf("-pull '' should turn J_MON_PULL off, got %q", o.Pull)
	}
}

func TestNothingPullsWhileReadingAnotherCollector(t *testing.T) {
	db := filepath.Join(t.TempDir(), "j-mon.db")
	marker := filepath.Join(t.TempDir(), "agent-ran")
	env := map[string]string{
		"J_MON_REMOTE": "http://127.0.0.1:1", "J_MON_PULL": "local", "J_MON_DB": db,
		"J_MON_AGENT_CMD": "touch " + marker, "J_MON_TOKEN": "t",
	}
	// pull and serve have no flag for some of these, and read them directly.
	for k, v := range env {
		t.Setenv(k, v)
	}
	for _, cmd := range []string{"status", "watch", "problems", "problems -watch", "host a", "pull", "pull local", "pull -follow local", "serve -addr 127.0.0.1:0"} {
		app, _, stderr := testApp(t, env)
		if code := app.Run(strings.Fields(cmd)); code != 1 || !strings.Contains(stderr.String(), "refusing to pull") {
			t.Errorf("%s: exit %d, %q", cmd, code, stderr)
		}
	}
	for _, path := range []string{db, marker} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s exists: %v", path, err)
		}
	}

	app, _, stderr := testApp(t, env)
	if app.Run([]string{"status", "-pull", ""}); !strings.Contains(stderr.String(), "contact collector") {
		t.Errorf("status -pull '' should read the remote: %q", stderr)
	}
}
