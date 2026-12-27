package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

var moment = time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)

type fakeFeed struct {
	lines  chan string
	err    error
	closed bool
}

func (f *fakeFeed) Lines() <-chan string { return f.lines }
func (f *fakeFeed) Close() error         { f.closed = true; return f.err }

func journal(at time.Time, msg string) string {
	return fmt.Sprintf(`{"cursor":"x","t":%d,"src":"backend","msg":%q}`, at.UnixMicro(), msg)
}

// viewerAround has a line a minute for two hours, their minute as text.
func viewerAround(t *testing.T, feedErr error) (*Viewer, *[]*fakeFeed) {
	t.Helper()
	feeds := &[]*fakeFeed{}
	v := NewViewer(Moment{Title: "web-01 › backend", From: moment, To: moment.Add(10 * time.Second), Open: func(from, to time.Time) (Feed, error) {
		f := &fakeFeed{lines: make(chan string, 200), err: feedErr}
		for at := moment.Add(-2 * time.Hour); !at.After(moment.Add(2 * time.Hour)); at = at.Add(time.Minute) {
			if !at.Before(from) && !at.After(to) && feedErr == nil {
				f.lines <- journal(at, "minute "+at.Format("15:04"))
			}
		}
		close(f.lines)
		*feeds = append(*feeds, f)
		return f, nil
	}}, 160, 20)
	settle(v, v.Init())
	return v, feeds
}

func settle(v *Viewer, cmd tea.Cmd) (closed *ClosedMsg) {
	if cmd == nil {
		return nil
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			if got := settle(v, c); got != nil {
				closed = got
			}
		}
		return closed
	case ClosedMsg:
		return &msg
	case nil:
		return nil
	default:
		return settle(v, v.Update(msg))
	}
}

func pressIn(v *Viewer, key string) *ClosedMsg {
	var msg tea.Msg = tea.PasteMsg{Content: key}
	if r := []rune(key); len(r) == 1 {
		msg = tea.KeyPressMsg{Code: r[0], Text: key}
	}
	switch key {
	case "esc":
		msg = tea.KeyPressMsg{Code: tea.KeyEsc}
	case "enter":
		msg = tea.KeyPressMsg{Code: tea.KeyEnter}
	}
	return settle(v, v.Update(msg))
}

func on(t *testing.T, v *Viewer, want string) {
	t.Helper()
	if got := selectedText(v.m); !strings.HasSuffix(got, want) {
		t.Errorf("on %q, want %q", got, want)
	}
}

func TestOpensOnTheMoment(t *testing.T) {
	v, _ := viewerAround(t, nil)
	on(t, v, "minute 12:00")
	if got := len(v.m.set.Entries); got != 11 {
		t.Errorf("%d lines, want 5 minutes either side", got)
	}
	if view := screen(v.m); !strings.Contains(view, "± 5m") || strings.Count(view, "│") != 0 || !strings.Contains(view, "▌") {
		t.Errorf("view:\n%s", view)
	}
	pressIn(v, "j")
	if view := screen(v.m); strings.Count(view, "│") != 1 {
		t.Errorf("the moment's own line is not marked:\n%s", view)
	}
}

func TestTimestampWithoutZoneDoesNotMoveTheCursor(t *testing.T) {
	v := NewViewer(Moment{From: moment, To: moment, Open: func(_, _ time.Time) (Feed, error) {
		f := &fakeFeed{lines: make(chan string, 2)}
		f.lines <- journal(moment.Add(-time.Second), "2026-11-14 23:00:00 INFO before")
		f.lines <- journal(moment, "2026-11-14 01:00:00 INFO after")
		close(f.lines)
		return f, nil
	}}, 100, 20)
	settle(v, v.Init())
	on(t, v, "after")
}

func TestQuietMomentOpensOnTheLineBefore(t *testing.T) {
	v := NewViewer(Moment{From: moment, To: moment.Add(time.Second), Open: func(_, _ time.Time) (Feed, error) {
		f := &fakeFeed{lines: make(chan string, 2)}
		f.lines <- journal(moment.Add(-time.Second), "cause")
		f.lines <- journal(moment.Add(8*time.Second), "aftermath")
		close(f.lines)
		return f, nil
	}}, 100, 20)
	settle(v, v.Init())
	on(t, v, "cause")
}

func TestWindowResizes(t *testing.T) {
	v, feeds := viewerAround(t, nil)
	pressIn(v, "+")
	on(t, v, "minute 12:00")
	if got := len(v.m.set.Entries); got != 31 || !(*feeds)[0].closed {
		t.Errorf("%d lines after widening, first read closed: %v", got, (*feeds)[0].closed)
	}
	// Where the user went is kept, not the moment.
	pressIn(v, "k")
	pressIn(v, "+")
	on(t, v, "minute 11:59")
	pressIn(v, "+")
	if len(*feeds) != 3 {
		t.Errorf("%d reads; the widest window should not be read again", len(*feeds))
	}
	pressIn(v, "---")
	if got := len(v.m.set.Entries); got != 3 {
		t.Errorf("%d lines after a burst of -, want 3", got)
	}
	for i, f := range *feeds {
		if !f.closed {
			t.Errorf("read %d left running", i)
		}
	}
}

func TestLinesOfAReplacedWindowAreDropped(t *testing.T) {
	v, _ := viewerAround(t, nil)
	v.Update(linesMsg{from: make(chan string), lines: []string{journal(moment, "stale")}})
	if len(v.m.set.Entries) != 11 {
		t.Error("a stale line was added")
	}
}

func TestLeaving(t *testing.T) {
	v, _ := viewerAround(t, nil)
	pressIn(v, "/")
	pressIn(v, "12:0")
	pressIn(v, "enter")
	if pressIn(v, "esc") != nil {
		t.Error("esc should clear the search first")
	}
	for _, key := range []string{"esc", "q"} {
		if c := pressIn(v, key); c == nil || !c.At.IsZero() {
			t.Errorf("%s: %+v", key, c)
		}
	}
	if c := pressIn(v, "m"); c == nil || !c.At.Equal(moment) {
		t.Errorf("m: %+v", c)
	}
}

func TestOnlyHealthChecksSaysHowToSeeThem(t *testing.T) {
	v := NewViewer(Moment{From: moment, To: moment, Open: func(_, _ time.Time) (Feed, error) {
		f := &fakeFeed{lines: make(chan string, 1)}
		f.lines <- journal(moment, `127.0.0.1 - - "GET /health HTTP/1.1" 200 2`)
		close(f.lines)
		return f, nil
	}}, 160, 20)
	settle(v, v.Init())
	if view := screen(v.m); !strings.Contains(view, "h shows health checks") {
		t.Errorf("view:\n%s", view)
	}
	pressIn(v, "h")
	if len(v.m.visible) != 1 {
		t.Error("h did not show it")
	}
}

func TestEmptyAndFailedWindows(t *testing.T) {
	v := NewViewer(Moment{From: moment, To: moment, Open: func(_, _ time.Time) (Feed, error) {
		f := &fakeFeed{lines: make(chan string)}
		close(f.lines)
		return f, nil
	}}, 160, 20)
	settle(v, v.Init())
	if view := screen(v.m); !strings.Contains(view, "Nothing logged between") || !strings.Contains(view, "+ widens") {
		t.Errorf("empty:\n%s", view)
	}
	v, _ = viewerAround(t, errors.New("ssh said no"))
	if view := screen(v.m); !strings.Contains(view, "ssh said no") {
		t.Errorf("failed:\n%s", view)
	}
}
