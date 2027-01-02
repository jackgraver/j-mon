package startup

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/storage"
)

// dbWithServer has the server "web-01", pulled from target, which runs the
// service "backend".
func dbWithServer(t *testing.T, target string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "j-mon.db")
	store, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx, now := context.Background(), time.Now()
	report := &protocol.Report{
		Host:    protocol.Host{ID: "web-01"},
		Samples: []protocol.Sample{{At: now, Services: []protocol.Service{{Kind: protocol.KindContainer, ID: "c1", Name: "backend"}}}},
	}
	if _, err := store.SaveReport(ctx, report, now); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveHostTarget(ctx, "web-01", target, now); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestServersCanBeNamedEitherWay(t *testing.T) {
	t.Setenv("J_MON_REMOTE", "")
	t.Setenv("J_MON_PULL", "")
	const target = "ssh://nobody@127.0.0.1:1"
	env := map[string]string{"J_MON_DB": dbWithServer(t, target), "J_MON_LOG_FILE": "off"}
	for _, args := range []string{"pull web-01", "pull " + target, "status -pull web-01", "status -pull web-01," + target} {
		app, stdout, stderr := testApp(t, env)
		app.Run(strings.Fields(args))
		out := stdout.String() + stderr.String()
		if n := strings.Count(out, "pull "+target+" failed"); n != 1 {
			t.Errorf("%s: pulled %d times\n%s", args, n, out)
		}
		if strings.Contains(out, "servers pulled before") {
			t.Errorf("%s: a known server got the hint for unknown ones\n%s", args, out)
		}
	}
	for _, name := range []string{"web-01", target} {
		app, stdout, stderr := testApp(t, env)
		if code := app.Run([]string{"host", name}); code != 0 || !strings.Contains(stdout.String(), "web-01") {
			t.Errorf("host %s: exit %d, %q", name, code, stderr)
		}
	}
	got, services := lookUpServer(context.Background(), &displayOpts{dbOpts: dbOpts{DBPath: env["J_MON_DB"]}}, "web-01")
	if got != target || len(services) != 1 {
		t.Errorf("looked up %q, %v", got, services)
	}
}

func TestUnknownServerListsTheKnownOnes(t *testing.T) {
	t.Setenv("J_MON_REMOTE", "")
	app, _, stderr := testApp(t, map[string]string{"J_MON_DB": dbWithServer(t, "st-vps"), "J_MON_LOG_FILE": "off"})
	code := app.Run([]string{"pull", "ssh://nobody@127.0.0.1:1"})
	if code != 1 || !strings.Contains(stderr.String(), "servers pulled before: web-01 (st-vps)") {
		t.Errorf("exit %d, %q", code, stderr)
	}
}

func TestCompletion(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	db := dbWithServer(t, "st-vps")
	t.Setenv("J_MON_DB", db)
	for _, tc := range []struct {
		line string
		want []string
	}{
		{"pull ", []string{"web-01"}},
		{"pull st", []string{"st-vps"}},
		{"host w", []string{"web-01"}},
		{"status -pull ", []string{"web-01"}},
		{"status -o ", []string{"text", "json"}},
		{"logs -ssh ", []string{"web-01"}},
		{"logs -ssh web-01 -source ", []string{"backend"}},
		{"logs -level w", []string{"warn"}},
		{"routes -ssh st-vps ", []string{"backend"}},
		{"routes -sort ", []string{"p95", "total", "requests"}},
		{"explore web-01 ", []string{"backend"}},
		{"hide ", []string{"backend"}},
		{"apps ", nil},
	} {
		app, _, _ := testApp(t, map[string]string{"J_MON_DB": db})
		got, err := app.Complete(strings.Split(tc.line, " "))
		if err != nil || !slices.Equal(got.Values, tc.want) {
			t.Errorf("%q: %q, %v; want %q", tc.line, got.Values, err, tc.want)
		}
	}
}
