package problems

import (
	"fmt"
	"time"

	"j-mon/internal/grade"
	"j-mon/internal/query"
)

const hostSubject = "server"

// checkReporting finds the hosts and pull targets nothing is heard from, and
// returns the hosts to judge. Those last pulled a while ago are among them if
// nothing suggests that they have gone quiet since: r.Old counts them.
func (r *Report) checkReporting(f Facts) (judged []*Host) {
	targets := map[string]*query.TargetStatus{}
	for i := range f.Targets {
		t := &f.Targets[i]
		if t.HostID == "" {
			continue
		}
		// One host can be pulled by two names; the one that works counts.
		if known := targets[t.HostID]; known == nil || t.State(f.Now) == query.TargetLive {
			targets[t.HostID] = t
		}
	}

	hosts := map[string]bool{}
	for i := range f.Hosts {
		h := &f.Hosts[i]
		id := h.Status.Host.ID
		hosts[id] = true
		if h.Status.Latest() != nil && f.Now.Sub(h.Status.LastSeen) <= grade.StaleAfter {
			judged = append(judged, h)
			continue
		}
		r.Unseen++
		if t := targets[id]; t != nil {
			r.explainSilence(f.Now, t, id, h.Status.LastSeen)
			continue
		}
		if h.Status.Latest() == nil {
			r.Unchecked = append(r.Unchecked, Unchecked{Host: id, Why: "no samples are held for it"})
			continue
		}
		r.Old++
		judged = append(judged, h)
		r.Unchecked = append(r.Unchecked, Unchecked{Host: id, What: "since then",
			Why: fmt.Sprintf("nothing has been pulled in the last %s", span(f.Now.Sub(h.Status.LastSeen)))})
	}

	for i := range f.Targets {
		t := &f.Targets[i]
		if t.HostID == "" || !hosts[t.HostID] {
			r.Unseen++
			r.explainSilence(f.Now, t, nameOf(t), time.Time{})
		}
		if t.RecentGap(f.Now) {
			p := newProblem(KindGap, grade.Warn, nameOf(t), t.Target, "history",
				fmt.Sprintf("%s of samples are missing: is another collector pulling this server?", span(t.GapUntil.Sub(*t.GapFrom))))
			p.Since = *t.GapFrom
			r.Problems = append(r.Problems, p)
		}
	}
	return judged
}

// explainSilence says why nothing recent is held for host, given how pulling
// it is going. lastSeen is zero if nothing ever arrived.
func (r *Report) explainSilence(now time.Time, t *query.TargetStatus, host string, lastSeen time.Time) {
	add := func(kind Kind, severity grade.Level, detail string, since time.Time) {
		p := newProblem(kind, severity, host, "", hostSubject, detail)
		p.Since = since
		r.Problems = append(r.Problems, p)
	}
	lastSuccess := lastSeen
	if t.LastSuccess != nil {
		lastSuccess = *t.LastSuccess
	}
	switch t.State(now) {
	case query.TargetLive:
		add(KindSilent, grade.Crit, "answers, but has sent no new samples: is the j-mon-agent service running there, and can it write to its disk?", lastSeen)
	case query.TargetFailing:
		tries := "1 failed try"
		if t.Failures > 1 {
			tries = fmt.Sprintf("%d failed tries", t.Failures)
		}
		add(KindUnreachable, grade.Crit, fmt.Sprintf("can't be pulled (%s): %s", tries, t.LastError), lastSuccess)
	case query.TargetStopped:
		add(KindNotPulled, grade.Warn, "the collector has stopped pulling it, or is still working through a long backlog", lastSuccess)
	default:
		r.Unchecked = append(r.Unchecked, Unchecked{Host: host, Why: "the collector is still connecting or catching up"})
	}
}

func nameOf(t *query.TargetStatus) string {
	if t.HostID == "" {
		return t.Target
	}
	return t.HostID
}

// span is a duration in words, to one unit.
func span(d time.Duration) string {
	n, unit := int(d.Seconds()), "second"
	switch {
	case d >= 48*time.Hour:
		n, unit = int(d.Hours()/24), "day"
	case d >= 2*time.Hour:
		n, unit = int(d.Hours()), "hour"
	case d >= time.Minute:
		n, unit = int(d.Minutes()), "minute"
	}
	if n != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%d %s", n, unit)
}
