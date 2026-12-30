package problems

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"j-mon/internal/grade"
	"j-mon/internal/query"
)

const (
	// pullsRecent is how old the newest pull may be for the pulls to say
	// anything about now.
	pullsRecent = 24 * time.Hour

	// One failed pull is a computer that was offline, and a few in a row are a
	// server that was restarting.
	minFailedPulls  = 3
	failedPullsSpan = 30 * time.Minute

	// A pull is judged against earlier ones that brought from half to twice as
	// many samples, and only if there are enough of those. One slow pull is a
	// slow network, so several in a row have to be.
	unusualPulls   = 3
	minUsualPulls  = 8
	slowPullFactor = 4
	minSlowPull    = 30 * time.Second
	largeFactor    = 3
	minLargePull   = 5 << 20

	// A connection that dropped can leave the next one with repeats.
	duplicatePulls   = 2
	minDuplicates    = 50
	minRejectedCount = 10
)

// ownNetwork is what ssh says when it is this computer that is offline.
var ownNetwork = []string{"Could not resolve hostname", "Network is unreachable", "Temporary failure in name resolution"}

// emptied returns when a pull last got the whole backlog of each host.
func emptied(pulls []query.Pull) map[string]time.Time {
	at := map[string]time.Time{}
	for i := range pulls {
		if p := &pulls[i]; p.CaughtUp != nil && p.CaughtUp.After(at[p.HostID]) {
			at[p.HostID] = *p.CaughtUp
		}
	}
	return at
}

// checkPulls judges how pulling each target has gone. Those with a problem that
// says it can't be reached already are not reported as failing again.
func (r *Report) checkPulls(f Facts, emptied map[string]time.Time) {
	if f.PullsUnread != "" {
		r.Unchecked = append(r.Unchecked, Unchecked{Host: "every server", What: "pull history", Why: f.PullsUnread})
	}
	unreachable := map[string]bool{}
	for _, p := range r.Problems {
		if p.Kind == KindUnreachable {
			unreachable[p.Host] = true
		}
	}

	var targets []string
	byTarget := map[string][]*query.Pull{}
	for i := range f.Pulls {
		p := &f.Pulls[i]
		if byTarget[p.Target] == nil {
			targets = append(targets, p.Target)
		}
		byTarget[p.Target] = append(byTarget[p.Target], p)
	}
	for _, target := range targets {
		pulls := byTarget[target] // newest first
		if f.Now.Sub(pulls[0].Updated) > pullsRecent {
			continue
		}
		host := target
		if i := slices.IndexFunc(pulls, func(p *query.Pull) bool { return p.HostID != "" }); i >= 0 {
			host = pulls[i].HostID
		}
		add := func(key string, severity grade.Level, since time.Time, detail string) {
			p := newProblem(KindPulls, severity, host, key+" "+target, "pulls", detail)
			p.Since = since
			r.Problems = append(r.Problems, p)
		}

		if failed := failing(pulls); len(failed) > 0 && !unreachable[host] && !unreachable[target] && emptied[host].Before(failed[len(failed)-1].Started) {
			add("failing", grade.Crit, failed[len(failed)-1].Started,
				fmt.Sprintf("the last %d failed: %s", len(failed), failed[0].Error))
		}

		var received []*query.Pull
		for _, p := range pulls {
			if p.Ended != nil && samplesIn(p) > 0 {
				received = append(received, p)
			}
		}
		if again, all, since := repeated(received); again > 0 {
			add("duplicates", grade.Warn, since,
				fmt.Sprintf("%d of the last %d samples had been sent before: confirmations may not be reaching the offsite agent", again, all))
		}
		if len(received) > 0 && received[0].Rejected >= minRejectedCount {
			p := received[0]
			add("rejected", grade.Warn, p.Started,
				fmt.Sprintf("%s in the last one could not be used, so j-mon and j-mon-agent may be of versions that don't match: %s", counted(p.Rejected, "sample"), p.Error))
		}

		var whole []*query.Pull
		for _, p := range received {
			if !p.Live && p.Result == query.PullOK {
				whole = append(whole, p)
			}
		}
		took := func(p *query.Pull) float64 { return p.Took(f.Now).Seconds() }
		if usual, ok := unusual(whole, took, slowPullFactor, minSlowPull.Seconds()); ok {
			add("slow", grade.Warn, whole[unusualPulls-1].Started,
				fmt.Sprintf("take much longer than usual: %s, where one of that size took %s", span(whole[0].Took(f.Now)), span(time.Duration(usual*float64(time.Second)))))
		}
		size := func(p *query.Pull) float64 { return float64(p.ReceivedBytes) }
		if usual, ok := unusual(whole, size, largeFactor, minLargePull); ok {
			add("large", grade.Warn, whole[unusualPulls-1].Started,
				fmt.Sprintf("are much larger than usual: %.1f MB, where as many samples took %.1f MB", size(whole[0])/(1<<20), usual/(1<<20)))
		}
	}
}

func samplesIn(p *query.Pull) int { return p.Accepted + p.Duplicate + p.Rejected }

// failing returns the failures since anything last worked, if there have been
// enough of them for long enough.
func failing(pulls []*query.Pull) []*query.Pull {
	var failed []*query.Pull
	for _, p := range pulls {
		if p.CaughtUp != nil || p.Result == query.PullOK {
			break
		}
		offline := slices.ContainsFunc(ownNetwork, func(s string) bool { return strings.Contains(p.Error, s) })
		if p.Result == query.PullFailed && !offline {
			failed = append(failed, p)
		}
	}
	if len(failed) < minFailedPulls || failed[0].Started.Sub(failed[len(failed)-1].Started) < failedPullsSpan {
		return nil
	}
	return failed
}

// repeated counts the samples of the last few pulls, if at least duplicatePulls
// of them brought mostly what was already held.
func repeated(pulls []*query.Pull) (again, all int, since time.Time) {
	mostly := 0
	for _, p := range pulls[:min(len(pulls), unusualPulls)] {
		again += p.Duplicate
		all += samplesIn(p)
		if p.Duplicate >= minDuplicates && p.Duplicate >= p.Accepted {
			mostly++
			since = p.Started
		}
	}
	if mostly < duplicatePulls {
		return 0, 0, time.Time{}
	}
	return again, all, since
}

// unusual reports whether each of the newest pulls had a figure of at least
// least, and of factor times the median of comparable earlier ones, which it
// returns for the newest.
func unusual(pulls []*query.Pull, figure func(*query.Pull) float64, factor, least float64) (usual float64, ok bool) {
	if len(pulls) < unusualPulls+minUsualPulls {
		return 0, false
	}
	for i := unusualPulls - 1; i >= 0; i-- {
		n := samplesIn(pulls[i])
		var figures []float64
		for _, p := range pulls[unusualPulls:] {
			if m := samplesIn(p); m >= n/2 && m <= n*2 {
				figures = append(figures, figure(p))
			}
		}
		if len(figures) < minUsualPulls {
			return 0, false
		}
		slices.Sort(figures)
		usual = figures[len(figures)/2]
		if v := figure(pulls[i]); v < least || v < factor*usual {
			return 0, false
		}
	}
	return usual, true
}
