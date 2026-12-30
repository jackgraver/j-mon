package requests

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"j-mon/internal/logs/logline"
)

var now = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

type line struct {
	ago      time.Duration
	src, msg string
	sys      bool
}

func request(route string, took int) string {
	return fmt.Sprintf(`{"method":"GET","route":%q,"status":200,"latency_ms":%d}`, route, took)
}

// stubHost answers like j-mon-agent would, with lines given oldest first. It
// honours --source and --lines and writes each command it is given to a file,
// which commands reads.
func stubHost(t *testing.T, lines []line) (h Host, commands func() []string) {
	t.Helper()
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "journal"))
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriter(f)
	for i, l := range lines {
		msg, _ := json.Marshal(l.msg)
		sys := ""
		if l.sys {
			sys = `,"sys":true`
		}
		fmt.Fprintf(w, `{"cursor":"%d","t":%d,"src":%q%s,"msg":%s}`+"\n", i, now.Add(-l.ago).UnixMicro(), l.src, sys, msg)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	script := `cd ` + dir + `; echo "$2" >> commands
set -- $2; shift 2; lines=1000000000; match=
while [ $# -gt 0 ]; do
  case $1 in --lines) lines=$2;; --source) match="$match -e \"src\":\"$2\"";; esac
  shift 2
done
grep ${match:--e .} journal | tail -n $lines`
	return Host{SSH: []string{"sh", "-c", script}, Target: "web"}, func() []string {
		data, _ := os.ReadFile(filepath.Join(dir, "commands"))
		return strings.Split(strings.TrimSpace(string(data)), "\n")
	}
}

func TestServices(t *testing.T) {
	h, _ := stubHost(t, []line{{src: "sshd", sys: true}, {src: "web-1"}, {src: "caddy"}, {src: "web"}, {src: "caddy"}})
	known := []Service{{Name: "web", Aliases: []string{"web-1"}}, {Name: "quiet"}}
	got, err := h.Services(context.Background(), known)
	if want := append(known, Service{Name: "caddy"}); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestReadTrial(t *testing.T) {
	const enough = trialLines + 10
	noise := func(n int, src string) (out []line) {
		for i := range n {
			out = append(out, line{ago: time.Duration(n-i) * time.Second, src: src, msg: "nothing to see"})
		}
		return out
	}
	early := line{ago: 48 * time.Hour, src: "web", msg: request("/early", 1)}
	late := line{src: "web", msg: request("/late", 1)}
	web := Service{Name: "web", Aliases: []string{"web-1"}}

	cases := []struct {
		name   string
		lines  []line
		until  time.Time
		whole  bool
		routes string
		reads  int
	}{
		{"short", append([]line{early}, late), time.Time{}, true, "/early /late", 1},
		{"long", append(append([]line{early}, noise(enough, "web")...), late), time.Time{}, true, "/late /early", 2},
		{"no requests lately", append([]line{early}, noise(enough, "web")...), time.Time{}, false, "", 1},
		{"until", []line{early, late}, now.Add(-time.Hour), true, "/early", 1},
		{"other names", []line{{src: "web-1", msg: request("/alias", 1)}, {src: "web-2", msg: request("/other", 1)}}, time.Time{}, true, "/alias", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, commands := stubHost(t, tc.lines)
			var routes []string
			s := NewScanner("web", func(r Request, _ *logline.Entry) {
				routes = append(routes, r.Route)
				if r.Service != "web" {
					t.Errorf("filed under %q", r.Service)
				}
			})
			whole, err := h.ReadTrial(context.Background(), web, "-7d", tc.until, s)
			if err != nil || whole != tc.whole || strings.Join(routes, " ") != tc.routes || len(commands()) != tc.reads {
				t.Errorf("whole %t, routes %q, %v, after %q", whole, routes, err, commands())
			}
		})
	}
}

func TestCollector(t *testing.T) {
	const day = 24 * time.Hour
	h, commands := stubHost(t, []line{
		{ago: 9 * day, src: "web", msg: request("/too-old", 1)},
		{ago: 3 * day, src: "web", msg: request("/a", 1)},
		{ago: 2 * day, src: "secret", msg: request("/a", 1)},
		{ago: 2 * time.Hour, src: "web", msg: request("/a", 1)},
		{ago: time.Hour, src: "web", msg: request("/a", 1)},
	})
	c := NewCollector(now, day, 7*day, []Service{{Name: "web"}})
	var p logline.Parser
	see := func(ago time.Duration, src, msg string) {
		e, _ := p.Next(msg)
		e.Received = now.Add(-ago)
		c.See(src, &e)
	}
	// These are the lines from an hour ago on, so only what is before them is
	// still to be counted.
	see(time.Hour, "web", request("/a", 1))
	see(time.Minute, "worker", "no requests here")
	see(time.Minute, "secret", request("/a", 1))

	got := c.ReadBefore(context.Background(), h, now, func(s string) bool { return s == "secret" })
	if len(got) != 1 || got[0].Service != "web" || got[0].Unread != "" {
		t.Fatalf("got %+v", got)
	}
	a := &Route{Service: "web", Method: "GET", Path: "/a"}
	if recent, earlier := got[0].Recent.Route(a), got[0].Earlier.Route(a); recent.Requests() != 2 || earlier.Requests() != 1 {
		t.Errorf("%d recent, %d earlier", recent.Requests(), earlier.Requests())
	}
	if n := len(got[0].Earlier.Routes()); n != 1 {
		t.Errorf("%d routes in the earlier period", n)
	}
	if want := "j-mon-agent logs --since -691200s --lines 5000 --source web"; !slices.Contains(commands(), want) {
		t.Errorf("ran %q", commands())
	}

	broken := Host{SSH: []string{"sh", "-c", "echo permission denied >&2; exit 255"}, Target: "web"}
	c = NewCollector(now, day, 7*day, []Service{{Name: "web"}})
	if got := c.ReadBefore(context.Background(), broken, now, nil); len(got) != 1 || got[0].Unread != "permission denied" {
		t.Errorf("unreadable: %+v", got)
	}
}

func TestReadBeforeReadsSeveralAtOnce(t *testing.T) {
	// Each read answers only once every one of them has started.
	dir := t.TempDir()
	script := fmt.Sprintf(`cd %s; touch $$; i=0
while [ $(ls | wc -l) -lt %d ]; do i=$((i+1)); [ $i -gt 500 ] && { echo alone >&2; exit 1; }; sleep 0.01; done
echo '{"cursor":"x","t":%d,"src":"'${2##* }'","msg":"{\"method\":\"GET\",\"route\":\"/a\",\"status\":200,\"latency_ms\":1}"}'`,
		dir, maxReads, now.Add(-time.Hour).UnixMicro())
	var services []Service
	for i := range maxReads {
		services = append(services, Service{Name: fmt.Sprintf("s%d", maxReads-i)})
	}
	c := NewCollector(now, 24*time.Hour, 7*24*time.Hour, services)
	var progress []string
	c.Progress = func(done, total int) { progress = append(progress, fmt.Sprintf("%d/%d", done, total)) }
	got := c.ReadBefore(context.Background(), Host{SSH: []string{"sh", "-c", script}, Target: "web"}, now, nil)
	if len(got) != maxReads {
		t.Fatalf("got %d services", len(got))
	}
	for i, p := range got {
		if p.Service != fmt.Sprintf("s%d", i+1) || p.Unread != "" || len(p.Recent.Routes()) != 1 {
			t.Errorf("%d: %s, unread %q, %d routes", i, p.Service, p.Unread, len(p.Recent.Routes()))
		}
	}
	if got := strings.Join(progress, " "); got != "0/6 1/6 2/6 3/6 4/6 5/6 6/6" {
		t.Errorf("progress %s", got)
	}
}
