package problems

import (
	"fmt"
	"time"

	"j-mon/internal/grade"
	"j-mon/internal/logs/errcount"
)

const (
	// LogRecent is compared with the LogEarlier before it.
	LogRecent  = 15 * time.Minute
	LogEarlier = time.Hour

	// Errors are rising when there are enough to be more than bad luck, at
	// several times the rate before. A service that always logs errors at the
	// same rate is not news.
	minLogErrors = 10
	minLogGrowth = 3
	// Less of LogEarlier than this is not a rate to compare with.
	minLogEarlier = LogEarlier / 2
)

func logErrors(h *Host) (found []Problem, unchecked []Unchecked) {
	id := h.Status.Host.ID
	if h.Logs == nil {
		if h.LogsUnread != "" {
			unchecked = append(unchecked, Unchecked{Host: id, What: "logs", Why: h.LogsUnread})
		}
		return nil, unchecked
	}
	if h.Logs.Earlier < minLogEarlier {
		return nil, []Unchecked{{Host: id, What: "logs",
			Why: fmt.Sprintf("only %s of lines before the last %s, too few to compare with", span(h.Logs.Earlier), span(LogRecent))}}
	}
	for _, s := range h.Logs.Services {
		if !errorsRising(s, h.Logs.Earlier) {
			continue
		}
		found = append(found, newProblem(KindLogErrors, grade.Warn, id, s.Service, s.Service,
			fmt.Sprintf("logged %d errors in the last %s, against %.0f in the same time before", s.Recent, span(LogRecent), usualErrors(s, h.Logs.Earlier))))
	}
	return found, unchecked
}

// logsAge qualifies what is said of logs that were read a while ago.
func logsAge(h *Host, now time.Time) string {
	if age := now.Sub(h.LogsAt); h.Logs != nil && age > grade.StaleAfter {
		return ", as of " + span(age) + " ago"
	}
	return ""
}

// errorsRising is whether a service logs far more errors than it did in the
// earlier period, of which this much is covered.
func errorsRising(s errcount.Service, earlier time.Duration) bool {
	return s.Recent >= minLogErrors && float64(s.Recent) >= minLogGrowth*usualErrors(s, earlier)
}

// usualErrors is how many errors the earlier period had per LogRecent.
func usualErrors(s errcount.Service, earlier time.Duration) float64 {
	return float64(s.Earlier) * LogRecent.Seconds() / earlier.Seconds()
}
