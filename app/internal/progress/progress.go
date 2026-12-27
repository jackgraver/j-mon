// Package progress says how something slow is going. At a terminal that is a
// row for each thing under way, redrawn in place; anywhere else, such as for an
// agent reading the output, it is a plain line now and then.
//
// A nil *Progress, *Row or *Reading says nothing.
package progress

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
)

const (
	terminalDelay = 500 * time.Millisecond
	plainDelay    = time.Second

	redrawEvery = 250 * time.Millisecond

	// Plain lines stay in an agent's context, so they get rarer once it is
	// clear that this will take a while.
	plainEvery     = 5 * time.Second
	plainLongEvery = 30 * time.Second
	longAfter      = time.Minute
)

type Progress struct {
	w    io.Writer
	size func() (width, height int) // nil if w is not a terminal

	stop    chan struct{}
	stopped sync.WaitGroup

	mu    sync.Mutex
	rows  []*Row
	drawn int
}

// Row is one thing under way.
type Row struct {
	p       *Progress
	text    func() string
	started time.Time
	due     time.Time // of the next plain line
}

// Start shows progress on w until End.
func Start(w io.Writer) *Progress {
	var size func() (int, int)
	if f, ok := w.(*os.File); ok && term.IsTerminal(f.Fd()) && os.Getenv("TERM") != "dumb" {
		size = func() (int, int) {
			width, height, err := term.GetSize(f.Fd())
			if err != nil || width <= 0 || height <= 0 {
				return 80, 24
			}
			return width, height
		}
	}
	return start(w, size)
}

func start(w io.Writer, size func() (int, int)) *Progress {
	p := &Progress{w: w, size: size, stop: make(chan struct{})}
	p.stopped.Add(1)
	go p.run()
	return p
}

func (p *Progress) run() {
	defer p.stopped.Done()
	ticker := time.NewTicker(redrawEvery)
	defer ticker.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-ticker.C:
			p.show(time.Now())
		}
	}
}

// End stops, and clears the rows.
func (p *Progress) End() {
	if p == nil {
		return
	}
	close(p.stop)
	p.stopped.Wait()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rows = nil
	p.clear()
}

// Row adds a row. text is called whenever it is shown, and must not call
// anything of p's.
func (p *Progress) Row(text func() string) *Row {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	r := &Row{p: p, text: text, started: now, due: now.Add(plainDelay)}
	p.rows = append(p.rows, r)
	return r
}

// Say shows how the row is going right away, for when it has reached something
// worth knowing.
func (r *Row) Say() {
	if r == nil || r.p.size != nil {
		return
	}
	r.p.mu.Lock()
	defer r.p.mu.Unlock()
	r.print(time.Now())
}

func (r *Row) print(now time.Time) {
	fmt.Fprintln(r.p.w, r.text())
	every := plainEvery
	if now.Sub(r.started) >= longAfter {
		every = plainLongEvery
	}
	r.due = now.Add(every)
}

func (r *Row) End() {
	if r == nil {
		return
	}
	r.p.mu.Lock()
	defer r.p.mu.Unlock()
	r.p.rows = slices.DeleteFunc(r.p.rows, func(other *Row) bool { return other == r })
}

// Write writes to what Start was given, clear of the rows.
func (p *Progress) Write(b []byte) (int, error) { return p.Around(p.w).Write(b) }

// Around returns w for writing while there may be rows on the same terminal.
func (p *Progress) Around(w io.Writer) io.Writer {
	if p == nil {
		return w
	}
	return around{p, w}
}

type around struct {
	p *Progress
	w io.Writer
}

func (a around) Write(b []byte) (int, error) {
	a.p.mu.Lock()
	defer a.p.mu.Unlock()
	a.p.clear()
	return a.w.Write(b)
}

func (p *Progress) show(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.size != nil {
		p.draw(now)
		return
	}
	for _, r := range p.rows {
		if !now.Before(r.due) {
			r.print(now)
		}
	}
}

func (p *Progress) draw(now time.Time) {
	width, height := p.size()
	var lines []string
	for _, r := range p.rows {
		if now.Sub(r.started) >= terminalDelay {
			lines = append(lines, r.text())
		}
	}
	// Rows that have scrolled off the top can't be cleared again.
	if room := max(1, height-2); len(lines) > room {
		lines = append(lines[:room-1], fmt.Sprintf("and %d more", len(lines)-room+1))
	}
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, max(1, width-1), "…")
	}
	erase := p.erase()
	p.drawn = len(lines)
	if text := erase + strings.Join(lines, "\n"); text != "" {
		fmt.Fprint(p.w, text)
	}
}

func (p *Progress) clear() {
	if p.drawn > 0 {
		fmt.Fprint(p.w, p.erase())
		p.drawn = 0
	}
}

func (p *Progress) erase() string {
	if p.drawn == 0 {
		return ""
	}
	return "\r\x1b[K" + strings.Repeat("\x1b[A\x1b[K", p.drawn-1)
}
