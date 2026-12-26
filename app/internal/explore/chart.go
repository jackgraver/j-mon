package explore

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"j-mon/internal/query"
)

// maxGap is the longest stretch one reading is drawn over. An agent thins
// its spool to a sample a minute at worst, so more than this between two
// readings means the service or the collection stopped.
const maxGap = 2 * time.Minute

// mark is something that happened to a service at a reading. Where several
// share a column the highest is shown.
type mark int

const (
	markNone      mark = iota
	markRecreated      // a new container took over the name
	markRestart
	markDown
	markOOM
)

var markRunes = map[mark]string{markRecreated: "N", markRestart: "R", markDown: "D", markOOM: "O"}

// markAt says what happened at readings[i]; readings are oldest first.
func markAt(readings []query.ServiceReading, i int) mark {
	r := &readings[i]
	switch {
	case r.OOMKillsDelta != nil && *r.OOMKillsDelta > 0:
		return markOOM
	case i > 0 && r.Problem() == query.ServiceDown && readings[i-1].Problem() != query.ServiceDown:
		return markDown
	case r.Restarted || r.RestartsDelta != nil && *r.RestartsDelta > 0:
		return markRestart
	case i > 0 && r.Instance != readings[i-1].Instance:
		return markRecreated
	}
	return markNone
}

// column is one screen column of the chart. It shows the highest readings of
// its stretch of time, so that no spike is averaged away.
type column struct {
	cpu, mem *float64
	mark     mark
}

// axis maps a stretch of time onto columns.
type axis struct {
	from, to time.Time
	cols     int
}

func (a axis) col(t time.Time) int {
	c := int(float64(t.Sub(a.from)) / float64(a.to.Sub(a.from)) * float64(a.cols))
	return min(max(c, 0), a.cols-1)
}

// columns lays readings (oldest first) out on the axis. A reading covers the
// time since the one before it, which is what its CPU was measured over.
func (a axis) columns(readings []query.ServiceReading) []column {
	out := make([]column, a.cols)
	for i := range readings {
		r := &readings[i]
		last := a.col(r.At)
		first := last
		if i > 0 && r.At.Sub(readings[i-1].At) <= maxGap {
			first = min(a.col(readings[i-1].At)+1, last)
		}
		var mem *float64
		if r.MemBytes != nil {
			v := float64(*r.MemBytes)
			mem = &v
		}
		for c := first; c <= last; c++ {
			out[c].cpu = higher(out[c].cpu, r.CPUPct)
			out[c].mem = higher(out[c].mem, mem)
		}
		out[last].mark = max(out[last].mark, markAt(readings, i))
	}
	return out
}

func higher(a, b *float64) *float64 {
	if a == nil || b != nil && *b > *a {
		return b
	}
	return a
}

var (
	styleTitle  = lipgloss.NewStyle().Bold(true)
	styleDim    = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	styleBar    = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	styleMem    = lipgloss.NewStyle().Foreground(lipgloss.Color("4"))
	styleCursor = lipgloss.NewStyle().Foreground(lipgloss.Color("3")).Bold(true)
	styleBad    = lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Bold(true)
)

const axisWidth = 7

var eighths = []string{" ", "▁", "▂", "▃", "▄", "▅", "▆", "▇", "█"}

// plot draws one value per column as bars rows high, from zero to top. The
// scale fits the data, unlike the overview's sparklines, because one service
// is compared with itself here and top is written beside it.
func plot(values []*float64, cursor, rows int, top float64, label string, bar lipgloss.Style) []string {
	out := make([]string, 0, rows)
	for row := rows - 1; row >= 0; row-- {
		var line strings.Builder
		axisLabel := ""
		if row == rows-1 {
			axisLabel = label
		} else if row == 0 {
			axisLabel = "0"
		}
		line.WriteString(styleDim.Render(fmt.Sprintf("%*s ", axisWidth-1, axisLabel)))
		cells := make([]string, len(values))
		for c, v := range values {
			cells[c] = " "
			if v != nil {
				cells[c] = eighths[filled(*v, top, rows, row)]
			}
		}
		if cursor < 0 {
			line.WriteString(bar.Render(strings.Join(cells, "")))
		} else {
			at := cells[cursor]
			if at == " " {
				at = "│"
			}
			line.WriteString(bar.Render(strings.Join(cells[:cursor], "")) +
				styleCursor.Render(at) + bar.Render(strings.Join(cells[cursor+1:], "")))
		}
		out = append(out, line.String())
	}
	return out
}

// filled is how many eighths of the cell at row a bar covers. Even a zero
// shows, or it would look the same as no data.
func filled(v, top float64, rows, row int) int {
	n := int(math.Round(v / top * float64(rows*8)))
	if row == 0 {
		n = max(n, 1)
	}
	return min(max(n-row*8, 0), 8)
}

// marksRow draws the marks under the chart.
func marksRow(cols []column, cursor int) string {
	var b strings.Builder
	b.WriteString(strings.Repeat(" ", axisWidth))
	for i, c := range cols {
		switch {
		case c.mark != markNone:
			b.WriteString(styleBad.Render(markRunes[c.mark]))
		case i == cursor:
			b.WriteString(styleCursor.Render("▲"))
		default:
			b.WriteString(" ")
		}
	}
	return b.String()
}

// cpuTop is the smallest round percentage that fits v.
func cpuTop(v float64) float64 {
	for _, top := range []float64{5, 10, 25, 50} {
		if v <= top {
			return top
		}
	}
	return math.Ceil(v/100) * 100
}

// memTop is the smallest power of two that fits v, from 1 MiB.
func memTop(v float64) float64 {
	top := float64(1 << 20)
	for top < v {
		top *= 2
	}
	return top
}

// timeAxis labels both ends of the chart, in local time.
func timeAxis(a axis) string {
	layout := "15:04"
	if a.from.Local().YearDay() != a.to.Local().YearDay() {
		layout = "2 Jan 15:04"
	}
	from, to := a.from.Local().Format(layout), a.to.Local().Format(layout+" MST")
	gap := max(1, a.cols-len(from)-len(to))
	return styleDim.Render(strings.Repeat(" ", axisWidth) + from + strings.Repeat(" ", gap) + to)
}
