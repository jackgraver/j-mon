package view

import (
	"io"
	"time"

	"j-mon/internal/mute"
	"j-mon/internal/problems"
)

// Mutes lists muted problems, with what each looked like when it was muted.
func Mutes(w io.Writer, mutes mute.Mutes, o Options) error {
	o = o.normalise()
	p := palette{enabled: o.Color}
	t := newTable(2, col{"ID", alignLeft}, col{"SERVER", alignLeft}, col{"WHAT", alignLeft},
		col{"WHEN MUTED", alignLeft}, col{"MUTED UNTIL", alignLeft})
	for _, m := range mutes.SoonestToEnd() {
		t.add(problems.ShortID(m.ID), oneLine(m.Host), truncate(oneLine(m.Subject), 48), oneLine(m.Detail), mutedUntil(m.Until, o.Now))
	}
	return t.render(w, p)
}

func mutedUntil(until, now time.Time) string {
	if until.IsZero() {
		return "forever"
	}
	return until.Local().Format("Mon 2 Jan 2006 15:04") + " (" + relAge(until.Sub(now).Round(time.Minute)) + " left)"
}
