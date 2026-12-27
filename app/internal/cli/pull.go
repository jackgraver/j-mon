package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"j-mon/internal/logfile"
	"j-mon/internal/progress"
	"j-mon/internal/pull"
	"j-mon/internal/query"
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

// PullAll pulls every target once, concurrently, showing how each is going on
// p, and writes one line per target to report as it ends. It returns an error
// only if every target failed: a
// fleet with one host unreachable is still worth displaying, and that host
// shows as stale in the views, which is the finding. log gets how each pull
// went, which report has in its own words.
func PullAll(ctx context.Context, store *storage.Store, targets []string, o pull.Options, log *slog.Logger, p *progress.Progress, report io.Writer) error {
	_, err := PullEach(ctx, store, targets, o, log, p, report)
	return err
}

// PullEach is PullAll, also returning how each target went. That is for the
// caller only: a one-shot pull goes in the history, but not in pull_targets.
func PullEach(ctx context.Context, store *storage.Store, targets []string, o pull.Options, log *slog.Logger, p *progress.Progress, report io.Writer) ([]query.TargetStatus, error) {
	report = p.Around(report)
	outcomes := make([]query.TargetStatus, len(targets))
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
			opts.ConnID = pull.NewConnID()
			opts.Meter = &pull.Meter{}
			row := startPulling(p, target, opts.Meter, cmp.Or(opts.Stall, pull.DefaultStall))
			opts.OnProgress = row.update
			log := log.With(slog.String(logfile.ConnKey, opts.ConnID), slog.String("target", target))
			if opts.Log != nil {
				opts.Log = opts.Log.With(slog.String(logfile.ConnKey, opts.ConnID))
			}
			started := time.Now()
			log.Info("pull started")
			res, record, err := runRecorded(ctx, store, opts, defaultTiming.heartbeat)
			logPull(log, record)
			row.row.End()
			ended := time.Now()
			outcomes[i] = query.TargetStatus{Target: target, HostID: res.HostID, LastAttempt: &started}
			if err != nil {
				outcomes[i].Failures = 1
				outcomes[i].LastError, outcomes[i].LastErrorAt = reason(target, err), &ended
			} else {
				outcomes[i].LastSuccess = &ended
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed++
				fmt.Fprintf(report, "pull %s failed: %v\n", target, err)
				return
			}
			fmt.Fprintf(report, "pulled %s in %.1fs\n", summary(res), ended.Sub(started).Seconds())
		}()
	}
	wg.Wait()
	if failed == len(targets) && failed > 0 {
		return outcomes, fmt.Errorf("could not pull from any server")
	}
	return outcomes, nil
}

func logPull(log *slog.Logger, p query.Pull) {
	level, msg := slog.LevelInfo, "pull finished"
	if p.Result != query.PullOK {
		level, msg = slog.LevelWarn, "pull "+string(p.Result)
	}
	attrs := []slog.Attr{
		slog.String("host", p.HostID), slog.String("agent", p.AgentVersion),
		slog.Int("new", p.Accepted), slog.Int("already_held", p.Duplicate), slog.Int("rejected", p.Rejected),
		slog.Uint64("received_bytes", p.ReceivedBytes),
		slog.Duration("took", p.Ended.Sub(p.Started).Round(time.Millisecond)),
		slog.Duration("waiting", time.Duration(p.WaitMs)*time.Millisecond),
		slog.Duration("saving", time.Duration(p.SaveMs)*time.Millisecond),
	}
	if p.Error != "" {
		attrs = append(attrs, slog.String("err", p.Error))
	}
	log.LogAttrs(context.Background(), level, msg, attrs...)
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
	status map[string]*query.TargetStatus
	wg     sync.WaitGroup
	timing followTiming
	cancel context.CancelFunc
}

// StartFollowing opens a follow session per target. They run until ctx is
// cancelled or Stop is called.
func StartFollowing(ctx context.Context, store *storage.Store, targets []string, o pull.Options, log *slog.Logger) *Followers {
	return startFollowing(ctx, store, targets, o, log, nil)
}

func startFollowing(ctx context.Context, store *storage.Store, targets []string, o pull.Options, log *slog.Logger, rec *recorder) *Followers {
	ctx, cancel := context.WithCancel(ctx)
	f := &Followers{state: make(map[string]string), timing: defaultTiming, cancel: cancel}
	f.start(ctx, store, targets, o, log, rec)
	return f
}

func (f *Followers) start(ctx context.Context, store *storage.Store, targets []string, o pull.Options, log *slog.Logger, rec *recorder) {
	for _, target := range targets {
		f.set(target, connecting)
		f.note(target, func(*query.TargetStatus) {})
		f.wg.Add(1)
		go func() {
			defer f.wg.Done()
			f.follow(ctx, store, target, o, log, rec)
		}()
	}
}

// Stop ends every session and gives them a moment to record it. That is short
// because whoever pressed Ctrl-C is watching.
func (f *Followers) Stop() {
	f.cancel()
	f.Wait(2 * time.Second)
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
	base := log

	wait := f.timing.retryMin
	lastReason := ""
	for ctx.Err() == nil {
		start := time.Now()
		o.ConnID = pull.NewConnID()
		log = base.With(slog.String(logfile.ConnKey, o.ConnID))
		o.Log = log
		rec := rec.logging(log)
		res, err := f.session(ctx, store, o, log, rec)
		if ctx.Err() != nil {
			log.Info("live connection stopped", slog.String("target", target), slog.Int("accepted", res.Accepted))
			return
		}
		if err == nil {
			err = errClosed
		}
		// A host that stays down would otherwise log the same line for days.
		level := slog.LevelWarn
		if err.Error() == lastReason && !res.CaughtUp {
			level = slog.LevelDebug
		}
		lastReason = err.Error()
		log.Log(ctx, level, "live connection ended", slog.String("target", target), slog.Any("err", err),
			slog.Int("accepted", res.Accepted))
		rec.failed(ctx, target, err)
		f.note(target, func(t *query.TargetStatus) {
			now := time.Now()
			t.Failures++
			t.LastError, t.LastErrorAt = reason(target, err), &now
		})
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

// The states, or how they begin, of a session that is not live yet.
const (
	connecting = "connecting"
	catchingUp = "catching up, "
)

// Settled reports whether every session is live or waiting to retry.
func (f *Followers) Settled() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, state := range f.state {
		if state == connecting || strings.HasPrefix(state, catchingUp) {
			return false
		}
	}
	return true
}

func (f *Followers) set(target, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state[target] = state
}

// note updates what Targets reports of target. It is kept apart from what a
// recorder writes, since sessions behind a view record nothing.
func (f *Followers) note(target string, update func(*query.TargetStatus)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.status[target]
	if t == nil {
		if f.status == nil {
			f.status = map[string]*query.TargetStatus{}
		}
		t = &query.TargetStatus{Target: target}
		f.status[target] = t
	}
	update(t)
}

func (f *Followers) noteLive(r pull.Result) {
	f.note(r.Target, func(t *query.TargetStatus) {
		now := time.Now()
		t.HostID, t.LastSuccess, t.Failures = r.HostID, &now, 0
	})
}

// Targets is how each session is going, as query.Source.Targets has it for
// an always-on collector's.
func (f *Followers) Targets() []query.TargetStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]query.TargetStatus, 0, len(f.status))
	for _, target := range slices.Sorted(maps.Keys(f.status)) {
		out = append(out, *f.status[target])
	}
	return out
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
