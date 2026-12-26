package cli

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"j-mon/internal/pull"
	"j-mon/internal/storage"
)

type followTiming struct {
	// Failed sessions are retried with backoff between these bounds: quick
	// enough that a blip is invisible, slow enough that a host that is down
	// is not hammered with SSH handshakes.
	retryMin, retryMax time.Duration
	// stall ends a session that has not caught up and has sent nothing for
	// this long. ssh notices a dead connection, but not a hung remote command.
	stall time.Duration
	// heartbeat is how often an open session is recorded as still healthy.
	heartbeat time.Duration
}

var defaultTiming = followTiming{
	retryMin:  2 * time.Second,
	retryMax:  2 * time.Minute,
	stall:     2 * time.Minute,
	heartbeat: 30 * time.Second,
}

// PullAll pulls every target once, concurrently, and writes one line per
// target to report. It returns an error only if every target failed: a
// fleet with one host unreachable is still worth displaying, and that host
// shows as stale in the views, which is the finding.
func PullAll(ctx context.Context, store *storage.Store, targets []string, o pull.Options, report io.Writer) error {
	results := make([]string, len(targets))
	failed := 0
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			opts := o
			opts.Target = target
			opts.Follow = false
			res, err := pull.Run(ctx, store, opts)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed++
				results[i] = fmt.Sprintf("pull %s failed: %v", target, err)
				return
			}
			results[i] = "pulled " + summary(res)
		}()
	}
	wg.Wait()
	for _, line := range results {
		fmt.Fprintln(report, line)
	}
	if failed == len(targets) && failed > 0 {
		return fmt.Errorf("could not pull from any host")
	}
	return nil
}

func summary(r pull.Result) string {
	host := r.HostID
	if host == "" {
		host = "?"
	}
	s := fmt.Sprintf("%s from %s: %d new, %d already held", host, r.Target, r.Accepted, r.Duplicate)
	if r.Rejected > 0 {
		s += fmt.Sprintf(", %d invalid and discarded", r.Rejected)
	}
	return s
}

// Followers keeps a live pull session open to each target, reconnecting
// when one drops, and tracks a one-line state for each to show the user.
type Followers struct {
	mu     sync.Mutex
	state  map[string]string
	wg     sync.WaitGroup
	timing followTiming
}

// StartFollowing opens a follow session per target. They run until ctx is
// cancelled.
func StartFollowing(ctx context.Context, store *storage.Store, targets []string, o pull.Options, log *slog.Logger) *Followers {
	return startFollowing(ctx, store, targets, o, log, nil)
}

func startFollowing(ctx context.Context, store *storage.Store, targets []string, o pull.Options, log *slog.Logger, rec *recorder) *Followers {
	f := &Followers{state: make(map[string]string), timing: defaultTiming}
	f.start(ctx, store, targets, o, log, rec)
	return f
}

func (f *Followers) start(ctx context.Context, store *storage.Store, targets []string, o pull.Options, log *slog.Logger, rec *recorder) {
	for _, target := range targets {
		f.set(target, "connecting")
		f.wg.Add(1)
		go func() {
			defer f.wg.Done()
			f.follow(ctx, store, target, o, log, rec)
		}()
	}
}

// Wait returns once every session has ended after ctx was cancelled, or
// after timeout, reporting whether they all did.
func (f *Followers) Wait(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() { f.wg.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

func (f *Followers) follow(ctx context.Context, store *storage.Store, target string, o pull.Options, log *slog.Logger, rec *recorder) {
	o.Target = target
	o.Follow = true

	wait := f.timing.retryMin
	lastReason := ""
	for ctx.Err() == nil {
		start := time.Now()
		res, err := f.session(ctx, store, o, log, rec)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			err = fmt.Errorf("session closed")
		}
		// A host that stays down would otherwise log the same line for days.
		level := slog.LevelWarn
		if err.Error() == lastReason && !res.CaughtUp {
			level = slog.LevelDebug
		}
		lastReason = err.Error()
		log.Log(ctx, level, "pull session ended", slog.String("target", target), slog.Any("err", err),
			slog.Int("accepted", res.Accepted))
		rec.failed(ctx, target, err)
		// A session that ran a while was healthy; start the backoff over.
		if time.Since(start) > f.timing.retryMax {
			wait = f.timing.retryMin
		}
		f.set(target, fmt.Sprintf("retrying in %s (%s)", wait, oneLine(err.Error())))
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, f.timing.retryMax)
	}
}

func (f *Followers) set(target, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state[target] = state
}

// Status is a one-line summary of every session, for a view's header.
func (f *Followers) Status() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	parts := make([]string, 0, len(f.state))
	for target, state := range f.state {
		parts = append(parts, target+": "+state)
	}
	sort.Strings(parts)
	return "pulling " + strings.Join(parts, "  ·  ")
}

// oneLine trims an error to something that fits in a header.
func oneLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 100 {
		s = s[:99] + "…"
	}
	return s
}

// Prune applies retention after a pull. `serve` sweeps on a timer; a
// collector that only ever pulls has no timer, so it sweeps here instead.
func Prune(ctx context.Context, store *storage.Store, retention time.Duration) error {
	if retention == 0 {
		return nil
	}
	_, err := store.Prune(ctx, time.Now().Add(-retention))
	return err
}
