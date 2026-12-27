package journal

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestShellQuote(t *testing.T) {
	cases := map[string]string{
		"-1h":              "-1h",
		"backend":          "backend",
		"2026-11-16 10:00": "'2026-11-16 10:00'",
		"it's":             `'it'\''s'`,
		"":                 "''",
		"$(reboot)":        "'$(reboot)'",
	}
	for in, want := range cases {
		if got := ShellQuote(in); got != want {
			t.Errorf("ShellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestRead(t *testing.T) {
	ctx := context.Background()
	stub := func(script string) []string { return []string{"sh", "-c", script} }
	var lines []string
	keep := func(line string) error { lines = append(lines, line); return nil }

	// sh -c takes what follows the script as $0, $1...: "--", the target and
	// the remote command.
	q := Query{Since: "2026-12-01 10:00", Lines: 5, Sources: []string{"web", "it's"}}
	if err := Read(ctx, stub(`echo "$1"; echo "$2"`), "me@web", q, keep); err != nil {
		t.Fatal(err)
	}
	want := []string{"me@web", `j-mon-agent logs --since '2026-12-01 10:00' --lines 5 --source web --source 'it'\''s'`}
	if !reflect.DeepEqual(lines, want) {
		t.Errorf("ran %q", lines)
	}

	if err := Read(ctx, stub("echo no route to host >&2; exit 255"), "web", Query{}, keep); err == nil || err.Error() != "no route to host" {
		t.Errorf("failed ssh: %v", err)
	}
	if err := Read(ctx, stub("true"), "-oProxyCommand=x", Query{}, keep); err == nil || !strings.Contains(err.Error(), "invalid") {
		t.Errorf("a target that is an option: %v", err)
	}

	stop := errors.New("stop")
	started := time.Now()
	err := Read(ctx, stub("echo one; sleep 30"), "web", Query{}, func(string) error { return stop })
	if !errors.Is(err, stop) || time.Since(started) > 10*time.Second {
		t.Errorf("stopped early: %v after %s", err, time.Since(started))
	}

	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if err := Read(short, stub("sleep 30"), "web", Query{}, keep); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("timed out: %v", err)
	}
}
