package problems

import (
	"fmt"
	"time"

	"j-mon/internal/grade"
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

// logErrors finds services logging errors faster than they were.
func logErrors(h *Host) (found []Problem, unchecked []Unchecked) {
	id := h.Status.Host.ID
	if h.Logs == nil {
		if h.LogsUnread != "" {
			unchecked = append(unchecked, Unchecked{id, "logs", h.LogsUnread})
		}
		return nil, unchecked
	}
	if h.Logs.Earlier < minLogEarlier {
		return nil, []Unchecked{{id, "logs",
			fmt.Sprintf("only %s of lines before the last %s, too few to compare with", span(h.Logs.Earlier), span(LogRecent))}}
	}
	scale := LogRecent.Seconds() / h.Logs.Earlier.Seconds()
	for _, s := range h.Logs.Services {
		usual := float64(s.Earlier) * scale
		if s.Recent < minLogErrors || float64(s.Recent) < minLogGrowth*usual {
			continue
		}
		found = append(found, newProblem(KindLogErrors, grade.Warn, id, s.Service, s.Service,
			fmt.Sprintf("logged %d errors in the last %s, against %.0f in the same time before", s.Recent, span(LogRecent), usual)))
	}
	return found, unchecked
}
