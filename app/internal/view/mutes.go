package view

import (
	"io"
	"time"

	"j-mon/internal/mute"
)

// Mutes lists muted problems, with what each looked like when it was muted.
func Mutes(w io.Writer, mutes []mute.Mute, o Options) error {
	o = o.normalise()
	p := palette{enabled: o.Color}
	t := newTable(2, col{"ID", alignLeft}, col{"SERVER", alignLeft}, col{"WHAT", alignLeft},
		col{"WHEN MUTED", alignLeft}, col{"MUTED UNTIL", alignLeft})
	for i := range mutes {
		m := &mutes[i]
		t.add(m.Handle(), oneLine(m.Host), truncate(oneLine(m.Subject), 48), oneLine(m.Detail), MutedUntil(m.Until, o.Now))
	}
	return t.render(w, p)
}

// MutedUntil says when a mute ends, given the zero time if it never does.
func MutedUntil(until, now time.Time) string {
	if until.IsZero() {
		return "forever"
	}
	return until.Local().Format("Mon 2 Jan 2006 15:04") + " (" + relAge(until.Sub(now).Round(time.Minute)) + " left)"
}
