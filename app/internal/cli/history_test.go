package cli

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"j-mon/internal/pull"
	"j-mon/internal/query"
	"j-mon/internal/storage"
)

func pullsIn(t *testing.T, store *storage.Store) []query.Pull {
	t.Helper()
	pulls, err := store.Pulls(context.Background(), query.PullFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return pulls
}

func waitForPull(t *testing.T, store *storage.Store, ok func(query.Pull) bool) query.Pull {
	t.Helper()
	var last []query.Pull
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		last = pullsIn(t, store)
		for _, p := range last {
			if ok(p) {
				return p
			}
		}
	}
	t.Fatalf("no such pull in %s", mustJSON(t, last))
	return query.Pull{}
}

func TestOnDemandPullsAreRecorded(t *testing.T) {
	good := frame(t, 1, time.Now())
	future := frame(t, 2, time.Now().Add(100*time.Hour))
	for _, tc := range []struct {
		name, script, err            string
		result                       query.PullResult
		accepted, rejected, received int
	}{
		{"ok", fmt.Sprintf("sleep 0.05; echo '%s'; echo '%s'; cat >/dev/null; :", good, caughtUp), "", query.PullOK, 1, 0, len(good) + len(caughtUp) + 2},
		{"rejected", fmt.Sprintf("echo '%s'; echo '%s'; cat >/dev/null; :", future, caughtUp), "check the server's time sync", query.PullOK, 0, 1, len(future) + len(caughtUp) + 2},
		{"never connected", "echo no route to host >&2; exit 255", "no route to host", query.PullFailed, 0, 0, 0},
		{"cut off", fmt.Sprintf("echo '%s'; read -r _; :", good), "before the whole backlog was sent", query.PullFailed, 1, 0, len(good) + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := openStore(t)
			var screen, file, report syncBuffer
			_, _ = PullEach(context.Background(), store, []string{pull.Local}, pull.Options{
				AgentCommand: tc.script, Log: slog.New(slog.NewTextHandler(&screen, nil)),
			}, slog.New(slog.NewTextHandler(&file, nil)), nil, &report)

			pulls := pullsIn(t, store)
			if len(pulls) != 1 {
				t.Fatalf("pulls = %s", mustJSON(t, pulls))
			}
			p := pulls[0]
			if p.Result != tc.result || p.Live || p.Ended == nil || p.Target != pull.Local || p.Accepted != tc.accepted ||
				p.Rejected != tc.rejected || p.ReceivedBytes != uint64(tc.received) || !strings.Contains(p.Error, tc.err) || (tc.err == "") != (p.Error == "") {
				t.Errorf("pull = %s", mustJSON(t, p))
			}
			if tc.name == "ok" && (p.WaitMs < 50 || p.HostID != "web-01" || p.CaughtUp == nil) {
				t.Errorf("pull = %s", mustJSON(t, p))
			}
			if n := strings.Count(file.String(), "conn="+p.ID); p.ID == "" || n != 2 {
				t.Errorf("the log has %d lines with id %q, want 2: %s", n, p.ID, &file)
			}
			if tc.rejected > 0 && !strings.Contains(screen.String(), "conn="+p.ID) {
				t.Errorf("warning lacks the id: %s", &screen)
			}
		})
	}
}

func TestAnInterruptedPullIsRecorded(t *testing.T) {
	store := openStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = PullEach(ctx, store, []string{pull.Local}, pull.Options{
			AgentCommand: fmt.Sprintf("echo '%s'; while read -r _; do :; done", frame(t, 1, time.Now())),
		}, slog.New(slog.DiscardHandler), nil, &syncBuffer{})
	}()
	p := waitForPull(t, store, func(query.Pull) bool { return true })
	if p.Ended != nil || p.Result != "" {
		t.Errorf("while running: %s", mustJSON(t, p))
	}
	time.Sleep(100 * time.Millisecond)
	cancel()
	<-done
	if p := pullsIn(t, store)[0]; p.Result != query.PullInterrupted || p.Ended == nil || p.Accepted != 1 {
		t.Errorf("after: %s", mustJSON(t, p))
	}
}

func TestLiveConnectionsAreRecorded(t *testing.T) {
	store := openStore(t)
	script := fmt.Sprintf(`case $T in
bad) exit 255;;
hung) while read -r _; do :; done;;
*) echo '%s'; echo '%s'; while read -r _; do :; done;;
esac`, frame(t, 1, time.Now()), caughtUp)
	_, stop, log := collect(t, store, script, "good", "bad", "hung")

	good := func(p query.Pull) bool { return p.Target == "good" }
	open := waitForPull(t, store, func(p query.Pull) bool { return good(p) && p.CaughtUp != nil })
	if open.Ended != nil || !open.Live || open.Accepted != 1 || open.ReceivedBytes == 0 {
		t.Errorf("open connection = %s", mustJSON(t, open))
	}
	waitForPull(t, store, func(p query.Pull) bool { return good(p) && p.Updated.After(open.Updated) })
	bad := waitForPull(t, store, func(p query.Pull) bool { return p.Target == "bad" && p.Result == query.PullFailed })
	waitForPull(t, store, func(p query.Pull) bool {
		return p.Target == "hung" && p.Result == query.PullFailed && strings.Contains(p.Error, "sent nothing")
	})
	stop()

	p := waitForPull(t, store, good)
	if p.ID != open.ID || p.Result != query.PullOK || p.Ended == nil {
		t.Errorf("after stopping: %s", mustJSON(t, p))
	}
	for _, id := range []string{open.ID, bad.ID} {
		if id == "" {
			t.Error("a connection has no id")
		}
	}
	if !strings.Contains(log.String(), "conn="+open.ID) {
		t.Errorf("log lacks %s: %s", open.ID, log)
	}
}

func TestALiveConnectionIsRecordedAsSoonAsItCatchesUp(t *testing.T) {
	store := openStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _, _ = runRecorded(ctx, store, pull.Options{Target: pull.Local, ConnID: "x", Follow: true,
			AgentCommand: fmt.Sprintf("echo '%s'; echo '%s'; cat >/dev/null; :", frame(t, 1, time.Now()), caughtUp)}, time.Hour)
	}()
	p := waitForPull(t, store, func(p query.Pull) bool { return p.CaughtUp != nil })
	if p.Accepted != 1 || p.HostID != "web-01" || p.Ended != nil {
		t.Errorf("pull = %s", mustJSON(t, p))
	}
	cancel()
	<-done
}

func TestAPullSurvivesAHistoryThatCannotBeWritten(t *testing.T) {
	store := openStore(t)
	o := pull.Options{Target: pull.Local, ConnID: "x", AgentCommand: "exit 0"}
	var log syncBuffer
	o.Log = slog.New(slog.NewTextHandler(&log, nil))
	store.Close()
	_, _, err := runRecorded(context.Background(), store, o, time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "before the whole backlog was sent") {
		t.Errorf("err = %v, want the pull's own", err)
	}
	if n := strings.Count(log.String(), "history not recorded"); n != 1 {
		t.Errorf("logged %d times: %s", n, &log)
	}
}
