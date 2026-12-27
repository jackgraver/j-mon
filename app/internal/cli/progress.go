package cli

import (
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

// progress says on stderr how a long read is going: on one line that is
// redrawn at a terminal, and as a line now and then elsewhere.
type progress struct {
	w        io.Writer
	terminal bool
	stop     chan struct{}
	stopped  sync.WaitGroup

	mu    sync.Mutex
	what  string
	lines int
	at    time.Time
}

const (
	progressDelay    = time.Second
	progressRedraw   = 250 * time.Millisecond
	progressInterval = 10 * time.Second
)

func startProgress(w io.Writer) *progress {
	p := &progress{w: w, stop: make(chan struct{})}
	if f, ok := w.(*os.File); ok {
		p.terminal = IsTerminal(f)
	}
	p.stopped.Add(1)
	go p.run()
	return p
}

func (p *progress) run() {
	defer p.stopped.Done()
	wait, every := progressInterval, progressInterval
	if p.terminal {
		wait, every = progressDelay, progressRedraw
	}
	shown := false
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case <-p.stop:
			if shown && p.terminal {
				fmt.Fprint(p.w, "\r\x1b[K")
			}
			return
		case <-timer.C:
			timer.Reset(every)
		}
		text := p.text()
		if p.terminal {
			fmt.Fprint(p.w, "\r\x1b[K"+text)
		} else {
			fmt.Fprintln(p.w, text)
		}
		shown = true
	}
}

func (p *progress) text() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	text := "reading " + p.what
	if p.lines > 0 {
		text += fmt.Sprintf(": %d lines", p.lines)
	}
	if !p.at.IsZero() {
		text += ", up to " + p.at.Local().Format("Jan 2 15:04")
	}
	return text
}

// begin names what is being read from now on.
func (p *progress) begin(what string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.what, p.lines, p.at = what, 0, time.Time{}
}

// line counts a line, logged at a time that is zero if unknown.
func (p *progress) line(at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lines++
	if !at.IsZero() {
		p.at = at
	}
}

// end stops, and clears the line. It must be called before anything else is
// written to the terminal.
func (p *progress) end() {
	close(p.stop)
	p.stopped.Wait()
}
