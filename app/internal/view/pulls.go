package view

import (
	"io"
	"strconv"
	"time"

	"j-mon/internal/query"
)

// Pulls renders the history of pulls, one line each.
func Pulls(w io.Writer, pulls []query.Pull, o Options) error {
	o = o.normalise()
	p := palette{enabled: o.Color}
	if len(pulls) == 0 {
		_, err := io.WriteString(w, "no pulls recorded\n")
		return err
	}
	t := newTable(2, col{"STARTED", alignLeft}, col{"SERVER", alignLeft}, col{"KIND", alignLeft}, col{"RESULT", alignLeft},
		col{"NEW", alignRight}, col{"HELD", alignRight}, col{"REJECTED", alignRight}, col{"RECEIVED", alignRight},
		col{"TOOK", alignRight}, col{"WAITING", alignRight}, col{"SAVING", alignRight},
		col{"AGENT", alignLeft}, col{"ID", alignLeft}, col{"ERROR", alignLeft})
	for i := range pulls {
		r := &pulls[i]
		kind := "on-demand"
		if r.Live {
			kind = "live"
		}
		rejected := strconv.Itoa(r.Rejected)
		if r.Rejected > 0 {
			rejected = p.forLevel(levelWarn, rejected)
		}
		t.add(r.Started.Local().Format(time.DateTime),
			oneLine(targetName(&query.TargetStatus{Target: r.Target, HostID: r.HostID})), kind, pullResult(p, r, o.Now),
			strconv.Itoa(r.Accepted), strconv.Itoa(r.Duplicate), rejected, humanBytes(r.ReceivedBytes),
			humanSeconds(r.Took(o.Now).Seconds()), humanMs(r.WaitMs), humanMs(r.SaveMs),
			textOrDash(p, oneLine(r.AgentVersion)), r.ID, oneLine(r.Error))
	}
	return t.render(w, p)
}

func humanMs(ms int64) string { return humanSeconds(float64(ms) / 1e3) }

func pullResult(p palette, r *query.Pull, now time.Time) string {
	switch {
	case r.Lost(now):
		return p.forLevel(levelWarn, "unfinished")
	case r.Ended == nil && r.CaughtUp == nil:
		return "receiving"
	case r.Ended == nil:
		return "connected"
	case r.Result == query.PullFailed:
		return p.forLevel(levelCrit, "failed")
	case r.Result == query.PullInterrupted:
		return p.forLevel(levelWarn, "interrupted")
	}
	return string(r.Result)
}
