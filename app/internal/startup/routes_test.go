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
	undated := write("undated.log", `{"method":"GET","route":"/","status":200,"latency_ms":3}`+"\n")
	write("ssh", `#!/bin/sh
for last; do :; done
case $last in
*denied*) echo permission denied >&2; exit 255;;
*'--since @'*|*'--since -9d'*) echo "$last" >&2; exit 1;;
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
		{"routes -split 2026-12-01T10:30:00Z -min 1 " + rotated + " " + log, 0, "-100%"},
		{"routes -split 2026-12-01T10:30:00Z -min 1 " + log, 1, "no requests from before"},
		{"routes -split 2026-12-01T10:30:00Z -min 1 " + rotated, 1, "no requests since"},
		{"routes -split 2026-12-01T10:30:00Z " + plain, 1, "no request lines found"},
		{"routes -split 2026-12-01T10:30:00Z " + undated, 1, "have no time"},
		{"routes -split someday " + log, jcli.ExitUsage, "want a time like"},
		{"routes -split 2026-12-01 -route /orders/:id " + log, jcli.ExitUsage, "can't be used together"},
		{"routes -split 2026-12-01 -sort total " + log, jcli.ExitUsage, "-sort can't be used with -split"},
		{"routes -split 2025-12-01T10:30:00Z -ssh web web", 1, "--since @1763980200"},
		{"routes -split 2025-12-01T10:30:00Z -since -9d -ssh web web", 1, "--since -9d"},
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
