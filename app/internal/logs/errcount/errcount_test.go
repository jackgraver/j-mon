package errcount

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"j-mon/internal/logs/logline"
)

func TestCount(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	var b strings.Builder
	line := func(ago time.Duration, src, extra, msg string) {
		fmt.Fprintf(&b, `{"cursor":"x","t":%d,"src":%q%s,"msg":%q}`+"\n", now.Add(-ago).UnixMicro(), src, extra, msg)
	}
	line(3*time.Hour, "web", "", "ERROR before both periods")
	line(70*time.Minute, "sshd", `,"sys":true`, "a line that only shows how far back the journal goes")
	line(40*time.Minute, "web", "", "ERROR one")
	line(30*time.Minute, "db", "", "all good")
	line(10*time.Minute, "web", "", "ERROR two")
	line(10*time.Minute, "web", "", "    at trace (line 1)")
	line(9*time.Minute, "web", `,"pri":3`, "three, by priority")
	line(9*time.Minute, "web", "", "WARN not an error")
	line(8*time.Minute, "sshd", `,"sys":true`, "error: the system's own")
	line(time.Minute, "api", "", `{"level":"error","msg":"four"}`)

	got, err := Count(strings.NewReader(b.String()), now, 15*time.Minute, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	want := &Counts{Earlier: 55 * time.Minute, Services: []Service{
		{"api", 1, 0, []time.Time{now.Add(-time.Minute)}},
		{"web", 2, 1, []time.Time{now.Add(-40 * time.Minute), now.Add(-10 * time.Minute), now.Add(-9 * time.Minute)}},
	}}
	for _, s := range got.Services {
		for i := range s.Times {
			s.Times[i] = s.Times[i].UTC()
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}

	if got, err := Count(strings.NewReader(""), now, 15*time.Minute, time.Hour); err != nil || got.Earlier != 0 {
		t.Errorf("empty journal: %+v, %v", got, err)
	}
}

func TestReadReportsWhatSSHSaid(t *testing.T) {
	_, err := Read(context.Background(), []string{"sh", "-c", "echo no route to host >&2; exit 255"}, "web", time.Now(), time.Minute, time.Hour, nil)
	if err == nil || err.Error() != "no route to host" {
		t.Errorf("got %v", err)
	}
	if _, err := Read(context.Background(), []string{"ssh"}, "-oProxyCommand=x", time.Now(), time.Minute, time.Hour, nil); err == nil {
		t.Error("a target that is an option was accepted")
	}
}

func TestReadLimitsLinesOnlyWhenThereAreTooMany(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct{ logged, reads int }{{maxLines, 1}, {maxLines + 1, 2}} {
		commands := filepath.Join(t.TempDir(), "commands")
		script := fmt.Sprintf(`echo "$2" >> %s
case $2 in *--lines*) n=%d;; *) n=%d;; esac
yes '{"cursor":"x","t":%d,"src":"web","msg":"ERROR broken"}' | head -n $n`, commands, maxLines, tc.logged, now.UnixMicro())
		seen := 0
		got, err := Read(context.Background(), []string{"sh", "-c", script}, "web", now, time.Minute, time.Hour, func(string, *logline.Entry) { seen++ })
		if err != nil {
			t.Fatal(err)
		}
		if seen != maxLines || len(got.Services) != 1 || got.Services[0].Recent != maxLines {
			t.Errorf("%d logged: saw %d lines, counted errors for %d services", tc.logged, seen, len(got.Services))
		}
		data, _ := os.ReadFile(commands)
		if reads := strings.Count(string(data), "\n"); reads != tc.reads {
			t.Errorf("%d logged: ran %q", tc.logged, data)
		}
	}
}
