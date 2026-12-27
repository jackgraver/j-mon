package explore

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"j-mon/internal/logs"
	"j-mon/internal/logs/tui"
	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

var base = time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

// fakeSource is one host whose services have a reading every 10 seconds
// up to base.
type fakeSource struct {
	query.Source
	hosts   []query.HostStatus
	series  []query.ServiceSeries
	filters []query.ServiceFilter
}

func (f *fakeSource) Overview(context.Context, int) ([]query.HostStatus, error) { return f.hosts, nil }

func (f *fakeSource) Host(_ context.Context, id string, _ int) (*query.HostStatus, error) {
	for _, h := range f.hosts {
		if h.Host.ID == id {
			return &h, nil
		}
	}
	return nil, query.ErrNoHost
}

func (f *fakeSource) ServiceHistory(_ context.Context, _ string, filter query.ServiceFilter) ([]query.ServiceSeries, error) {
	f.filters = append(f.filters, filter)
	var out []query.ServiceSeries
	for _, s := range f.series {
		kept := s
		kept.Readings = nil
		for _, r := range s.Readings {
			if !r.At.Before(filter.From) && !r.At.After(filter.To) {
				kept.Readings = append(kept.Readings, r)
			}
		}
		if len(kept.Readings) > 0 {
			out = append(out, kept)
		}
	}
	return out, nil
}

func hostNamed(id, pulledFrom string) query.HostStatus {
	return query.HostStatus{Host: protocol.Host{ID: id}, LastSeen: base, PulledFrom: pulledFrom,
		Samples: []query.Snapshot{{At: base}}, Services: &query.ServiceList{}}
}

// container's readings have the given CPU, the last of them at base.
func container(name, containerName string, cpu ...float64) query.ServiceSeries {
	s := query.ServiceSeries{ServiceIdentity: query.ServiceIdentity{Key: "container/" + containerName, Kind: protocol.KindContainer, Name: name, Container: containerName}}
	for i := len(cpu) - 1; i >= 0; i-- {
		s.Readings = append(s.Readings, query.ServiceReading{
			At: base.Add(-time.Duration(len(cpu)-1-i) * 10 * time.Second), Instance: "abc",
			State: protocol.StateRunning, CPUPct: ptr(cpu[i]), MemBytes: ptr(uint64(100 << 20)),
		})
	}
	return s
}

type fakeFeed struct {
	lines  chan string
	err    error
	closed *int
}

func (f fakeFeed) Lines() <-chan string { return f.lines }
func (f fakeFeed) Close() error         { *f.closed++; return f.err }

type harness struct {
	*testing.T
	m      *model
	src    *fakeSource
	opened []logs.Excerpt
	closed int
	logErr error
}

func start(t *testing.T, src *fakeSource, o Options) *harness {
	t.Helper()
	o.Source = src
	h := &harness{T: t, src: src, m: newModel(context.Background(), o)}
	h.m.now = func() time.Time { return base.Add(time.Minute) }
	h.m.open = func(e logs.Excerpt) (tui.Feed, error) {
		h.opened = append(h.opened, e)
		lines := make(chan string, 100)
		for at := e.From; !at.After(e.To); at = at.Add(5 * time.Second) {
			lines <- fmt.Sprintf(`{"cursor":"x","t":%d,"src":"backend","msg":"line %s"}`, at.UnixMicro(), at.Format("15:04:05"))
			if len(lines) == cap(lines) {
				break
			}
		}
		close(lines)
		return fakeFeed{lines, h.logErr, &h.closed}, nil
	}
	h.m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	h.settle(h.m.Init())
	return h
}

// settle runs cmd and whatever follows from it.
func (h *harness) settle(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			h.settle(c)
		}
	case nil, tea.QuitMsg:
	default:
		_, next := h.m.Update(msg)
		h.settle(next)
	}
}

func (h *harness) press(keys ...string) {
	named := map[string]rune{"enter": tea.KeyEnter, "esc": tea.KeyEsc, "left": tea.KeyLeft, "right": tea.KeyRight, "down": tea.KeyDown, "end": tea.KeyEnd}
	for _, k := range keys {
		var msg tea.Msg = tea.PasteMsg{Content: k}
		if r := []rune(k); len(r) == 1 {
			msg = tea.KeyPressMsg{Code: r[0], Text: k}
		}
		if code, ok := named[k]; ok {
			msg = tea.KeyPressMsg{Code: code}
		}
		_, cmd := h.m.Update(msg)
		h.settle(cmd)
	}
}

func (h *harness) shows(want ...string) {
	h.Helper()
	got := ansi.Strip(h.m.render())
	for _, w := range want {
		if !strings.Contains(got, w) {
			h.Errorf("no %q in:\n%s", w, got)
		}
	}
}

func (h *harness) selectedAt(want time.Time) {
	h.Helper()
	if got := h.m.selected().At; !got.Equal(want) {
		h.Errorf("selected %s, want %s", got, want)
	}
}

func TestSpikeToItsLogsAndBack(t *testing.T) {
	src := &fakeSource{hosts: []query.HostStatus{hostNamed("web-01", "jack@web")}, series: []query.ServiceSeries{
		container("postgres", "shop-postgres-1", 1, 1, 2, 1),
		container("backend", "shop-backend-1", 3, 180, 4, 5),
	}}
	h := start(t, src, Options{})
	// The only host is entered, and the busiest service comes first.
	h.shows("web-01", "backend", "180.0", "postgres")
	h.press("enter")
	spike := base.Add(-20 * time.Second)
	h.selectedAt(spike)
	h.shows("backend", "cpu 180.0%", "200%")

	h.press("enter")
	if len(h.opened) != 1 {
		t.Fatalf("opened %d log reads", len(h.opened))
	}
	e := h.opened[0]
	// CPU is measured since the reading before, so the moment starts there.
	if e.Target != "jack@web" || !reflect.DeepEqual(e.Names, []string{"backend", "shop-backend-1"}) ||
		!e.From.Equal(spike.Add(-10*time.Second-5*time.Minute)) || !e.To.Equal(spike.Add(5*time.Minute)) {
		t.Errorf("read %+v", e)
	}
	h.shows("web-01 › backend", "± 5m", "line 11:59:30")

	h.press("esc")
	if h.m.screen != screenChart || h.closed == 0 {
		t.Errorf("screen = %v, closed %d", h.m.screen, h.closed)
	}
	h.selectedAt(spike)
}

func TestLogLineBackToItsMetrics(t *testing.T) {
	src := &fakeSource{hosts: []query.HostStatus{hostNamed("web-01", "web")}, series: []query.ServiceSeries{container("backend", "b", 1, 90, 1, 1)}}
	h := start(t, src, Options{Host: "web-01", Service: "backend"})
	h.press("enter")
	// Three lines on is 11:59:45, which the 11:59:50 reading covers.
	h.press("down", "down", "down", "m")
	h.selectedAt(base.Add(-10 * time.Second))
}

func TestCommandLineGoesStraightToTheChart(t *testing.T) {
	src := &fakeSource{hosts: []query.HostStatus{hostNamed("web-01", "web"), hostNamed("web-02", "web2")}, series: []query.ServiceSeries{container("a", "a", 50), container("b", "shop-b-1", 1)}}
	h := start(t, src, Options{Host: "web-02", Service: "shop-b-1"})
	if h.m.screen != screenChart || h.m.series.Name != "b" {
		t.Errorf("screen %v, service %q", h.m.screen, h.m.series.Name)
	}
	h = start(t, src, Options{Host: "web-02", Service: "nope"})
	h.shows(`no service "nope"`, "web-02")

	h = start(t, src, Options{})
	h.shows("web-01", "web-02")
	h.press("down", "enter")
	h.shows("web-02")
}

func TestRangeKeepsTheSelectedMoment(t *testing.T) {
	cpu := make([]float64, 200)
	cpu[50] = 95
	src := &fakeSource{hosts: []query.HostStatus{hostNamed("web-01", "web")}, series: []query.ServiceSeries{container("backend", "b", cpu...)}}
	h := start(t, src, Options{Host: "web-01", Service: "backend"})
	spike := base.Add(-149 * 10 * time.Second)
	h.selectedAt(spike)
	h.press("-")
	h.selectedAt(spike)
	if f := src.filters[len(src.filters)-1]; f.To.Sub(f.From) != 15*time.Minute || f.From.After(spike) || f.To.Before(spike) {
		t.Errorf("range %s to %s does not hold %s", f.From, f.To, spike)
	}
	h.press("end", "r")
	if f := src.filters[len(src.filters)-1]; !f.To.Equal(base) {
		t.Errorf("r ends at %s, want the newest sample", f.To)
	}
	h.press("]")
	if f := src.filters[len(src.filters)-1]; !f.To.Equal(base) {
		t.Errorf("] went past the newest sample, to %s", f.To)
	}
}

func TestMovingByColumnLandsOnEachColumnsPeak(t *testing.T) {
	cpu := make([]float64, 360)
	cpu[300] = 70 // shares its column with quieter readings
	src := &fakeSource{hosts: []query.HostStatus{hostNamed("web-01", "web")}, series: []query.ServiceSeries{container("backend", "b", cpu...)}}
	h := start(t, src, Options{Host: "web-01", Service: "backend"})
	h.press("end")
	for range 200 {
		h.press("left")
		if *h.m.selected().CPUPct == 70 {
			return
		}
	}
	t.Error("stepped over the spike")
}

func TestStaleLoadIsIgnored(t *testing.T) {
	src := &fakeSource{hosts: []query.HostStatus{hostNamed("web-01", "web")}, series: []query.ServiceSeries{container("backend", "b", 1, 2)}}
	h := start(t, src, Options{Host: "web-01", Service: "backend"})
	_, slow := h.m.Update(tea.KeyPressMsg{Code: '+', Text: "+"})
	h.press("+")
	h.settle(slow)
	if got := h.m.axis.to.Sub(h.m.axis.from); got != 24*time.Hour {
		t.Errorf("showing %s, want the last range asked for", got)
	}
}

func TestUnknownIsNotZero(t *testing.T) {
	s := container("backend", "b", 1, 1)
	for i := range s.Readings {
		s.Readings[i].CPUPct, s.Readings[i].MemBytes = nil, nil
	}
	src := &fakeSource{hosts: []query.HostStatus{hostNamed("web-01", "web")}, series: []query.ServiceSeries{s}}
	h := start(t, src, Options{Host: "web-01", Service: "backend"})
	h.shows("cpu —", "mem —")
	h.press("p")
	h.shows("no CPU reading")
}

func TestMarks(t *testing.T) {
	s := container("backend", "b", 1, 1, 1, 1, 1)
	// Newest first: recreated, OOM kill, restart, down, fine.
	s.Readings[0].Instance = "def"
	s.Readings[1].OOMKillsDelta = ptr(uint64(1))
	s.Readings[2].Restarted, s.Readings[2].CPUPct = true, nil
	s.Readings[3].State, s.Readings[3].ExitCode = protocol.StateExited, ptr(1)
	src := &fakeSource{hosts: []query.HostStatus{hostNamed("web-01", "web")}, series: []query.ServiceSeries{s}}
	h := start(t, src, Options{Host: "web-01"})
	h.shows("1 OOM, 1 down, 1 restart, 1 new")
	h.press("enter", "g")
	for i, want := range []string{"went down", "restarted", "lack of memory", "new container"} {
		h.press("n")
		h.selectedAt(base.Add(time.Duration(i-3) * 10 * time.Second))
		h.shows(want)
	}
	h.press("n")
	h.shows("no more restarts")
}

func TestGapIsBlankNotDrawnOver(t *testing.T) {
	a := axis{from: base.Add(-time.Hour), to: base, cols: 60}
	cols := a.columns([]query.ServiceReading{
		{At: base.Add(-50 * time.Minute), CPUPct: ptr(1.0)},
		{At: base.Add(-49 * time.Minute), CPUPct: ptr(1.0)},
		{At: base.Add(-10 * time.Minute), CPUPct: ptr(1.0)},
	})
	var drawn []int
	for i, c := range cols {
		if c.cpu != nil {
			drawn = append(drawn, i)
		}
	}
	if !reflect.DeepEqual(drawn, []int{10, 11, 50}) {
		t.Errorf("drawn columns %v", drawn)
	}
}

func TestResolveTarget(t *testing.T) {
	pulled, local, pushed := hostNamed("web-01", "jack@web"), hostNamed("web-01", "local"), hostNamed("web-01", "")
	for name, tc := range map[string]struct {
		opts Options
		host query.HostStatus
		want string // empty for an error that names the flag
	}{
		"where it was pulled":    {Options{}, pulled, "jack@web"},
		"the collector's target": {Options{Remote: true}, pulled, "jack@web"},
		"this machine":           {Options{}, local, "local"},
		"the collector's own":    {Options{Remote: true}, local, ""},
		"pushed":                 {Options{}, pushed, ""},
		"override":               {Options{SSH: map[string]string{"": "other"}}, pulled, "other"},
		"override by host":       {Options{SSH: map[string]string{"": "other", "web-01": "this"}}, pulled, "this"},
		"override of another":    {Options{SSH: map[string]string{"db": "db"}}, pulled, "jack@web"},
	} {
		got, err := tc.opts.resolveTarget(&tc.host)
		if got != tc.want || (tc.want == "") != (err != nil) || err != nil && !strings.Contains(err.Error(), "-ssh web-01=") {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
}

func TestUnknownTargetIsExplainedOnTheChart(t *testing.T) {
	src := &fakeSource{hosts: []query.HostStatus{hostNamed("web-01", "")}, series: []query.ServiceSeries{container("backend", "b", 1)}}
	h := start(t, src, Options{Host: "web-01", Service: "backend"})
	h.press("enter")
	h.shows("-ssh web-01=user@host")
	if h.m.screen != screenChart || len(h.opened) != 0 {
		t.Error("left the chart without knowing where the logs are")
	}
}

func TestFailedReadSaysHowToFixIt(t *testing.T) {
	src := &fakeSource{hosts: []query.HostStatus{hostNamed("web-01", "web")}, series: []query.ServiceSeries{container("backend", "b", 1)}}
	h := start(t, src, Options{Host: "web-01", Service: "backend"})
	h.logErr = errors.New("connection refused")
	h.press("enter")
	h.shows("connection refused", "-ssh web-01=")
}

func TestParseSSH(t *testing.T) {
	got, err := ParseSSH([]string{"jump", "web-01=jack@web"})
	if err != nil || !reflect.DeepEqual(got, map[string]string{"": "jump", "web-01": "jack@web"}) {
		t.Errorf("%v, %v", got, err)
	}
	for _, bad := range [][]string{{"-oProxyCommand=x"}, {"=web"}, {"web-01="}, {"a", "b"}, {"web-01=-x"}} {
		if _, err := ParseSSH(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestEveryScreenFitsTheTerminal(t *testing.T) {
	src := &fakeSource{hosts: []query.HostStatus{hostNamed("web-01", "web")}, series: []query.ServiceSeries{container("backend", "b", 1, 2, 3)}}
	for _, size := range []tea.WindowSizeMsg{{Width: 60, Height: 20}, {Width: 80, Height: 24}, {Width: 200, Height: 60}} {
		h := start(t, src, Options{})
		h.m.Update(size)
		for _, keys := range []string{"r", "enter", "enter"} {
			h.press(keys)
			lines := strings.Split(ansi.Strip(h.m.render()), "\n")
			if len(lines) > size.Height {
				t.Errorf("%v, screen %v: %d lines", size, h.m.screen, len(lines))
			}
		}
	}
}
