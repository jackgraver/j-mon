package view

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

// appStaleAfter is a few of OpenTelemetry's default 60s export intervals.
const appStaleAfter = 5 * time.Minute

// Error thresholds, as a percentage of requests. A small share of failing
// requests is already a problem, unlike a small share of CPU in use.
const (
	ErrorWarnPct = 1.0
	ErrorCritPct = 5.0
)

func Apps(w io.Writer, sources []query.MetricSource, o Options) error {
	o = o.normalise()
	p := palette{enabled: o.Color}
	if len(sources) == 0 {
		_, err := fmt.Fprintf(w, "%s\n", "No app has sent its own metrics yet: point its OTLP/HTTP exporter at `j-mon serve`.\n"+
			"For the servers and what runs on them, see `j-mon status` and `j-mon host <server>`.")
		return err
	}
	t := newTable(2, col{"APP", alignLeft}, col{"INSTANCE", alignLeft}, col{"HOST", alignLeft},
		col{"SEEN", alignRight}, col{"METRICS", alignRight}, col{"SERIES", alignRight})
	for i := range sources {
		src := &sources[i]
		series := 0
		for _, m := range src.Metrics {
			series += m.Series
		}
		t.add(appName(p, src.SourceID), textOrDash(p, src.Instance), textOrDash(p, src.Host), seenCell(p, src.LastSeen, o),
			strconv.Itoa(len(src.Metrics)), strconv.Itoa(series))
	}
	return t.render(w, p)
}

// App renders one app. sources are its instances.
func App(w io.Writer, sources []query.MetricSource, routes []query.Route, window time.Duration, o Options) error {
	o = o.normalise()
	p := palette{enabled: o.Color}
	if err := Apps(w, sources, o); err != nil {
		return err
	}
	if len(routes) > 0 {
		if _, err := fmt.Fprintf(w, "\n%s\n", p.bold("HTTP requests, last "+shortDuration(window))); err != nil {
			return err
		}
		if err := routeTable(p, routes).render(w, p); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(w, "\n%s\n", p.bold("Metrics")); err != nil {
		return err
	}
	return metricTable(p, sources, o).render(w, p)
}

func routeTable(p palette, routes []query.Route) *table {
	t := newTable(2, col{"METHOD", alignLeft}, col{"ROUTE", alignLeft}, col{"REQ/S", alignRight}, col{"ERRORS", alignRight},
		col{"P50", alignRight}, col{"P95", alignRight}, col{"P99", alignRight}, col{"STATUS", alignLeft})
	for i := range routes {
		r := &routes[i]
		path := r.Path
		if path == "" {
			path = p.dim("(no route)")
		}
		t.add(textOrDash(p, r.Method), path, rateCell(p, r.Requests, ""), errorCell(p, r),
			quantileCell(p, r.Latency, 0.50, "s"), quantileCell(p, r.Latency, 0.95, "s"), quantileCell(p, r.Latency, 0.99, "s"),
			statusCell(p, r))
	}
	return t
}

func errorCell(p palette, r *query.Route) string {
	ratio, ok := r.ErrorRatio()
	if !ok {
		return p.dim(placeholder)
	}
	pct := ratio * 100
	text := fmt.Sprintf("%.1f%%", pct)
	if pct > 0 && pct < 0.1 {
		text = "<0.1%"
	}
	return p.forErrorPct(pct, text)
}

func (p palette) forErrorPct(pct float64, text string) string {
	switch {
	case pct >= ErrorCritPct:
		return p.forLevel(levelCrit, text)
	case pct >= ErrorWarnPct:
		return p.forLevel(levelWarn, text)
	}
	return text
}

func statusCell(p palette, r *query.Route) string {
	parts := make([]string, len(r.Statuses))
	for i, s := range r.Statuses {
		code := s.Code
		if code == "" {
			code = "none"
		}
		parts[i] = code + p.dim("×"+humanCount(s.Count))
	}
	return strings.Join(parts, "  ")
}

// metricTable lists metrics by name, adding up an app's instances.
func metricTable(p palette, sources []query.MetricSource, o Options) *table {
	type key struct {
		name, unit string
		kind       protocol.Kind
	}
	merged := map[key]query.MetricInfo{}
	for _, src := range sources {
		for _, m := range src.Metrics {
			k := key{m.Name, m.Unit, m.Kind}
			at, ok := merged[k]
			if !ok {
				merged[k] = m
				continue
			}
			at.Series += m.Series
			if m.LastSeen.After(at.LastSeen) {
				at.LastSeen = m.LastSeen
			}
			merged[k] = at
		}
	}
	metrics := make([]query.MetricInfo, 0, len(merged))
	for _, m := range merged {
		metrics = append(metrics, m)
	}
	slices.SortFunc(metrics, func(a, b query.MetricInfo) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Unit, b.Unit))
	})
	t := newTable(2, col{"NAME", alignLeft}, col{"KIND", alignLeft}, col{"UNIT", alignLeft},
		col{"SERIES", alignRight}, col{"SEEN", alignRight})
	for _, m := range metrics {
		t.add(m.Name, string(m.Kind), textOrDash(p, m.Unit), strconv.Itoa(m.Series), seenCell(p, m.LastSeen, o))
	}
	return t
}

// Metric renders every series of one metric over a window. Apps may use one
// name for different kinds of metric, so each kind has its own table.
func Metric(w io.Writer, name string, series []query.Series, window time.Duration, o Options) error {
	o = o.normalise()
	p := palette{enabled: o.Color}

	source := []col{{"APP", alignLeft}, {"INSTANCE", alignLeft}, {"LABELS", alignLeft}}
	right := func(heads ...string) []col {
		cols := slices.Clone(source)
		for _, h := range heads {
			cols = append(cols, col{h, alignRight})
		}
		return cols
	}
	levels := newTable(2, right("LAST", "MIN", "AVG", "MAX", "SEEN")...)
	counters := newTable(2, right("RATE", "INCREASE", "SEEN")...)
	histograms := newTable(2, right("RATE", "MEAN", "P50", "P95", "P99", "SEEN")...)

	for i := range series {
		s := &series[i]
		cells := []string{appName(p, s.Source), textOrDash(p, cmp.Or(s.Source.Instance, s.Source.Host)), labelsCell(p, s.Labels)}
		seen := seenCell(p, s.LastSeen, o)
		switch {
		case s.Level != nil:
			l := s.Level
			levels.add(append(cells, humanValue(l.Last, s.Unit), humanValue(l.Min, s.Unit),
				humanValue(l.Avg, s.Unit), humanValue(l.Max, s.Unit), seen)...)
		case s.Counter != nil:
			increase := p.dim(placeholder)
			if _, ok := s.Counter.PerSec(); ok {
				increase = humanValue(s.Counter.Increase, s.Unit)
			}
			counters.add(append(cells, rateCell(p, *s.Counter, s.Unit), increase, seen)...)
		case s.Histogram != nil:
			h := s.Histogram
			mean := p.dim(placeholder)
			if v, ok := h.Mean(); ok {
				mean = humanValue(v, s.Unit)
			}
			histograms.add(append(cells, rateCell(p, h.Counter, ""), mean, quantileCell(p, h, 0.50, s.Unit),
				quantileCell(p, h, 0.95, s.Unit), quantileCell(p, h, 0.99, s.Unit), seen)...)
		}
	}

	if _, err := fmt.Fprintf(w, "%s  %s\n", p.bold(name), p.dim("last "+shortDuration(window))); err != nil {
		return err
	}
	for _, t := range []*table{levels, counters, histograms} {
		if len(t.rows) == 0 {
			continue
		}
		if _, err := io.WriteString(w, "\n"); err != nil {
			return err
		}
		if err := t.render(w, p); err != nil {
			return err
		}
	}
	return nil
}

func appName(p palette, id protocol.SourceID) string {
	if id.Service == "" {
		return p.dim("(server) ") + id.Host
	}
	if id.Namespace != "" {
		return p.dim(id.Namespace+"/") + id.Service
	}
	return id.Service
}

func textOrDash(p palette, s string) string {
	if s == "" {
		return p.dim(placeholder)
	}
	return s
}

func seenCell(p palette, at time.Time, o Options) string {
	age := o.Now.Sub(at)
	if age > appStaleAfter {
		return p.forLevel(levelWarn, relAge(age))
	}
	return relAge(age)
}

func labelsCell(p palette, labels map[string]string) string {
	names := make([]string, 0, len(labels))
	for name := range labels {
		names = append(names, name)
	}
	slices.Sort(names)
	for i, name := range names {
		names[i] = p.dim(name+"=") + labels[name]
	}
	if len(names) == 0 {
		return p.dim(placeholder)
	}
	return strings.Join(names, " ")
}

func rateCell(p palette, c query.Counter, unit string) string {
	rate, ok := c.PerSec()
	if !ok {
		return p.dim(placeholder)
	}
	if unit == "By" {
		return humanValue(rate, unit) + "/s"
	}
	return humanCount(rate) + "/s"
}

func quantileCell(p palette, h *query.Histogram, q float64, unit string) string {
	if h == nil {
		return p.dim(placeholder)
	}
	est, ok := h.Quantile(q)
	if !ok {
		return p.dim(placeholder)
	}
	if est.AtLeast {
		return ">" + humanValue(est.Value, unit)
	}
	return humanValue(est.Value, unit)
}

// humanValue renders a value in its OpenTelemetry (UCUM) unit.
func humanValue(v float64, unit string) string {
	switch unit {
	case "By":
		if v < 0 {
			return "-" + humanBytes(uint64(-v))
		}
		return humanBytes(uint64(v))
	case "s":
		return humanSeconds(v)
	case "ms":
		return humanSeconds(v / 1e3)
	case "us":
		return humanSeconds(v / 1e6)
	case "ns":
		return humanSeconds(v / 1e9)
	case "%":
		return humanCount(v) + "%"
	}
	// "1" is dimensionless and "{request}" is only an annotation, which the
	// metric's name already says.
	if unit == "" || unit == "1" || strings.HasPrefix(unit, "{") {
		return humanCount(v)
	}
	return humanCount(v) + " " + unit
}

// humanCount renders a number to about three significant figures.
func humanCount(v float64) string {
	if v < 0 {
		return "-" + humanCount(-v)
	}
	switch {
	case v >= 1e12:
		return fmt.Sprintf("%.3gT", v/1e12)
	case v >= 1e9:
		return fmt.Sprintf("%.3gG", v/1e9)
	case v >= 1e6:
		return fmt.Sprintf("%.3gM", v/1e6)
	case v >= 1e4:
		return fmt.Sprintf("%.3gk", v/1e3)
	case v >= 100 || v == float64(int64(v)):
		return fmt.Sprintf("%.0f", v)
	case v < 0.001:
		return "<0.001"
	}
	return strconv.FormatFloat(v, 'g', 3, 64)
}

func humanSeconds(v float64) string {
	switch {
	case v < 0:
		return "-" + humanSeconds(-v)
	case v == 0:
		return "0s"
	case v < 1e-3:
		return fmt.Sprintf("%.3gµs", v*1e6)
	case v < 1:
		return fmt.Sprintf("%.3gms", v*1e3)
	case v < 100:
		return fmt.Sprintf("%.3gs", v)
	}
	return shortDuration(time.Duration(v * float64(time.Second)))
}

// shortDuration is a duration without Go's trailing zero units: 1h rather
// than 1h0m0s.
func shortDuration(d time.Duration) string {
	s := d.Round(time.Second).String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}
