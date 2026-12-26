package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/pull"
	"j-mon/internal/query"
	"j-mon/internal/storage"
)

// collect runs a collector whose ssh is a script that sees the target as $T,
// and returns a way to wait for a target to reach some condition.
func collect(t *testing.T, store *storage.Store, script string, targets ...string) (wait func(target string, ok func(query.TargetStatus) bool), stop func(), log *syncBuffer) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ssh")
	script = "#!/bin/sh\nwhile [ \"$1\" != -- ]; do shift; done\nT=$2\n" + script
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	log = &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(log, nil))
	ctx, cancel := context.WithCancel(context.Background())
	if err := store.SetTargets(ctx, targets); err != nil {
		t.Fatal(err)
	}
	f := &Followers{state: map[string]string{}, timing: followTiming{
		retryMin: 10 * time.Millisecond, retryMax: 40 * time.Millisecond, stall: 300 * time.Millisecond, heartbeat: 20 * time.Millisecond,
	}}
	f.start(ctx, store, targets, pull.Options{SSH: []string{path}}, logger, &recorder{store: store, log: logger})
	stop = func() {
		cancel()
		if !f.Wait(8 * time.Second) {
			t.Error("sessions did not end")
		}
	}
	t.Cleanup(stop)

	wait = func(target string, ok func(query.TargetStatus) bool) {
		t.Helper()
		var all []query.TargetStatus
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			var err error
			if all, err = store.Targets(context.Background()); err != nil {
				t.Fatal(err)
			}
			for _, s := range all {
				if s.Target == target && ok(s) {
					return
				}
			}
		}
		t.Fatalf("%s never got there: %s\nlog: %s", target, mustJSON(t, all), log)
	}
	return wait, stop, log
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func openStore(t *testing.T) *storage.Store {
	t.Helper()
	store, err := storage.Open(filepath.Join(t.TempDir(), "j-mon.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func frame(t *testing.T, cursor uint64, at time.Time) string {
	t.Helper()
	metrics, err := protocol.MarshalJSON(protocol.Encode(&protocol.Report{
		Host:    protocol.Host{ID: "web-01"},
		Samples: []protocol.Sample{{At: at, UptimeSecs: 1000, Memory: protocol.Memory{TotalBytes: 100, UsedBytes: 40}}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	return mustJSON(t, protocol.PullFrame{Cursor: cursor, Metrics: metrics})
}

const caughtUp = `{"caught_up":true}`

func isLive(s query.TargetStatus) bool    { return s.State(time.Now()) == query.TargetLive }
func isFailing(s query.TargetStatus) bool { return s.Failures >= 3 }

func TestABadHostDoesNotAffectTheOthers(t *testing.T) {
	script := fmt.Sprintf(`case $T in
bad) echo "no route to host" >&2; exit 255;;
hung) while read -r _; do :; done;;
*) echo '%s'; echo '%s'; while read -r _; do :; done;;
esac`, frame(t, 1, time.Now()), caughtUp)
	wait, _, log := collect(t, openStore(t), script, "bad", "good", "hung")

	wait("good", isLive)
	wait("bad", isFailing)
	wait("hung", func(s query.TargetStatus) bool { return strings.Contains(s.LastError, "sent nothing") })

	var before time.Time
	wait("good", func(s query.TargetStatus) bool { before = *s.LastSuccess; return s.Failures == 0 })
	wait("good", func(s query.TargetStatus) bool { return s.LastSuccess.After(before) }) // idle, but still refreshed

	if n := strings.Count(log.String(), "no route to host"); n != 1 {
		t.Errorf("a host that stays down was logged %d times, want once: %s", n, log)
	}
}

func TestAHostThatReturnsIsPickedUp(t *testing.T) {
	up := filepath.Join(t.TempDir(), "up")
	script := fmt.Sprintf(`[ -e %q ] || exit 255
echo '%s'; echo '%s'; while read -r _; do :; done`, up, frame(t, 1, time.Now()), caughtUp)
	wait, _, _ := collect(t, openStore(t), script, "web")

	wait("web", isFailing)
	if err := os.WriteFile(up, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	wait("web", isLive)
}

func TestSamplesTakenByAnotherCollectorAreNoticed(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name   string
		cursor uint64
		at     time.Time
		gap    bool
	}{
		{"taken", 500, now, true},
		{"agent was off", 11, now, false},
		{"thinned", 40, now.Add(-59 * time.Minute), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := openStore(t)
			script := func(cursor uint64, at time.Time) string {
				return fmt.Sprintf("echo '%s'; echo '%s'; while read -r _; do :; done", frame(t, cursor, at), caughtUp)
			}
			wait, stop, _ := collect(t, store, script(10, now.Add(-time.Hour)), "web")
			wait("web", isLive)
			stop()

			wait, _, log := collect(t, store, script(tc.cursor, tc.at), "web")
			wait("web", func(s query.TargetStatus) bool {
				cursor, _, err := store.PullPosition(context.Background(), "web", "web-01")
				return err == nil && cursor == tc.cursor
			})
			wait("web", func(s query.TargetStatus) bool { return (s.GapFrom != nil) == tc.gap })
			if strings.Contains(log.String(), "another collector") != tc.gap {
				t.Errorf("log = %s", log)
			}
		})
	}
}
