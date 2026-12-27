package progress

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestPlainLinesGetRarer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		p := start(&out, nil)
		began := time.Now()
		p.Row(func() string { return "at " + Elapsed(began) }).Say()
		time.Sleep(2*time.Minute + redrawEvery)
		p.End()
		if got := strings.Count(out.String(), "\n"); got != 15 {
			t.Errorf("%d lines, want one at once, one every 5s for a minute, then one every 30s:\n%s", got, &out)
		}
		if strings.ContainsAny(out.String(), "\r\x1b") {
			t.Errorf("control characters in %q", &out)
		}
	})
}

func TestSomethingQuickSaysNothing(t *testing.T) {
	for name, size := range map[string]func() (int, int){"plain": nil, "terminal": func() (int, int) { return 80, 24 }} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var out bytes.Buffer
				p := start(&out, size)
				p.Reading("app.log")
				time.Sleep(terminalDelay - time.Millisecond)
				p.End()
				if out.Len() > 0 {
					t.Errorf("got %q", &out)
				}
			})
		})
	}
}

func TestTerminalRowsAreClearedForOtherOutput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		p := start(&out, func() (int, int) { return 12, 4 })
		for i := range 3 {
			p.Row(func() string { return fmt.Sprintf("row %d is long", i) })
		}
		time.Sleep(terminalDelay + time.Millisecond)
		synctest.Wait()
		if got, want := out.String(), "row 0 is l…\nand 2 more"; got != want {
			t.Errorf("drew %q, want %q", got, want)
		}
		out.Reset()
		fmt.Fprintln(p.Around(&out), "result")
		if got, want := out.String(), "\r\x1b[K\x1b[A\x1b[Kresult\n"; got != want {
			t.Errorf("wrote %q, want %q", got, want)
		}
		out.Reset()
		p.End()
		if out.Len() > 0 {
			t.Errorf("cleared again: %q", &out)
		}
	})
}

func TestReading(t *testing.T) {
	r := start(&bytes.Buffer{}, nil).Reading("logs on web")
	if got := r.text(); got != "reading logs on web, 0s" {
		t.Errorf("text = %q", got)
	}
	at := time.Date(2026, 12, 27, 11, 32, 0, 0, time.Local)
	r.Line(at)
	r.Line(time.Time{})
	r.Matched(0)
	if got := r.text(); got != "reading logs on web: 2 lines, 0 matching, up to Dec 27 11:32" {
		t.Errorf("text = %q", got)
	}
}

func TestNilSaysNothing(t *testing.T) {
	var p *Progress
	p.Row(nil).Say()
	r := p.Reading("x")
	r.Begin("y")
	r.Line(time.Now())
	r.Matched(1)
	r.End()
	var out bytes.Buffer
	fmt.Fprint(p.Around(&out), "result")
	p.End()
	if out.String() != "result" {
		t.Errorf("wrote %q", &out)
	}
}
