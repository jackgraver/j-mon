package logs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"j-mon/internal/logs/tui"
	"j-mon/internal/pull"
)

var excerptAt = time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)

// fakeCommand puts a script called name first on the PATH, which records its
// arguments.
func fakeCommand(t *testing.T, name, script string) (args func() string) {
	t.Helper()
	dir := t.TempDir()
	record := filepath.Join(dir, "args")
	body := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" > %q\n%s\n", record, script)
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return func() string { b, _ := os.ReadFile(record); return string(b) }
}

func journalLine(at time.Time, src, msg string) string {
	return fmt.Sprintf(`echo '{"cursor":"x","t":%d,"src":%q,"msg":%q}'`, at.UnixMicro(), src, msg)
}

func startExcerpt(t *testing.T, target string) tui.Feed {
	t.Helper()
	feed, err := Excerpt{Target: target, Names: []string{"backend", "shop-backend-1"}, From: excerptAt.Add(-1500 * time.Millisecond), To: excerptAt}.Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return feed
}

func drain(feed tui.Feed) string {
	var got []string
	for line := range feed.Lines() {
		got = append(got, line)
	}
	return strings.Join(got, "\n")
}

func TestExcerptIsBoundedAndOnlyTheService(t *testing.T) {
	args := fakeCommand(t, "j-mon-agent", strings.Join([]string{
		journalLine(excerptAt.Add(-time.Second), "backend", "first"),
		journalLine(excerptAt.Add(-time.Second), "other", "same syslog identifier"),
		"echo not json",
		journalLine(excerptAt, "shop-backend-1", "last"),
		journalLine(excerptAt.Add(time.Microsecond), "backend", "too late"),
		"exec sleep 60",
	}, "\n"))
	feed := startExcerpt(t, pull.Local)
	began := time.Now()
	got := drain(feed)
	if err := feed.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	if !strings.Contains(got, "first") || !strings.Contains(got, "last") || strings.Count(got, "\n") != 1 {
		t.Errorf("lines:\n%s", got)
	}
	if time.Since(began) > 10*time.Second {
		t.Error("read on past the end")
	}
	if want := "logs\n--since\n@1794657598.500000\n--source\nbackend\n--source\nshop-backend-1\n"; args() != want {
		t.Errorf("args = %q, want %q", args(), want)
	}
}

func TestExcerptOverSSHNeverPrompts(t *testing.T) {
	args := fakeCommand(t, "ssh", "echo 'Permission denied (publickey).' >&2; exit 255")
	feed := startExcerpt(t, "jack@web")
	drain(feed)
	if err := feed.Close(); err == nil || !strings.Contains(err.Error(), "jack@web: Permission denied") {
		t.Errorf("Close: %v", err)
	}
	if got := args(); !strings.Contains(got, "BatchMode=yes\n") || !strings.Contains(got, "\n--\njack@web\nj-mon-agent logs --since @") {
		t.Errorf("ssh args = %q", got)
	}
}

func TestClosingAnExcerptStopsIt(t *testing.T) {
	fakeCommand(t, "j-mon-agent", "exec sleep 60")
	feed := startExcerpt(t, pull.Local)
	began := time.Now()
	if err := feed.Close(); err != nil || time.Since(began) > 10*time.Second {
		t.Errorf("Close took %s: %v", time.Since(began), err)
	}
}

func TestExcerptRefusesAnOptionAsDestination(t *testing.T) {
	if _, err := (Excerpt{Target: "-oProxyCommand=x"}).Start(context.Background()); err == nil {
		t.Error("accepted")
	}
}
