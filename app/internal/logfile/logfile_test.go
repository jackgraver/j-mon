package logfile

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"j-mon/internal/logs/load"
	"j-mon/internal/logs/logline"
)

func open(t *testing.T, path string, max int64) *File {
	t.Helper()
	f, err := Open(path, max)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func TestTheLogViewerReadsIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "collector.log")
	log := slog.New(open(t, path, MaxBytes).Handler())
	log.Debug("too detailed")
	before := time.Now()
	log.With(ConnKey, "abcd1234").Warn("pull failed", "took", 90*time.Second,
		"err", errors.New("ssh: no route\nto host level=info"))

	set, err := load.Load([]string{path}, nil, nil)
	if err != nil || len(set.Entries) != 1 {
		t.Fatalf("entries = %+v, %v", set, err)
	}
	e := set.Entries[0]
	if e.Level != logline.LevelWarn || e.Time.Before(before.Add(-time.Second)) || e.Time.After(time.Now()) {
		t.Errorf("level %v, time %v", e.Level, e.Time)
	}
	for _, want := range []string{"pull failed", "conn=abcd1234", "took=1m30s", "no route"} {
		if !strings.Contains(e.Summary, want) {
			t.Errorf("summary %q lacks %q", e.Summary, want)
		}
	}
}

func TestEachMessageIsLoggedOncePerConnection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "collector.log")
	log := slog.New(open(t, path, MaxBytes).Handler())
	for _, id := range []string{"a", "b"} {
		conn := log.With(ConnKey, id)
		for range 50 {
			conn.With("host", "web").Warn("discarded invalid samples")
		}
		conn.Info("ended")
	}
	log.Error("prune")
	log.Error("prune")
	if n := len(lines(t, path)); n != 6 {
		t.Errorf("%d lines, want 6", n)
	}
}

func TestRotationKeepsOneOldFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "collector.log")
	f := open(t, path, 100)
	for i := range 30 {
		if _, err := fmt.Fprintf(f, "line %02d %s\n", i, strings.Repeat("x", 20)); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{path, path + ".1"} {
		if info, err := os.Stat(p); err != nil || info.Size() > 100 || info.Size() == 0 {
			t.Errorf("%s: %v, %v", p, info, err)
		}
	}
	if l := lines(t, path); !strings.HasPrefix(l[len(l)-1], "line 29") {
		t.Errorf("last line = %q", l[len(l)-1])
	}
	if files, _ := filepath.Glob(path + "*"); len(files) != 2 {
		t.Errorf("files = %v", files)
	}
}

func TestADeletedLogStartsAgain(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "j-mon")
	path := filepath.Join(dir, "collector.log")
	f := open(t, path, 100)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("back\n")); err != nil || len(lines(t, path)) != 1 {
		t.Errorf("after deletion: %v", err)
	}
}

const helperEnv = "J_MON_TEST_LOG_WRITER"

const linesPerWriter = 500

// Not a test: what TestProcessesShareTheFile runs in each process.
func TestHelperWriter(t *testing.T) {
	path := os.Getenv(helperEnv)
	if path == "" {
		t.Skip("only run by TestProcessesShareTheFile")
	}
	// Sized to rotate once over all writers, so that no line is dropped.
	log := slog.New(open(t, path, 200<<10).Handler())
	for i := range linesPerWriter {
		log.Info("shared", "pid", os.Getpid(), "i", i, "pad", strings.Repeat("x", 40))
	}
}

func TestProcessesShareTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "collector.log")
	const writers = 4
	var cmds []*exec.Cmd
	for range writers {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperWriter$")
		cmd.Env = append(os.Environ(), helperEnv+"="+path)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, cmd)
	}
	for _, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	for _, line := range append(lines(t, path+".1"), lines(t, path)...) {
		var r struct{ Pid, I int }
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("torn line %q: %v", line, err)
		}
		seen[fmt.Sprint(r.Pid, r.I)] = true
	}
	if len(seen) != writers*linesPerWriter {
		t.Errorf("%d lines survived, want %d", len(seen), writers*linesPerWriter)
	}
}

func lines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for s := bufio.NewScanner(bytes.NewReader(b)); s.Scan(); {
		out = append(out, s.Text())
	}
	return out
}
