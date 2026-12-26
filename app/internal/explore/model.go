package explore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"j-mon/internal/logs"
	"j-mon/internal/logs/tui"
	"j-mon/internal/query"
)

type screen int

const (
	screenHosts screen = iota
	screenServices
	screenChart
	screenLogs
)

// spans are how much history can be shown at once.
var spans = []time.Duration{15 * time.Minute, time.Hour, 6 * time.Hour, 24 * time.Hour}

const defaultSpan = 1

type model struct {
	ctx  context.Context
	opts Options
	open openLogs
	now  func() time.Time

	screen        screen
	width, height int

	hosts   []query.HostStatus
	hostRow int

	// host and what is shown of it. services is every service with readings
	// in the range, series the one on the chart (readings oldest first).
	host       *query.HostStatus
	services   []service
	serviceRow int
	series     service
	reading    int // the selected one, indexing series.Readings

	span int
	end  time.Time // of the range; zero follows the host's newest sample
	axis axis      // the range that was loaded

	want    string // the service named on the command line, until found
	loading int    // the newest load's number, while it runs
	loads   int
	err     error
	notice  string

	logs *tui.Viewer
}

// service is one service's history with what the list says about it.
type service struct {
	query.ServiceSeries
	label  string // tells apart services that share a name
	shared int    // how many share it
	peak   int    // index of the highest CPU reading, -1 if none is known
	gone   bool   // no longer reported at the end of the range
}

func newModel(ctx context.Context, o Options) *model {
	return &model{ctx: ctx, opts: o, open: readExcerpt(ctx), now: time.Now, span: defaultSpan, want: o.Service}
}

func (m *model) Init() tea.Cmd {
	if m.opts.Host != "" {
		return m.enterHost(m.opts.Host)
	}
	return m.loadHosts()
}

// hostsMsg and historyMsg are the results of loads. seq tells whether the
// user has moved on since.
type hostsMsg struct {
	seq   int
	hosts []query.HostStatus
	err   error
}

type historyMsg struct {
	seq      int
	host     *query.HostStatus
	axis     axis
	services []service
	err      error
}

func (m *model) startLoad() int {
	m.loads++
	m.loading, m.err, m.notice = m.loads, nil, ""
	return m.loads
}

func (m *model) loadHosts() tea.Cmd {
	seq := m.startLoad()
	return func() tea.Msg {
		hosts, err := m.opts.Source.Overview(m.ctx, 1)
		return hostsMsg{seq, hosts, err}
	}
}

func (m *model) enterHost(id string) tea.Cmd {
	m.screen, m.serviceRow, m.end = screenServices, 0, time.Time{}
	m.host, m.services = &query.HostStatus{}, nil
	m.host.Host.ID = id
	return m.loadHistory()
}

// loadHistory reads the range for every service of the host. The chart
// needs only one, but shares the read so that going back finds the list
// showing the same range.
func (m *model) loadHistory() tea.Cmd {
	seq, id, end, span := m.startLoad(), m.host.Host.ID, m.end, spans[m.span]
	return func() tea.Msg {
		host, err := m.opts.Source.Host(m.ctx, id, 1)
		if err != nil {
			return historyMsg{seq: seq, err: err}
		}
		newest := host.LastSeen
		if s := host.Latest(); s != nil {
			newest = s.At
		}
		if end.IsZero() || end.After(newest) {
			end = newest
		}
		a := axis{from: end.Add(-span), to: end}
		// Agents sample at most once a second.
		limit := int(span/time.Second) + 1
		series, err := m.opts.Source.ServiceHistory(m.ctx, id, query.ServiceFilter{From: a.from, To: a.to, Limit: limit})
		return historyMsg{seq: seq, host: host, axis: a, services: summarize(series), err: err}
	}
}

// summarize prepares series for display, busiest first: whoever comes here
// from a spike is looking for what caused it.
func summarize(series []query.ServiceSeries) []service {
	uses := map[string]int{}
	var newest time.Time
	for _, s := range series {
		uses[s.Name]++
		if at := s.Readings[0].At; at.After(newest) {
			newest = at
		}
	}
	out := make([]service, 0, len(series))
	for _, s := range series {
		slices.Reverse(s.Readings)
		v := service{ServiceSeries: s, label: s.Name, shared: uses[s.Name], peak: peakOf(s.Readings, 0, len(s.Readings))}
		if v.shared > 1 && s.Container != "" && s.Container != s.Name {
			v.label += " (" + s.Container + ")"
		}
		v.gone = s.Readings[len(s.Readings)-1].At.Before(newest)
		out = append(out, v)
	}
	slices.SortStableFunc(out, func(a, b service) int { return cmp.Compare(b.peakCPU(), a.peakCPU()) })
	return out
}

// peakOf is the index in [from, to) of the reading with the highest CPU,
// the first of equals, or -1 if none is known.
func peakOf(readings []query.ServiceReading, from, to int) int {
	best := -1
	for i := from; i < to; i++ {
		if cpu := readings[i].CPUPct; cpu != nil && (best < 0 || *cpu > *readings[best].CPUPct) {
			best = i
		}
	}
	return best
}

// peakCPU is -1 when unknown, which sorts last.
func (s *service) peakCPU() float64 {
	if s.peak < 0 {
		return -1
	}
	return *s.Readings[s.peak].CPUPct
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case hostsMsg:
		if msg.seq == m.loading {
			return m, m.showHosts(msg)
		}
		return m, nil
	case historyMsg:
		if msg.seq == m.loading {
			m.showHistory(msg)
		}
		return m, nil
	case tui.ClosedMsg:
		m.leaveLogs(msg)
		return m, nil
	case tea.KeyMsg:
		if msg.String() == "ctrl+c" {
			return m, tea.Quit
		}
		if m.screen != screenLogs {
			return m, m.handleKeys(msg)
		}
	}
	if m.logs != nil {
		return m, m.logs.Update(msg)
	}
	return m, nil
}

func (m *model) showHosts(msg hostsMsg) tea.Cmd {
	m.loading, m.hosts, m.err = 0, msg.hosts, msg.err
	m.hostRow = min(m.hostRow, max(0, len(m.hosts)-1))
	if len(m.hosts) == 1 && m.host == nil {
		return m.enterHost(m.hosts[0].Host.ID)
	}
	return nil
}

func (m *model) showHistory(msg historyMsg) {
	m.loading, m.err = 0, msg.err
	if msg.err != nil {
		return
	}
	selected := m.selectedKey()
	m.host, m.axis, m.services = msg.host, msg.axis, msg.services
	m.serviceRow = max(0, slices.IndexFunc(m.services, func(s service) bool { return s.Key == selected }))

	switch m.screen {
	case screenServices:
		if m.want == "" {
			return
		}
		i := slices.IndexFunc(m.services, func(s service) bool {
			return s.Name == m.want || s.Container == m.want || s.Key == m.want
		})
		if i < 0 {
			m.notice = fmt.Sprintf("no service %q in this range", m.want)
		} else {
			m.serviceRow = i
			m.enterChart()
		}
		m.want = ""
	case screenChart, screenLogs:
		at := m.selected().At
		if len(m.services) == 0 || m.services[m.serviceRow].Key != selected {
			m.series.Readings, m.reading = nil, 0
			return
		}
		m.series = m.services[m.serviceRow]
		m.selectAt(at)
	}
}

// selectedKey is the service the user is on.
func (m *model) selectedKey() string {
	if m.screen == screenChart || m.screen == screenLogs {
		return m.series.Key
	}
	if m.serviceRow < len(m.services) {
		return m.services[m.serviceRow].Key
	}
	return ""
}

// enterChart opens on the peak, the likeliest reason for coming.
func (m *model) enterChart() {
	m.screen, m.series = screenChart, m.services[m.serviceRow]
	m.reading = m.series.peak
	if m.reading < 0 {
		m.reading = len(m.series.Readings) - 1
	}
}

// selected is the reading under the cursor; a zero one if there is none.
func (m *model) selected() query.ServiceReading {
	if m.reading < len(m.series.Readings) {
		return m.series.Readings[m.reading]
	}
	return query.ServiceReading{}
}

// selectAt selects the reading that covers t: the first one taken at or
// after it.
func (m *model) selectAt(t time.Time) {
	r := m.series.Readings
	i, _ := slices.BinarySearchFunc(r, t, func(r query.ServiceReading, t time.Time) int { return r.At.Compare(t) })
	m.reading = min(i, max(0, len(r)-1))
}

// handleKeys splits a burst of typed keys, which arrives as one event.
func (m *model) handleKeys(k tea.KeyMsg) tea.Cmd {
	if k.Type != tea.KeyRunes || len(k.Runes) < 2 {
		return m.handleKey(k.String())
	}
	var cmds []tea.Cmd
	for i, r := range k.Runes {
		if m.screen == screenLogs {
			cmds = append(cmds, m.logs.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: k.Runes[i:]}))
			break
		}
		cmds = append(cmds, m.handleKey(string(r)))
	}
	return tea.Batch(cmds...)
}

func (m *model) handleKey(key string) tea.Cmd {
	m.notice = ""
	switch key {
	case "q":
		return tea.Quit
	case "r":
		if m.screen == screenHosts {
			return m.loadHosts()
		}
		m.end = time.Time{}
		return m.loadHistory()
	}
	switch m.screen {
	case screenHosts:
		return m.handleHostsKey(key)
	case screenServices:
		return m.handleServicesKey(key)
	default:
		return m.handleChartKey(key)
	}
}

func (m *model) handleHostsKey(key string) tea.Cmd {
	if key == "enter" && m.hostRow < len(m.hosts) {
		return m.enterHost(m.hosts[m.hostRow].Host.ID)
	}
	m.hostRow = m.moveRow(key, m.hostRow, len(m.hosts))
	return nil
}

func (m *model) handleServicesKey(key string) tea.Cmd {
	switch key {
	case "enter":
		if m.loading == 0 && m.serviceRow < len(m.services) {
			m.enterChart()
		}
		return nil
	case "esc":
		m.screen = screenHosts
		return m.loadHosts()
	}
	if cmd, ok := m.changeRange(key); ok {
		return cmd
	}
	m.serviceRow = m.moveRow(key, m.serviceRow, len(m.services))
	return nil
}

func (m *model) moveRow(key string, row, rows int) int {
	switch key {
	case "up", "k":
		row--
	case "down", "j":
		row++
	case "pgup":
		row -= m.listRows()
	case "pgdown":
		row += m.listRows()
	case "home", "g":
		row = 0
	case "end", "G":
		row = rows - 1
	}
	return min(max(row, 0), max(0, rows-1))
}

func (m *model) handleChartKey(key string) tea.Cmd {
	last := len(m.series.Readings) - 1
	switch key {
	case "esc":
		m.screen = screenServices
		return nil
	case "enter":
		return m.enterLogs()
	case "left", "h":
		m.moveColumns(-1)
	case "right", "l":
		m.moveColumns(1)
	case "shift+left", "H", "pgup":
		m.moveColumns(-10)
	case "shift+right", "L", "pgdown":
		m.moveColumns(10)
	case ",":
		m.reading = max(0, m.reading-1)
	case ".":
		m.reading = min(m.reading+1, max(0, last))
	case "home", "g":
		m.reading = 0
	case "end", "G":
		m.reading = max(0, last)
	case "p":
		if m.series.peak >= 0 {
			m.reading = m.series.peak
		} else {
			m.notice = "no CPU reading in this range"
		}
	case "m":
		m.selectMemoryPeak()
	case "n":
		m.selectMark(1)
	case "N":
		m.selectMark(-1)
	default:
		cmd, _ := m.changeRange(key)
		return cmd
	}
	return nil
}

// moveColumns moves by columns that have a reading, onto the highest one in
// each, since that is the one drawn.
func (m *model) moveColumns(delta int) {
	r := m.series.Readings
	if len(r) == 0 {
		return
	}
	step := 1
	if delta < 0 {
		step, delta = -1, -delta
	}
	a := m.chartAxis()
	for ; delta > 0; delta-- {
		i, col := m.reading, a.col(r[m.reading].At)
		for i >= 0 && i < len(r) && a.col(r[i].At) == col {
			i += step
		}
		if i < 0 || i >= len(r) {
			return
		}
		lo, hi := i, i+1
		for lo > 0 && a.col(r[lo-1].At) == a.col(r[i].At) {
			lo--
		}
		for hi < len(r) && a.col(r[hi].At) == a.col(r[i].At) {
			hi++
		}
		m.reading = i
		if p := peakOf(r, lo, hi); p >= 0 {
			m.reading = p
		}
	}
}

func (m *model) selectMemoryPeak() {
	best := -1
	for i, r := range m.series.Readings {
		if r.MemBytes != nil && (best < 0 || *r.MemBytes > *m.series.Readings[best].MemBytes) {
			best = i
		}
	}
	if best < 0 {
		m.notice = "no memory reading in this range"
		return
	}
	m.reading = best
}

func (m *model) selectMark(step int) {
	r := m.series.Readings
	for i := m.reading + step; i >= 0 && i < len(r); i += step {
		if markAt(r, i) != markNone {
			m.reading = i
			return
		}
	}
	m.notice = "no more restarts or OOM kills in this range"
}

// changeRange handles the keys that load another stretch of time, and
// reports whether key was one.
func (m *model) changeRange(key string) (tea.Cmd, bool) {
	switch key {
	case "+", "=", "-":
		next := m.span + 1
		if key == "-" {
			next = m.span - 1
		}
		if next < 0 || next >= len(spans) {
			return nil, true
		}
		m.span = next
		if m.screen == screenChart && len(m.series.Readings) > 0 {
			m.end = m.selected().At.Add(spans[next] / 2)
		}
	case "[":
		m.end = m.axis.to.Add(-spans[m.span] / 2)
	case "]":
		m.end = m.axis.to.Add(spans[m.span] / 2)
	default:
		return nil, false
	}
	return m.loadHistory(), true
}

// moment is the stretch the selected reading was measured over: the time
// since the one before it.
func (m *model) moment() (from, to time.Time) {
	to = m.selected().At
	from = to
	if m.reading > 0 {
		from = m.series.Readings[m.reading-1].At
	}
	if to.Sub(from) > maxGap {
		from = to.Add(-maxGap)
	}
	return from, to
}

func (m *model) enterLogs() tea.Cmd {
	if len(m.series.Readings) == 0 {
		return nil
	}
	target, err := m.opts.resolveTarget(m.host)
	if err != nil {
		m.notice = err.Error()
		return nil
	}
	names := []string{m.series.Name}
	if c := m.series.Container; c != "" && c != m.series.Name {
		names = append(names, c)
	}
	title := m.host.Host.ID + " › " + m.series.Name
	if m.series.shared > 1 {
		title += fmt.Sprintf(" (all %d)", m.series.shared)
	}
	from, to := m.moment()
	m.screen = screenLogs
	m.logs = tui.NewViewer(tui.Moment{
		Title: title, From: from, To: to,
		Open: func(from, to time.Time) (tui.Feed, error) {
			feed, err := m.open(logs.Excerpt{Target: target, Names: names, From: from, To: to})
			if err != nil {
				return nil, err
			}
			return hintedFeed{feed, m.host.Host.ID}, nil
		},
	}, m.width, m.height)
	return m.logs.Init()
}

// hintedFeed says what to do when the logs could not be read.
type hintedFeed struct {
	tui.Feed
	hostID string
}

func (f hintedFeed) Close() error {
	err := f.Feed.Close()
	if err == nil || errors.Is(err, context.Canceled) {
		return nil
	}
	return fmt.Errorf("%w. If that is the wrong destination, pass -ssh %s=user@host", err, f.hostID)
}

func (m *model) leaveLogs(msg tui.ClosedMsg) {
	m.logs.Close()
	m.logs, m.screen = nil, screenChart
	if !msg.At.IsZero() {
		m.selectAt(msg.At)
	}
}
