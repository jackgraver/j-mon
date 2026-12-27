package explore

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/mattn/go-runewidth"

	"j-mon/internal/query"
	"j-mon/internal/view"
)

const unknown = "—"

func (m *model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	return v
}

func (m *model) render() string {
	if m.width == 0 {
		return "loading…"
	}
	if m.screen == screenLogs {
		return m.logs.View()
	}
	var head, keys string
	var body []string
	switch m.screen {
	case screenHosts:
		head, body = styleTitle.Render("j-mon explore"), m.viewHosts()
		keys = "↑↓ move · enter services · r reload · q quit"
	case screenServices:
		head, body = m.heading(m.host.Host.ID), m.viewServices()
		keys = "↑↓ move · enter chart · +/- longer/shorter · [ ] earlier/later · r latest · esc servers · q quit"
	case screenChart:
		head, body = m.heading(m.host.Host.ID+" › "+m.series.label), m.viewChart()
		keys = "enter logs · ←→ move (H/L faster, ,/. one reading) · p CPU peak · m memory peak · n/N next/previous mark · +/- longer/shorter · [ ] earlier/later · r latest · esc back · q quit"
	}
	status := ""
	switch {
	case m.err != nil:
		status = styleBad.Render(m.err.Error())
	case m.loading > 0:
		status = styleDim.Render("loading…")
	case m.notice != "":
		status = styleCursor.Render(m.notice)
	}
	// Wrapped rather than cut: an error ends with what to do about it, and
	// the keys are the only help there is.
	wrap := lipgloss.NewStyle().Width(m.width)
	foot := wrap.Render(status) + "\n" + wrap.Render(styleDim.Render(keys))
	rows := max(1, m.height-1-lipgloss.Height(foot))
	body = body[:min(len(body), rows)]
	for len(body) < rows {
		body = append(body, "")
	}
	cut := lipgloss.NewStyle().MaxWidth(m.width)
	lines := append([]string{head}, body...)
	for i := range lines {
		lines[i] = cut.Render(lines[i])
	}
	return strings.Join(lines, "\n") + "\n" + foot
}

func (m *model) heading(title string) string {
	out := styleTitle.Render(title)
	if m.axis.to.IsZero() {
		return out
	}
	return out + styleDim.Render(fmt.Sprintf("  %s to %s", spanName(spans[m.span]), stamp(m.axis.to)))
}

func spanName(d time.Duration) string {
	if d < time.Hour {
		return fmt.Sprintf("%dm", d/time.Minute)
	}
	return fmt.Sprintf("%dh", d/time.Hour)
}

// stamp writes t in local time and, since log lines carry UTC, in that too
// when it differs.
func stamp(t time.Time) string {
	local := t.Local()
	s := local.Format("2 Jan 15:04:05 MST")
	if _, offset := local.Zone(); offset != 0 {
		s += t.UTC().Format(" (15:04:05Z)")
	}
	return s
}

// listRows is how many rows of a list are sure to fit.
func (m *model) listRows() int { return max(1, m.height-7) }

// rows cuts a list to the screen, around the selected row.
func (m *model) rows(lines []string, selected int) []string {
	n := m.listRows()
	from := min(max(selected-n/2, 0), max(0, len(lines)-n))
	return lines[from:min(len(lines), from+n)]
}

func gutter(selected bool) string {
	if selected {
		return styleCursor.Render("▌ ")
	}
	return "  "
}

func cell(s string, w int) string {
	return runewidth.FillRight(runewidth.Truncate(s, w, "…"), w)
}

func (m *model) viewHosts() []string {
	if len(m.hosts) == 0 {
		if m.loading > 0 || m.err != nil {
			return nil
		}
		return []string{"", styleDim.Render("No servers yet: collect from one first, with `j-mon pull` or -pull.")}
	}
	lines := make([]string, len(m.hosts))
	for i := range m.hosts {
		h := &m.hosts[i]
		services := "no service metrics"
		if h.Services != nil {
			services = fmt.Sprintf("%d services", len(h.Services.Services))
		}
		lines[i] = gutter(i == m.hostRow) + cell(h.Host.ID, 28) + " " + cell(services, 20) +
			styleDim.Render("last seen "+view.Age(m.now().Sub(h.LastSeen))+" ago")
	}
	return append([]string{""}, m.rows(lines, m.hostRow)...)
}

const sparkCells = 24

func (m *model) viewServices() []string {
	if len(m.services) == 0 {
		if m.loading > 0 || m.err != nil {
			return nil
		}
		text := "No service readings in this range. + shows more of the past."
		if m.host.Services == nil {
			text = "This server has sent no service metrics. Its offsite agent (j-mon-agent) may be too old to."
		}
		return []string{"", styleDim.Render(text)}
	}
	labelW := 12
	for i := range m.services {
		labelW = min(max(labelW, runewidth.StringWidth(m.services[i].label)), 32)
	}
	head := styleDim.Render(fmt.Sprintf("  %-*s %9s  %-*s %6s  %-9s %s", labelW, "SERVICE", "PEAK CPU%", sparkCells, "CPU, OF ONE CORE", "MEM", "STATE", "EVENTS"))
	lines := make([]string, len(m.services))
	for i := range m.services {
		lines[i] = gutter(i == m.serviceRow) + m.viewService(&m.services[i], labelW)
	}
	return append([]string{"", head}, m.rows(lines, m.serviceRow)...)
}

func (m *model) viewService(s *service, labelW int) string {
	newest := &s.Readings[len(s.Readings)-1]
	a := axis{from: m.axis.from, to: m.axis.to, cols: sparkCells}
	state := cell(string(newest.State), 9)
	switch {
	case s.gone:
		state = styleBad.Render(cell("gone", 9))
	case newest.State == "":
		state = cell(unknown, 9)
	case newest.Problem() != query.ServiceOK:
		state = styleBad.Render(state)
	}
	return fmt.Sprintf("%s %9s  %s %6s  %s %s", cell(s.label, labelW), percent(s.peakReading().CPUPct),
		styleBar.Render(sparkline(a.columns(s.Readings))), memory(newest.MemBytes), state, events(s.Readings))
}

func (s *service) peakReading() query.ServiceReading {
	if s.peak < 0 {
		return query.ServiceReading{}
	}
	return s.Readings[s.peak]
}

// sparkline leaves columns without a reading blank.
func sparkline(cols []column) string {
	var b strings.Builder
	for _, c := range cols {
		if c.cpu == nil {
			b.WriteString(" ")
		} else {
			b.WriteString(view.Spark([]float64{*c.cpu}, 1))
		}
	}
	return b.String()
}

// events counts the marks in readings, worst first.
func events(readings []query.ServiceReading) string {
	counts := map[mark]int{}
	for i := range readings {
		counts[markAt(readings, i)]++
	}
	names := map[mark]string{markOOM: "OOM", markDown: "down", markRestart: "restart", markRecreated: "new"}
	var out []string
	for k := markOOM; k > markNone; k-- {
		if n := counts[k]; n > 0 {
			out = append(out, fmt.Sprintf("%d %s", n, names[k]))
		}
	}
	return styleBad.Render(strings.Join(out, ", "))
}

func percent(v *float64) string {
	if v == nil {
		return unknown
	}
	return fmt.Sprintf("%.1f", *v)
}

func memory(v *uint64) string {
	if v == nil {
		return unknown
	}
	return view.Bytes(*v)
}

// chartAxis is the loaded range at the width of the screen.
func (m *model) chartAxis() axis {
	return axis{from: m.axis.from, to: m.axis.to, cols: max(10, m.width-axisWidth)}
}

func (m *model) viewChart() []string {
	if len(m.series.Readings) == 0 {
		return []string{"", styleDim.Render("No readings in this range. [ and ] move it, + makes it longer.")}
	}
	a := m.chartAxis()
	cols := a.columns(m.series.Readings)
	cpu, mem := make([]*float64, len(cols)), make([]*float64, len(cols))
	var cpuMax, memMax *float64
	for i, c := range cols {
		cpu[i], mem[i] = c.cpu, c.mem
		cpuMax, memMax = higher(cpuMax, c.cpu), higher(memMax, c.mem)
	}
	cursor := a.col(m.selected().At)

	// Around the bars: the heading, two lines on the selection, two titles,
	// marks, the time axis, the marks' key and the footer.
	free := max(4, m.height-15)
	memRows := max(2, free/3)
	cpuRows := max(2, free-memRows)

	out := append([]string{""}, m.viewSelection()...)
	out = append(out, "", styleDim.Render("CPU% of one core"))
	top := cpuTop(0)
	if cpuMax != nil {
		top = cpuTop(*cpuMax)
	}
	out = append(out, plot(cpu, cursor, cpuRows, top, fmt.Sprintf("%.0f%%", top), styleBar)...)
	out = append(out, marksRow(cols, cursor), styleDim.Render("Memory"))
	top = memTop(0)
	if memMax != nil {
		top = memTop(*memMax)
	}
	out = append(out, plot(mem, cursor, memRows, top, view.Bytes(uint64(top)), styleMem)...)
	return append(out, timeAxis(a), styleDim.Render("O out of memory · D down · R restarted · N new container · blank is no data"))
}

func (m *model) viewSelection() []string {
	r := m.selected()
	mem := memory(r.MemBytes)
	if r.MemLimitBytes != nil {
		mem += " of " + view.Bytes(*r.MemLimitBytes)
	}
	cpu := percent(r.CPUPct)
	if r.CPUPct != nil {
		cpu += "%"
	}
	first := styleCursor.Render(stamp(r.At)) + styleDim.Render("  "+view.Age(m.now().Sub(r.At))+" ago")

	state := string(r.State)
	if state == "" {
		state = "state unknown"
	}
	if r.ExitCode != nil {
		state += fmt.Sprintf(" (%d)", *r.ExitCode)
	}
	second := fmt.Sprintf("cpu %s  ·  mem %s  ·  %s", cpu, mem, state)
	what := map[mark]string{markOOM: "a process was killed for lack of memory", markDown: "went down", markRestart: "restarted", markRecreated: "replaced by a new container"}
	if k := markAt(m.series.Readings, m.reading); k != markNone {
		second += "  ·  " + styleBad.Render(what[k])
	}
	return []string{first, second}
}
