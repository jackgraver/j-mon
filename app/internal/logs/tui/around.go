package tui

import (
	"fmt"
	"sort"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"j-mon/internal/logs/filter"
	"j-mon/internal/logs/load"
	"j-mon/internal/logs/logline"
)

// Moment is a stretch of time to show the logs around.
type Moment struct {
	// Title says whose logs they are, in the header.
	Title string
	// From and To bound the stretch itself, whose lines are marked. The
	// viewer opens on the first of them, or the last line before.
	From, To time.Time
	// Open starts reading the lines received between two times. It is called
	// again each time the user widens or narrows the window.
	Open func(from, to time.Time) (Feed, error)
}

// Feed is a bounded input being read.
type Feed interface {
	// Lines delivers the input and is closed at the end of it.
	Lines() <-chan string
	// Close stops reading, if it has not ended, and returns why it ended
	// early, if it did.
	Close() error
}

// ClosedMsg is sent when the user leaves a Viewer.
type ClosedMsg struct {
	// At is the time of the line whose metrics the user asked for, or zero
	// if they only went back.
	At time.Time
}

// Viewer shows the logs around a Moment, as part of a larger program.
type Viewer struct{ m *model }

func NewViewer(moment Moment, width, height int) *Viewer {
	m := newModel(Options{Set: &load.Set{}, Filter: filter.Filter{}})
	m.around = &around{Moment: moment, span: defaultSpan, seek: moment.From, seeking: true}
	m.width, m.height = width, height
	return &Viewer{m}
}

func (v *Viewer) Init() tea.Cmd { return v.m.reopen() }

func (v *Viewer) Update(msg tea.Msg) tea.Cmd {
	_, cmd := v.m.Update(msg)
	return cmd
}

func (v *Viewer) View() string { return v.m.View() }

// Close stops reading. The Viewer must not be used after it.
func (v *Viewer) Close() {
	if a := v.m.around; a.feed != nil {
		_ = a.feed.Close()
		a.feed = nil
	}
}

// spans are the window widths, either side of the moment.
var spans = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}

const defaultSpan = 1

// around is the state of a viewer that shows a Moment.
type around struct {
	Moment
	span int // index into spans
	feed Feed
	err  error

	// While seeking, the cursor stays on the first line at or after seek as
	// lines arrive. Moving the cursor ends it.
	seek    time.Time
	seeking bool
}

func (a *around) window() (from, to time.Time) {
	return a.From.Add(-spans[a.span]), a.To.Add(spans[a.span])
}

// reopen reads the current window from the start, dropping what was loaded.
func (m *model) reopen() tea.Cmd {
	a := m.around
	old := a.feed
	a.feed, a.err = a.Open(a.window())

	*m.set = load.Set{}
	m.visible, m.cursor, m.offset = nil, 0, 0
	m.labels, m.labelW = nil, 0
	m.probes, m.system = 0, 0
	m.live = a.err == nil

	var cmds []tea.Cmd
	if old != nil {
		cmds = append(cmds, func() tea.Msg { _ = old.Close(); return nil })
	}
	if m.live {
		m.opts.Live = a.feed.Lines()
		m.stream = m.set.NewStream(a.Title)
		cmds = append(cmds, waitLines(m.opts.Live))
	}
	return tea.Batch(cmds...)
}

func (m *model) resize(step int) tea.Cmd {
	a := m.around
	next := min(max(a.span+step, 0), len(spans)-1)
	if next == a.span {
		return nil
	}
	if e, ok := m.selected(); ok && !a.seeking {
		a.seek = e.Received
	}
	a.span, a.seeking = next, true
	return m.reopen()
}

// placeCursor puts the cursor on the time sought, in the middle of the
// screen. If nothing was logged during the moment, that is the last line
// before it: what led to it is worth more than what came after.
func (m *model) placeCursor() {
	a := m.around
	received := func(i int) time.Time { return m.set.Entries[m.visible[i]].Received }
	i := sort.Search(len(m.visible), func(i int) bool { return !received(i).Before(a.seek) })
	if i > 0 && i < len(m.visible) && received(i).After(a.To) && received(i).After(a.seek) {
		i--
	}
	m.cursor = min(i, max(0, len(m.visible)-1))
	m.offset = m.cursor - m.rows()/2
}

func (m *model) leave(at time.Time) tea.Cmd {
	return func() tea.Msg { return ClosedMsg{At: at} }
}

// inMoment reports whether e is within the marked stretch itself.
func (m *model) inMoment(e *logline.Entry) bool {
	a := m.around
	return a != nil && !e.Received.Before(a.From) && !e.Received.After(a.To)
}

func (m *model) viewEmptyWindow() []string {
	a := m.around
	style, text := styleErr, ""
	if a.err != nil {
		text = a.err.Error()
	} else {
		from, to := a.window()
		style, text = styleDim, fmt.Sprintf("Nothing logged between %s.", TimeRange(from, to))
		if a.span < len(spans)-1 {
			text += " + widens the window."
		}
	}
	lines := wrapHard(text, max(1, m.width))
	for i := range lines {
		lines[i] = style.Render(lines[i])
	}
	return lines
}

func (a *around) heading() string {
	return styleTitle.Render(a.Title) + styleDim.Render(fmt.Sprintf("  %s ± %s", TimeRange(a.From, a.To), shortSpan(spans[a.span])))
}

func shortSpan(d time.Duration) string {
	if d >= time.Hour {
		return fmt.Sprintf("%dh", d/time.Hour)
	}
	return fmt.Sprintf("%dm", d/time.Minute)
}

// TimeRange writes a stretch of time in local time and, since log lines
// carry UTC, in that too when it differs.
func TimeRange(from, to time.Time) string {
	in := func(loc *time.Location) string {
		f, t := from.In(loc), to.In(loc)
		layout := "15:04:05"
		if f.YearDay() != t.YearDay() || f.Year() != t.Year() {
			layout = "2 Jan 15:04:05"
		}
		return f.Format("2 Jan 15:04:05") + "–" + t.Format(layout)
	}
	local := from.Local()
	if _, offset := local.Zone(); offset == 0 {
		return in(time.UTC) + " UTC"
	}
	return fmt.Sprintf("%s %s (%s–%sZ)", in(time.Local), local.Format("MST"),
		from.UTC().Format("15:04:05"), to.UTC().Format("15:04:05"))
}
