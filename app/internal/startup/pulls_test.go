package startup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"j-mon/internal/config"
)

func TestPullsAndTheLogFile(t *testing.T) {
	dir := t.TempDir()
	db, log := filepath.Join(dir, "j-mon.db"), filepath.Join(dir, "state", "c.log")
	t.Setenv("J_MON_REMOTE", "")
	run := func(env map[string]string, args ...string) (int, string, string) {
		t.Helper()
		if env == nil {
			env = map[string]string{"J_MON_LOG_FILE": log}
		}
		env["J_MON_DB"], env["J_MON_AGENT_CMD"] = db, "exit 3"
		app, stdout, stderr := testApp(t, env)
		code := app.Run(args)
		return code, stdout.String(), stderr.String()
	}

	if code, _, _ := run(nil, "pull", "local"); code != 1 {
		t.Errorf("failed pull: exit %d", code)
	}
	if code, out, stderr := run(nil, "pulls"); code != 0 || !strings.Contains(out, "failed") || !strings.Contains(out, "exit status 3") {
		t.Errorf("pulls: exit %d, %q, %q", code, out, stderr)
	}
	if _, out, _ := run(nil, "pulls", "elsewhere"); !strings.Contains(out, "no pulls") {
		t.Errorf("pulls elsewhere = %q", out)
	}
	for _, limit := range []string{"0", "x", "1001"} {
		if code, _, _ := run(nil, "pulls", "-limit", limit); code != 2 {
			t.Errorf("-limit %s: exit %d", limit, code)
		}
	}
	before, err := os.ReadFile(log)
	if err != nil || strings.Count(string(before), "\n") != 3 {
		t.Fatalf("log = %q, %v", before, err)
	}

	run(map[string]string{"J_MON_LOG_FILE": config.LogOff}, "pull", "local")
	if after, _ := os.ReadFile(log); string(after) != string(before) {
		t.Error("a pull with the log off wrote to it")
	}
	if _, err := os.Stat(config.LogOff); err == nil {
		t.Error("made a file called off")
	}
	if _, out, stderr := run(map[string]string{"J_MON_LOG_FILE": filepath.Join(db, "c.log")}, "pull", "-agent-cmd", `echo '{"caught_up":true}'`, "local"); !strings.Contains(stderr, "continuing without") || !strings.Contains(out, "pulled") {
		t.Errorf("unusable log file: %q, %q", out, stderr)
	}
}
