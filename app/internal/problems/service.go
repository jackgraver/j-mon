package problems

import (
	"fmt"
	"time"

	"j-mon/internal/grade"
	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

const (
	// ServiceWindow is how far back restarts and out-of-memory kills count as
	// current. Docker waits at most a minute between tries, so a crash loop
	// shows many within it.
	ServiceWindow = time.Hour

	// Docker counts only the restarts it made itself, so one is already a
	// crash. A start for any other reason may be a deploy, until there are
	// several.
	warnAutoRestarts = 1
	critAutoRestarts = 3
	warnStarts       = 3

	// exitKilled is 128+SIGKILL: what the kernel's out-of-memory killer
	// leaves, as does `docker kill`.
	exitKilled = 137
)

// services finds containers and systemd services that are down, keep
// restarting, or are running out of memory.
func services(h *Host) (found []Problem, unchecked []Unchecked) {
	id := h.Status.Host.ID
	list := h.Status.CurrentServices()
	if list == nil {
		why := "its agent has never reported any"
		if h.Status.Services != nil {
			why = fmt.Sprintf("its agent last read them %s before its newest sample", span(h.Status.Latest().At.Sub(h.Status.Services.At)))
		}
		return nil, []Unchecked{{id, "services", why}}
	}
	if h.ServicesUnread != "" {
		unchecked = append(unchecked, Unchecked{id, "service restarts and memory", h.ServicesUnread})
	}

	history := map[string][]query.ServiceReading{}
	for _, series := range h.Services {
		history[series.Key] = series.Readings
	}
	label := list.Labels()

	for i := range list.Gone {
		s := &list.Gone[i]
		p := newProblem(KindServiceDown, grade.Crit, id, s.Key, label(s), "no longer running")
		p.Since = s.At
		found = append(found, p)
	}

	windowStart := h.Status.Latest().At.Add(-ServiceWindow)
	unknown := 0
	for i := range list.Services {
		s := &list.Services[i]
		if s.State == protocol.StateUnknown {
			unknown++
		}
		add := func(kind Kind, severity grade.Level, detail string) *Problem {
			p := newProblem(kind, severity, id, s.Key, label(s), detail)
			found = append(found, p)
			return &found[len(found)-1]
		}
		past := within(history[s.Key], windowStart)
		restarts := countRestarts(past)

		switch s.Problem() {
		case query.ServiceDown:
			p := add(KindServiceDown, grade.Crit, "down"+exitNote(s))
			if s.FinishedAt != nil {
				p.Since = *s.FinishedAt
			}
			continue
		case query.ServiceRestarting:
			p := add(KindRestarts, grade.Crit, "restarting"+exitNote(s))
			if restarts.starts > 0 {
				p.Detail += fmt.Sprintf(", %s in the last hour", times(restarts.starts))
				p.firstSeen(restarts.first, windowStart, ServiceWindow)
			}
			continue
		}

		switch {
		case restarts.auto >= warnAutoRestarts:
			severity := grade.Warn
			if restarts.auto >= critAutoRestarts {
				severity = grade.Crit
			}
			add(KindRestarts, severity, fmt.Sprintf("stopped and was restarted %s in the last hour", times(restarts.auto))).
				firstSeen(restarts.first, windowStart, ServiceWindow)
		case restarts.starts >= warnStarts:
			add(KindRestarts, grade.Warn, fmt.Sprintf("started again %s in the last hour", times(restarts.starts))).
				firstSeen(restarts.first, windowStart, ServiceWindow)
		}

		if kills, first := countOOMKills(past); kills > 0 {
			add(KindOOM, grade.Warn, fmt.Sprintf("ran out of memory: processes killed %s in the last hour", times(kills))).
				firstSeen(first, windowStart, ServiceWindow)
		}

		if level, figure, since, orEarlier := sustained(shareOfLimit(past), grade.Utilisation); level != grade.OK {
			p := add(KindServiceMem, level, fmt.Sprintf("using %.0f%% of its memory limit", figure))
			p.Since, p.OrEarlier = since, orEarlier
		}
	}
	if unknown > 0 {
		unchecked = append(unchecked, Unchecked{id, "service state",
			fmt.Sprintf("its agent can't read the state of %d of %d", unknown, len(list.Services))})
	}
	return found, unchecked
}

func exitNote(s *query.Service) string {
	switch {
	case s.ExitCode == nil:
		return ""
	case *s.ExitCode == exitKilled:
		return " (exit 137: killed, probably for running out of memory)"
	}
	return fmt.Sprintf(" (exit %d)", *s.ExitCode)
}

// within returns the readings, newest first, taken after from.
func within(readings []query.ServiceReading, from time.Time) []query.ServiceReading {
	n := 0
	for n < len(readings) && readings[n].At.After(from) {
		n++
	}
	return readings[:n]
}

type restartCount struct {
	auto, starts uint64
	first        time.Time
}

// countRestarts counts new runs of the same container or unit. A recreated
// container is a deploy, not a restart.
func countRestarts(readings []query.ServiceReading) (c restartCount) {
	for i := range readings {
		r := &readings[i]
		var auto, starts uint64
		if r.RestartsDelta != nil {
			auto, starts = *r.RestartsDelta, *r.RestartsDelta
		}
		if r.Restarted {
			starts = max(starts, 1)
		}
		if starts > 0 {
			c.first = r.At
		}
		c.auto += auto
		c.starts += starts
	}
	return c
}

func countOOMKills(readings []query.ServiceReading) (kills uint64, first time.Time) {
	for i := range readings {
		if d := readings[i].OOMKillsDelta; d != nil && *d > 0 {
			kills += *d
			first = readings[i].At
		}
	}
	return kills, first
}

func shareOfLimit(readings []query.ServiceReading) []reading {
	var out []reading
	for i := range readings {
		r := &readings[i]
		if r.MemBytes != nil && r.MemLimitBytes != nil && *r.MemLimitBytes > 0 {
			out = append(out, reading{r.At, float64(*r.MemBytes) / float64(*r.MemLimitBytes) * 100})
		}
	}
	return out
}

func times(n uint64) string {
	switch n {
	case 1:
		return "once"
	case 2:
		return "twice"
	}
	return fmt.Sprintf("%d times", n)
}
