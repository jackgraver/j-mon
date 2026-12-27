package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"j-mon/internal/pull"
	"j-mon/internal/query"
	"j-mon/internal/storage"
)

// gapAllowance is how far apart the newest sample held and the next one on
// offer may be before missing sequence numbers count as a loss. Samples an
// agent thinned leave numbers out too, but never much more than a minute.
const gapAllowance = 3 * time.Minute

// stopGrace is how long follow sessions get to end. An agent that ignores
// its stdin closing is killed after 5s, see pull.Run.
const stopGrace = 8 * time.Second

const maxReasonBytes = 400

// Collect keeps a follow session open to each target until ctx is
// cancelled, recording in store how each is going.
func Collect(ctx context.Context, store *storage.Store, targets []string, o pull.Options, log *slog.Logger) (*Followers, error) {
	targets = slices.Compact(slices.Sorted(slices.Values(targets)))
	if err := store.SetTargets(ctx, targets); err != nil {
		return nil, err
	}
	return startFollowing(ctx, store, targets, o, log, &recorder{store: store, log: log}), nil
}

// recorder writes each target's progress to the database. A nil recorder
// records nothing, for sessions that only last as long as a view.
type recorder struct {
	store *storage.Store
	log   *slog.Logger
}

func (r *recorder) logging(log *slog.Logger) *recorder {
	if r == nil {
		return nil
	}
	return &recorder{store: r.store, log: log}
}

func (r *recorder) started(ctx context.Context, target string) {
	if r == nil {
		return
	}
	r.check(ctx, target, r.store.PullStarted(ctx, target, time.Now()))
}

func (r *recorder) succeeded(ctx context.Context, res pull.Result) {
	if r == nil {
		return
	}
	r.check(ctx, res.Target, r.store.PullSucceeded(ctx, res.Target, res.HostID, res.Cursor, time.Now()))
}

func (r *recorder) failed(ctx context.Context, target string, err error) {
	if r == nil {
		return
	}
	r.check(ctx, target, r.store.PullFailed(ctx, target, reason(target, err), time.Now()))
}

// reason is err as it is stored: without the target, which it is filed under,
// and with every line, since ssh may print a warning before what went wrong.
func reason(target string, err error) string {
	text := strings.TrimPrefix(err.Error(), target+": ")
	text = strings.Join(strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' }), " / ")
	if len(text) > maxReasonBytes {
		text = strings.ToValidUTF8(text[:maxReasonBytes], "") + "…"
	}
	return text
}

// resumed warns if the agent deleted samples this collector never received.
// The agent does that only for whoever acks them, or once its spool is full.
func (r *recorder) resumed(ctx context.Context, target, hostID string, at time.Time, seq uint64) {
	if r == nil {
		return
	}
	cursor, newest, err := r.store.PullPosition(ctx, target, hostID)
	if err != nil {
		r.check(ctx, target, err)
		return
	}
	if cursor == 0 || newest.IsZero() || seq <= cursor+1 || at.Sub(newest) <= gapAllowance {
		return
	}
	r.log.Warn("samples are missing: another collector may be pulling this server, or its backlog overflowed",
		slog.String("target", target), slog.String("host", hostID),
		slog.Time("from", newest), slog.Time("until", at))
	r.check(ctx, target, r.store.PullGap(ctx, target, newest, at))
}

func (r *recorder) check(ctx context.Context, target string, err error) {
	if err != nil && ctx.Err() == nil {
		r.log.Error("record pull state", slog.String("target", target), slog.Any("err", err))
	}
}

var errStalled = errors.New("connected, but the offsite agent sent nothing")

func (f *Followers) session(ctx context.Context, store *storage.Store, o pull.Options, log *slog.Logger, rec *recorder) (pull.Result, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	progress := make(chan pull.Result)
	o.OnProgress = func(r pull.Result) {
		select {
		case progress <- r:
		case <-ctx.Done():
		}
	}
	o.OnFirst = func(hostID string, at time.Time, seq uint64) { rec.resumed(ctx, o.Target, hostID, at, seq) }

	var res pull.Result
	var err error
	done := make(chan struct{})
	rec.started(ctx, o.Target)
	f.note(o.Target, func(t *query.TargetStatus) { now := time.Now(); t.LastAttempt = &now })
	go func() {
		defer close(done)
		res, _, err = runRecorded(ctx, store, o, f.timing.heartbeat)
	}()

	stall := time.NewTimer(f.timing.stall)
	defer stall.Stop()
	heartbeat := time.NewTicker(f.timing.heartbeat)
	defer heartbeat.Stop()
	var last pull.Result
	for {
		select {
		case r := <-progress:
			stall.Reset(f.timing.stall)
			if r.CaughtUp && !last.CaughtUp {
				log.Info("live connection caught up", slog.String("target", o.Target), slog.String("host", r.HostID),
					slog.Int("new", r.Accepted), slog.Int("already_held", r.Duplicate))
				rec.succeeded(ctx, r)
				f.noteLive(r)
			}
			last = r
			if r.CaughtUp {
				f.set(o.Target, "live")
			} else {
				f.set(o.Target, fmt.Sprintf("catching up, %d samples", r.Accepted+r.Duplicate))
			}
		case <-heartbeat.C:
			if last.CaughtUp {
				rec.succeeded(ctx, last)
				f.noteLive(last)
			}
		case <-stall.C:
			// Once caught up, silence only means there are no new samples.
			if !last.CaughtUp {
				cancel(errStalled)
			}
		case <-done:
			if errors.Is(context.Cause(ctx), errStalled) {
				err = fmt.Errorf("%s: %w for %s", o.Target, errStalled, f.timing.stall)
			}
			return res, err
		}
	}
}
