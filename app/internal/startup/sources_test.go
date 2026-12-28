package startup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/storage"
)

// The server's lines carry only the container's name, as they do when Docker
// does not copy the compose labels.
func TestSourceByComposeService(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(`#!/bin/sh
for last; do :; done
case $last in
*"--source shop-backend-1"*|*"--since -1h") echo '{"cursor":"a","t":1764583200000000,"src":"shop-backend-1","msg":"{\"method\":\"GET\",\"route\":\"/journal\",\"status\":200,\"latency_ms\":3}"}';;
esac
`), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))

	path := filepath.Join(dir, "j-mon.db")
	store, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	r := &protocol.Report{Host: protocol.Host{ID: "web-01"}, Samples: []protocol.Sample{{
		At: now, Memory: protocol.Memory{TotalBytes: 100, UsedBytes: 10},
		Services: []protocol.Service{{Name: "backend", ID: "abc", Container: "shop-backend-1", Kind: protocol.KindContainer, State: protocol.StateRunning}},
	}}}
	ctx := context.Background()
	if _, err := store.SaveReport(ctx, r, now); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveHostTarget(ctx, "web-01", "web", now); err != nil {
		t.Fatal(err)
	}
	store.Close()

	for _, tc := range []struct {
		args string
		code int
		want string
	}{
		{"logs -ssh web -print -source backend", 0, "/journal"},
		{"logs -ssh web -print -source bakend", 1, `nothing called "bakend" has logged anything; there is backend`},
		{"routes -ssh web -min 1 backend", 0, "/journal"},
		{"routes -ssh web -min 1 bakend", 1, "there is backend"},
		{"hide backend", 0, ""},
		{"logs -ssh web -print -source backend", 0, "/journal"},
	} {
		app, stdout, stderr := testApp(t, map[string]string{"J_MON_DB": path})
		code := app.Run(strings.Fields(tc.args))
		if out := stdout.String() + stderr.String(); code != tc.code || !strings.Contains(out, tc.want) {
			t.Errorf("%s: exit %d, want %d and %q\n%s", tc.args, code, tc.code, tc.want, out)
		}
	}
}
