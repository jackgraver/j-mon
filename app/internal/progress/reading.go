package progress

import (
	"fmt"
	"sync"
	"time"
)

// Reading is a row for reading logs.
type Reading struct {
	row *Row

	mu      sync.Mutex
	what    string
	began   time.Time
	lines   int
	matches int // -1 if they are not counted
	at      time.Time
}

func (p *Progress) Reading(what string) *Reading {
	if p == nil {
		return nil
	}
	r := &Reading{what: what, began: time.Now(), matches: -1}
	r.row = p.Row(r.text)
	return r
}

func (r *Reading) text() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	text := "reading " + r.what
	if r.lines == 0 {
		return text + ", " + Elapsed(r.began)
	}
	text += fmt.Sprintf(": %d lines", r.lines)
	if r.matches >= 0 {
		text += fmt.Sprintf(", %d matching", r.matches)
	}
	if !r.at.IsZero() {
		text += ", up to " + Moment(r.at)
	}
	return text
}

// Begin names what is being read from now on.
func (r *Reading) Begin(what string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.what, r.began, r.lines, r.at = what, time.Now(), 0, time.Time{}
}

// Line counts a line, logged at a time that is zero if unknown.
func (r *Reading) Line(at time.Time) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines++
	if !at.IsZero() {
		r.at = at
	}
}

// Matched counts n more lines that match what is searched for.
func (r *Reading) Matched(n int) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.matches = max(0, r.matches) + n
}

func (r *Reading) End() {
	if r != nil {
		r.row.End()
	}
}

// Elapsed is the time since t in whole seconds.
func Elapsed(t time.Time) string { return time.Since(t).Truncate(time.Second).String() }

// Moment is when a log line or sample is from.
func Moment(t time.Time) string { return t.Local().Format("Jan 2 15:04") }
