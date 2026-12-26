package view

import (
	"fmt"
	"strings"
	"time"

	"j-mon/internal/query"
)

// gapShownFor is how long a detected gap stays on screen. The history stays
// incomplete, but by then either someone has dealt with it or knows.
const gapShownFor = 24 * time.Hour

// TargetProblems describes each agent the collector is not pulling
// properly, one line per problem.
func TargetProblems(targets []query.TargetStatus, now time.Time) []string {
	var out []string
	for i := range targets {
		t := &targets[i]
		since := "never pulled"
		if t.LastSuccess != nil {
			since = "last pulled " + relAge(now.Sub(*t.LastSuccess)) + " ago"
		}
		switch t.State(now) {
		case query.TargetFailing:
			tries := "1 failed try"
			if t.Failures > 1 {
				tries = fmt.Sprintf("%d failed tries", t.Failures)
			}
			out = append(out, fmt.Sprintf("collector can't pull %s (%s, %s): %s", targetName(t), since, tries, t.LastError))
		case query.TargetStopped:
			out = append(out, fmt.Sprintf("collector is not pulling %s (%s)", targetName(t), since))
		}
		if t.GapFrom != nil && t.GapUntil != nil && now.Sub(*t.GapUntil) < gapShownFor {
			out = append(out, fmt.Sprintf("%s: samples from %s to %s are missing; is another collector pulling it?",
				targetName(t), t.GapFrom.Local().Format(time.DateTime), t.GapUntil.Local().Format(time.DateTime)))
		}
	}
	return out
}

// TargetSummary is one line: the problems, or that there are none. It is
// empty if the collector reports no targets.
func TargetSummary(targets []query.TargetStatus, now time.Time) string {
	if len(targets) == 0 {
		return ""
	}
	if problems := TargetProblems(targets, now); len(problems) > 0 {
		return strings.Join(problems, "  ·  ")
	}
	live := 0
	for i := range targets {
		if targets[i].State(now) == query.TargetLive {
			live++
		}
	}
	return fmt.Sprintf("collector: %d of %d agents live", live, len(targets))
}

func targetName(t *query.TargetStatus) string {
	if t.HostID == "" || t.HostID == t.Target {
		return t.Target
	}
	return fmt.Sprintf("%s (%s)", t.HostID, t.Target)
}
