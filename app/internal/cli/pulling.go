package cli

import (
	"fmt"
	"sync"
	"time"

	"j-mon/internal/progress"
	"j-mon/internal/pull"
	"j-mon/internal/view"
)

// quietAfter is how long nothing may arrive before the row mentions it.
const quietAfter = 10 * time.Second

// pulling is the progress row of one pull.
type pulling struct {
	row     *progress.Row
	target  string
	started time.Time
	meter   *pull.Meter
	stall   time.Duration

	mu   sync.Mutex
	last pull.Result
}

func startPulling(p *progress.Progress, target string, meter *pull.Meter, stall time.Duration) *pulling {
	t := &pulling{target: target, started: time.Now(), meter: meter, stall: stall}
	t.row = p.Row(t.text)
	t.row.Say()
	return t
}

func (t *pulling) update(r pull.Result) {
	t.mu.Lock()
	offered := t.last.Offered() == 0 && r.Offered() > 0
	t.last = r
	t.mu.Unlock()
	if offered {
		t.row.Say()
	}
}

func (t *pulling) text() string {
	t.mu.Lock()
	r := t.last
	t.mu.Unlock()

	text := t.target + ": "
	switch {
	case !r.Answered():
		return text + "connecting, " + progress.Elapsed(t.started) + givingUp(t.meter.WaitingSince(), t.stall)
	case fetched(r) == 0 && r.Offered() > 0:
		text += fmt.Sprintf("about %d samples to fetch, ", r.Offered())
	default:
		text += fetching(r) + ", "
	}
	text += view.Bytes(t.meter.Received()) + " received"
	if !r.Newest.IsZero() {
		text += ", up to " + progress.Moment(r.Newest)
	}
	since := t.meter.WaitingSince()
	if note := givingUp(since, t.stall); note != "" {
		text += ", nothing for " + progress.Elapsed(since) + note
	}
	return text
}

// givingUp says when a pull that has waited since then will be given up on, if
// it has been a while.
func givingUp(since time.Time, stall time.Duration) string {
	if since.IsZero() || time.Since(since) < quietAfter {
		return ""
	}
	return fmt.Sprintf(" (gives up after %s)", stall)
}

func fetched(r pull.Result) int { return r.Accepted + r.Duplicate + r.Rejected }

// fetching is how far a pull has got.
func fetching(r pull.Result) string {
	text := fmt.Sprintf("%d samples", fetched(r))
	if percent, ok := r.Percent(); ok {
		text += fmt.Sprintf(" (%d%%)", percent)
	}
	return text
}
