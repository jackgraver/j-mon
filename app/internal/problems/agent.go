package problems

import (
	"fmt"
	"time"

	"j-mon/internal/grade"
	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

const (
	// AgentWindow is how far back to look for what an agent lost, going by when
	// its samples arrived: after a week away, that is the whole week.
	AgentWindow = 24 * time.Hour

	// backlogNearlyFull is well past where the agent starts thinning, at half,
	// and short of where it starts dropping.
	backlogNearlyFull = 0.8

	// backlogSettled is how long after a pull has emptied a backlog to judge
	// what is in it. It covers clocks that differ.
	backlogSettled = 10 * time.Minute
)

// agent finds what a host's own agent says is wrong with it. emptied is when a
// pull last got its whole backlog, or zero.
func agent(h *Host, emptied time.Time) (found []Problem, unchecked []Unchecked) {
	id, latest := h.Status.Host.ID, h.Status.Latest()
	if latest.Agent == nil {
		if h.Status.Host.AgentVersion == "" {
			return nil, nil // Sent by something other than j-mon-agent.
		}
		return nil, []Unchecked{{Host: id, What: "offsite agent", Why: "it doesn't report on itself: j-mon-agent there, or the remote collector, is older than this j-mon"}}
	}
	if h.AgentUnread != "" {
		unchecked = append(unchecked, Unchecked{Host: id, What: "lost samples", Why: h.AgentUnread})
	}

	for _, count := range []struct {
		key, detail string
		of          func(*protocol.AgentCounts) uint64
	}{
		{"lost", "%s could not be saved on the server: was its disk full or read-only?", func(c *protocol.AgentCounts) uint64 { return c.SamplesLost }},
		{"dropped", "the backlog was full, so %s of samples nobody had collected were deleted", func(c *protocol.AgentCounts) uint64 { return c.FilesDropped }},
		{"damaged", "%s of samples could not be read back on the server: is its disk failing?", func(c *protocol.AgentCounts) uint64 { return c.FilesDamaged }},
		{"thinned", "the backlog was over half full, so %s of samples lost some detail", func(c *protocol.AgentCounts) uint64 { return c.FilesThinned }},
	} {
		n, since := increase(h.AgentChanges, count.of)
		if n == 0 {
			continue
		}
		what := counted(n, "file")
		if count.key == "lost" {
			what = counted(n, "sample")
		}
		p := newProblem(KindLostSamples, grade.Warn, id, count.key, "offsite agent", fmt.Sprintf(count.detail, what))
		p.Since = since
		found = append(found, p)
	}
	return append(found, backlog(id, latest, emptied)...), unchecked
}

func backlog(id string, latest *query.Snapshot, emptied time.Time) []Problem {
	a := latest.Agent
	if !emptied.IsZero() && latest.At.Sub(emptied) < backlogSettled {
		return nil
	}
	if !emptied.IsZero() && a.OldestAt != nil && emptied.Sub(*a.OldestAt) > backlogSettled {
		p := newProblem(KindBacklog, grade.Warn, id, "kept", "offsite agent",
			"still holds samples that were collected long ago: confirmations aren't reaching it, or it can't delete files")
		p.Since = emptied
		return []Problem{p}
	}
	if full := float64(a.BacklogBytes) / float64(max(a.BacklogLimitBytes, 1)); a.BacklogLimitBytes > 0 && full >= backlogNearlyFull {
		p := newProblem(KindBacklog, grade.Warn, id, "full", "offsite agent",
			fmt.Sprintf("its backlog is %.0f%% full; past that, samples nobody has collected are deleted", full*100))
		return []Problem{p}
	}
	return nil
}

// increase is how much a count rose over readings, oldest first, and when it
// first did. A count that fell started again from zero.
func increase(readings []query.AgentReading, of func(*protocol.AgentCounts) uint64) (n uint64, since time.Time) {
	for i := 1; i < len(readings); i++ {
		before, now := of(&readings[i-1].AgentCounts), of(&readings[i].AgentCounts)
		more := now
		if now >= before {
			more = now - before
		}
		if more > 0 && n == 0 {
			since = readings[i].At
		}
		n += more
	}
	return n, since
}

func counted[N int | uint64](n N, unit string) string {
	if n != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%d %s", n, unit)
}
