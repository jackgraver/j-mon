package query

import (
	"time"

	"j-mon/internal/protocol"
)

// MetricSource is something that sends app metrics, and what it sends.
type MetricSource struct {
	protocol.SourceID
	LastSeen time.Time    `json:"last_seen"`
	Metrics  []MetricInfo `json:"metrics"`
}

// Label names a source the way SeriesQuery.Source selects it: its service,
// or its host for metrics about the host itself.
func (s *MetricSource) Label() string { return SourceLabel(s.SourceID) }

// SourceLabel is MetricSource.Label for a bare SourceID.
func SourceLabel(id protocol.SourceID) string {
	if id.Service != "" {
		return id.Service
	}
	return id.Host
}

// MetricInfo is one metric a source sends.
type MetricInfo struct {
	Name     string        `json:"name"`
	Unit     string        `json:"unit,omitempty"`
	Kind     protocol.Kind `json:"kind"`
	Series   int           `json:"series"`
	LastSeen time.Time     `json:"last_seen"`
}

// SeriesQuery selects the series of one metric over a window.
type SeriesQuery struct {
	Metric string
	// Source limits the result to one MetricSource.Label; empty means all.
	Source string
	// Since is the start of the window, which runs to the newest point.
	Since time.Time
}

// Series is one metric with one set of labels, summed up over a window.
type Series struct {
	Source      protocol.SourceID    `json:"source"`
	Metric      string               `json:"metric"`
	Scope       string               `json:"scope,omitempty"`
	Unit        string               `json:"unit,omitempty"`
	Kind        protocol.Kind        `json:"kind"`
	Temporality protocol.Temporality `json:"temporality,omitempty"`
	Monotonic   bool                 `json:"monotonic,omitempty"`
	Labels      map[string]string    `json:"labels"`
	LastSeen    time.Time            `json:"last_seen"`

	// Exactly one of these is set: Histogram for a histogram, Level for a
	// value that goes up and down, and Counter for any other sum.
	Level     *Level     `json:"level,omitempty"`
	Counter   *Counter   `json:"counter,omitempty"`
	Histogram *Histogram `json:"histogram,omitempty"`
}

// Level sums up a value that goes up and down: a gauge, or a cumulative sum
// that isn't monotonic, such as a queue's length.
type Level struct {
	Last float64 `json:"last"`
	Min  float64 `json:"min"`
	Max  float64 `json:"max"`
	Avg  float64 `json:"avg"`
}

// Counter is how much a sum grew in the window.
type Counter struct {
	Increase float64 `json:"increase"`
	// From and To are when the source was reporting within the window. They
	// are the same for every series of a source's metric, so rates add up,
	// and equal when there was too little to measure growth by.
	From time.Time `json:"from,omitzero"`
	To   time.Time `json:"to,omitzero"`
}

// PerSec is the average rate; ok is false if it is unknown.
func (c Counter) PerSec() (rate float64, ok bool) {
	if !c.To.After(c.From) {
		return 0, false
	}
	return c.Increase / c.To.Sub(c.From).Seconds(), true
}

// Add combines the growth of two counters, over the time either covers.
func (c Counter) Add(o Counter) Counter {
	if !o.To.After(o.From) {
		return c
	}
	if !c.To.After(c.From) {
		return o
	}
	c.Increase += o.Increase
	if o.From.Before(c.From) {
		c.From = o.From
	}
	if o.To.After(c.To) {
		c.To = o.To
	}
	return c
}

// Histogram is what a histogram observed in the window. Its Increase is the
// number of observations.
type Histogram struct {
	Counter
	// Sum is nil if the sender left it out.
	Sum *float64 `json:"sum,omitempty"`
	// Bounds are the buckets' upper limits. Buckets has one more entry, for
	// everything above the last bound.
	Bounds  []float64 `json:"bounds,omitempty"`
	Buckets []uint64  `json:"buckets,omitempty"`
}

// Mean is the average observation; ok is false if it is unknown.
func (h *Histogram) Mean() (mean float64, ok bool) {
	if h.Sum == nil || h.Increase == 0 {
		return 0, false
	}
	return *h.Sum / h.Increase, true
}

// Quantile is an estimate from histogram buckets.
type Quantile struct {
	Value float64
	// AtLeast marks a quantile past the last bound, where Value is that
	// bound and the real figure is somewhere above it.
	AtLeast bool
}

// Quantile estimates the q-th quantile (0 to 1), assuming observations are
// spread evenly within a bucket. ok is false if there is nothing to go on.
func (h *Histogram) Quantile(q float64) (est Quantile, ok bool) {
	var total uint64
	for _, n := range h.Buckets {
		total += n
	}
	if total == 0 || len(h.Bounds) == 0 || len(h.Buckets) != len(h.Bounds)+1 {
		return Quantile{}, false
	}
	rank, below := q*float64(total), 0.0
	for i, n := range h.Buckets[:len(h.Bounds)] {
		if n == 0 || below+float64(n) < rank {
			below += float64(n)
			continue
		}
		upper := h.Bounds[i]
		// The first bucket has no lower limit; for durations and sizes it
		// is zero, and otherwise the bound itself is the best guess.
		lower := min(0, upper)
		if i > 0 {
			lower = h.Bounds[i-1]
		}
		return Quantile{Value: lower + (upper-lower)*(rank-below)/float64(n)}, true
	}
	return Quantile{Value: h.Bounds[len(h.Bounds)-1], AtLeast: true}, true
}
