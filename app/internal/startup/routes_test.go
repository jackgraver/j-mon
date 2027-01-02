package startup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	jcli "github.com/jackgraver/j-cli"
)

func TestRoutes(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const slow = `{"time":"2026-12-01T10:00:00Z","method":"GET","route":"/orders/:id","status":200,"latency_ms":900}` + "\n"
	const fast = `{"time":"2026-12-01T11:00:00Z","method":"GET","route":"/orders/:id","status":200,"latency_ms":3}` + "\n"
	log := write("app.log", fast)
	rotated := write("app.log.1", slow)
	plain := write("plain.log", "nothing\n")
	write("ssh", `#!/bin/sh
for last; do :; done
case $last in
*denied*) echo permission denied >&2; exit 255;;
*) echo '{"cursor":"a","t":1764583200000000,"src":"web","msg":"{\"method\":\"GET\",\"route\":\"/journal\",\"status\":200,\"latency_ms\":3}"}';;
esac
`)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))

	db := "-db " + filepath.Join(dir, "none.db")
	cases := []struct {
		args string
		code int
		want string
	}{
		{"routes -min 2 " + rotated + " " + log, 0, "2 HTTP requests"},
		{"routes " + log, 0, "Left out 1 route with fewer than 10 requests"},
		{"routes -route /orders/:id " + log + " " + rotated, 0, "latency_ms=900"},
		{"routes -min 1 -sort total " + log + " " + rotated, 0, "903ms"},
		{"routes -sort slowest " + log, jcli.ExitUsage, "want one of p95, total, requests"},
		{"routes -route /nope " + log, 1, `no requests to "/nope"`},
		{"routes " + plain, 1, "no request lines found"},
		{"routes", 1, "nothing to read"},
		{"routes -since -2d " + log, jcli.ExitUsage, "need -ssh"},
		{"routes -min 1 -ssh web " + db, 0, "/journal"},
		{"routes -ssh web " + db, 0, "Only services that logged something on web in the last hour"},
		{"routes -min 1 -ssh web web", 0, "/journal"},
		{"routes -ssh web denied", 1, "reading logs from web: permission denied"},
	}
	for _, tc := range cases {
		app, stdout, stderr := testApp(t, nil)
		code := app.Run(strings.Fields(tc.args))
		if out := stdout.String() + stderr.String(); code != tc.code || !strings.Contains(out, tc.want) {
			t.Errorf("%s: exit %d, want %d and %q\n%s", tc.args, code, tc.code, tc.want, out)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "none.db")); !os.IsNotExist(err) {
		t.Errorf("a database was created: %v", err)
	}
}
