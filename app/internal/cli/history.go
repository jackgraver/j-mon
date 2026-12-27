package cli

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"time"

	"j-mon/internal/pull"
	"j-mon/internal/query"
	"j-mon/internal/storage"
	"j-mon/internal/view"
)

// Pulls prints the history of pulls, newest first.
func Pulls(ctx context.Context, src query.Source, out io.Writer, f query.PullFilter) error {
	pulls, err := src.Pulls(ctx, f)
	if err != nil {
		return err
	}
	return view.Pulls(out, pulls, displayOptions(out))
}

// historyTimeout bounds each write to the history, so that a database that is
// locked can hold up a pull, or exiting, only so long.
const historyTimeout = 5 * time.Second

var errClosed = errors.New("connection closed")

// runRecorded is pull.Run, keeping a record of the pull in the history that is
// refreshed at every interval, and when a live connection catches up. It
// returns the final record too. The pull is measured with o.Meter, if set.
func runRecorded(ctx context.Context, store *storage.Store, o pull.Options, every time.Duration) (pull.Result, query.Pull, error) {
	h := &history{store: store, log: o.Log, meter: cmp.Or(o.Meter, &pull.Meter{}), live: make(chan struct{})}
	h.pull = query.Pull{ID: o.ConnID, Target: o.Target, Live: o.Follow, Started: time.Now()}
	o.Meter = h.meter
	onProgress := o.OnProgress
	o.OnProgress = func(r pull.Result) {
		h.progress(r)
		if onProgress != nil {
			onProgress(r)
		}
	}

	h.save(ctx)
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		live := h.live
		for {
			select {
			case <-live:
				live = nil // closed, so it would be ready forever
				h.save(ctx)
			case <-ticker.C:
				h.save(ctx)
			case <-ctx.Done():
				// Written now as well as below: ssh can take seconds to give
				// up, and the process may not wait for it.
				h.end(ctx, nil)
				return
			case <-done:
				return
			}
		}
	}()

	res, err := pull.Run(ctx, store, o)
	close(done)
	<-stopped
	h.progress(res)
	return res, h.end(ctx, err), err
}

type history struct {
	store *storage.Store
	log   *slog.Logger
	meter *pull.Meter
	live  chan struct{} // closed once a live connection has caught up

	mu     sync.Mutex
	pull   query.Pull
	last   pull.Result
	warned bool
}

func (h *history) progress(r pull.Result) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.last = r
	if r.CaughtUp && h.pull.CaughtUp == nil {
		now := time.Now()
		h.pull.CaughtUp = &now
		if h.pull.Live {
			close(h.live)
		}
	}
}

func (h *history) save(ctx context.Context) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.write(ctx)
}

func (h *history) end(ctx context.Context, err error) query.Pull {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	h.pull.Ended = &now
	h.pull.Result, h.pull.Error = outcome(ctx, h.pull.Live, h.last, err)
	h.write(ctx)
	return h.pull
}

// write needs mu. The pull matters more than its record, so a failure is
// logged, once, and that is all.
func (h *history) write(ctx context.Context) {
	p, r := &h.pull, &h.last
	p.Updated = time.Now()
	p.HostID, p.Accepted, p.Duplicate, p.Rejected = r.HostID, r.Accepted, r.Duplicate, r.Rejected
	p.ReceivedBytes, p.AgentVersion = h.meter.Received(), h.meter.AgentVersion()
	p.WaitMs, p.SaveMs = h.meter.Waiting().Milliseconds(), h.meter.Saving().Milliseconds()

	// The end of a pull that was cancelled still has to be recorded.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), historyTimeout)
	defer cancel()
	if err := h.store.SavePull(ctx, *p); err != nil && !h.warned {
		h.warned = true
		if h.log != nil {
			h.log.Warn("pull history not recorded", slog.String("target", p.Target), slog.Any("err", err))
		}
	}
}

func outcome(ctx context.Context, live bool, r pull.Result, err error) (query.PullResult, string) {
	rejection := ""
	if r.FirstRejection != nil {
		rejection = reason(r.Target, r.FirstRejection)
	}
	switch cause := context.Cause(ctx); {
	case errors.Is(cause, errStalled):
		return query.PullFailed, reason(r.Target, cause)
	case cause != nil && r.CaughtUp && (live || err == nil):
		return query.PullOK, rejection
	case cause != nil:
		return query.PullInterrupted, rejection
	case err == nil && live:
		err = errClosed
	}
	if err != nil {
		return query.PullFailed, reason(r.Target, err)
	}
	return query.PullOK, rejection
}
