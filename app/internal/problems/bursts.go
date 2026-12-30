package problems

import (
	"fmt"
	"slices"
	"time"

	"j-mon/internal/grade"
)

const (
	// Errors this close together belong to one burst. A site with little
	// traffic logs an outage only as often as somebody visits.
	burstGap = 30 * time.Second
	// Fewer errors than this are what one broken page load can log.
	minBurstErrors = 5
)

// burst is a run of errors that a service logged close together.
type burst struct {
	errors      int
	first, last time.Time
}

// errorBursts finds outages too short for logErrors, usually over by now. It
// gives a service's latest burst, and leaves out what logErrors reports.
func errorBursts(h *Host, now time.Time) (found []Problem) {
	if h.Logs == nil || h.Logs.Earlier < minLogEarlier {
		return nil
	}
	covered := LogRecent + h.Logs.Earlier
	for _, s := range h.Logs.Services {
		if errorsRising(s, h.Logs.Earlier) {
			continue
		}
		bursts := unusualBursts(s.Times, h.LogsAt.Add(-covered), covered)
		if len(bursts) == 0 {
			continue
		}
		latest := bursts[len(bursts)-1]
		detail := fmt.Sprintf("logged %d errors within %s, the last %s ago",
			latest.errors, span(latest.last.Sub(latest.first)+time.Second), span(now.Sub(latest.last)))
		if len(bursts) > 1 {
			detail += fmt.Sprintf("; %d such bursts in the last %s", len(bursts), span(covered)) + logsAge(h, now)
		}
		p := newProblem(KindErrorBurst, grade.Warn, h.Status.Host.ID, s.Service, s.Service, detail)
		p.Since = latest.first
		found = append(found, p)
	}
	return found
}

// unusualBursts are those with several times the errors that the service logs
// in as long the rest of the time. times are sorted, and cover the period
// that starts at from.
func unusualBursts(times []time.Time, from time.Time, covered time.Duration) []burst {
	var all []burst
	for _, t := range times {
		if n := len(all); n > 0 && t.Sub(all[n-1].last) <= burstGap {
			all[n-1].errors++
			all[n-1].last = t
			continue
		}
		all = append(all, burst{1, t, t})
	}
	return slices.DeleteFunc(all, func(b burst) bool {
		// It may have been going on for long, and be how the service always is.
		alreadyGoing := b.first.Sub(from) <= burstGap
		length := b.last.Sub(b.first) + burstGap
		usual := float64(len(times)-b.errors) * length.Seconds() / covered.Seconds()
		return alreadyGoing || b.errors < minBurstErrors || float64(b.errors) < minLogGrowth*usual
	})
}
