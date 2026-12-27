package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"slices"

	"j-mon/internal/protocol"
	"j-mon/internal/query"
	"j-mon/internal/storage/db"
)

func (s *Store) MetricSources(ctx context.Context) ([]query.MetricSource, error) {
	rows, err := s.q.ListMetrics(ctx)
	if err != nil {
		return nil, fmt.Errorf("read metric sources: %w", err)
	}

	var out []query.MetricSource
	var current int64
	for _, r := range rows {
		if len(out) == 0 || r.MetricSource.ID != current {
			out = append(out, query.MetricSource{SourceID: sourceOf(r.MetricSource)})
			current = r.MetricSource.ID
		}
		m := query.MetricInfo{Name: r.Name, Unit: r.Unit, Kind: r.Kind, Series: int(r.Series), LastSeen: timeOf(r.LastMs)}
		at := &out[len(out)-1]
		at.Metrics = append(at.Metrics, m)
		if m.LastSeen.After(at.LastSeen) {
			at.LastSeen = m.LastSeen
		}
	}
	return out, nil
}

func sourceOf(m db.MetricSource) protocol.SourceID {
	return protocol.SourceID{Service: m.Service, Namespace: m.Namespace, Instance: m.Instance, Host: m.Host}
}

type seriesRow struct {
	id     int64
	series query.Series
	bounds []float64
	growth growth
}

func (s *Store) Series(ctx context.Context, q query.SeriesQuery) ([]query.Series, error) {
	selected, err := s.selectSeries(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("read metric %q: %w", q.Metric, err)
	}
	since := msOf(q.Since)
	spans := map[spanKey]*span{}
	kept := selected[:0]
	for _, r := range selected {
		found, err := s.readWindow(ctx, r, since)
		if err != nil {
			return nil, fmt.Errorf("read metric %q: %w", q.Metric, err)
		}
		if !found {
			continue
		}
		kept = append(kept, r)
		if r.series.Level == nil {
			k := spanOf(&r.series)
			if spans[k] == nil {
				spans[k] = &span{from: math.MaxInt64, first: math.MaxInt64}
			}
			spans[k].include(&r.growth)
		}
	}

	out := make([]query.Series, 0, len(kept))
	for _, r := range kept {
		if r.series.Level == nil {
			r.finish(spans[spanOf(&r.series)])
		}
		out = append(out, r.series)
	}
	return out, nil
}

func (s *Store) selectSeries(ctx context.Context, q query.SeriesQuery) ([]*seriesRow, error) {
	rows, err := s.q.ListMetricSeries(ctx, db.ListMetricSeriesParams{Name: q.Metric, Source: q.Source})
	if err != nil {
		return nil, err
	}

	var out []*seriesRow
	for _, row := range rows {
		m := row.MetricSeries
		r := &seriesRow{id: m.ID, series: query.Series{
			Source: sourceOf(row.MetricSource), Metric: m.Name, Scope: m.Scope, Unit: m.Unit,
			Kind: m.Kind, Temporality: m.Temporality, Monotonic: m.Monotonic,
		}}
		if err := json.Unmarshal([]byte(m.Labels), &r.series.Labels); err != nil {
			return nil, fmt.Errorf("labels of series %d: %w", r.id, err)
		}
		if m.Bounds != "" {
			if err := json.Unmarshal([]byte(m.Bounds), &r.bounds); err != nil {
				return nil, fmt.Errorf("bounds of series %d: %w", r.id, err)
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// readWindow sums up a series' points from since on. It reports false if
// there are none.
func (s *Store) readWindow(ctx context.Context, r *seriesRow, since int64) (bool, error) {
	m := &r.series
	if m.Kind == protocol.KindGauge || m.Kind == protocol.KindSum && !m.Monotonic && m.Temporality == protocol.Cumulative {
		return s.readLevel(ctx, r, since)
	}

	g := &r.growth
	g.since, g.delta = since, m.Temporality == protocol.Delta
	var err error
	g.seenBefore, err = s.q.HasMetricPointsBefore(ctx, db.HasMetricPointsBeforeParams{SeriesID: r.id, AtMs: since})
	if err != nil {
		return false, err
	}
	points, err := s.q.ListMetricPoints(ctx, db.ListMetricPointsParams{SeriesID: r.id, AtMs: since})
	if err != nil {
		return false, err
	}
	for _, point := range points {
		p := reading{at: point.AtMs, start: point.StartMs}
		if point.Value != nil {
			p.value = sql.NullFloat64{Float64: *point.Value, Valid: true}
		}
		if point.Count != nil {
			p.count = uint64(*point.Count)
		}
		if p.buckets, err = unpackBuckets(point.Buckets); err != nil {
			return false, err
		}
		g.add(p)
	}
	m.LastSeen = timeOf(g.lastAt)
	return g.points > 0, nil
}

func (s *Store) readLevel(ctx context.Context, r *seriesRow, since int64) (bool, error) {
	level, err := s.q.MetricLevel(ctx, db.MetricLevelParams{SeriesID: r.id, AtMs: since})
	if err != nil || level.LastMs == 0 {
		return false, err
	}
	last, err := s.q.MetricValueAt(ctx, db.MetricValueAtParams{SeriesID: r.id, AtMs: level.LastMs})
	if err != nil {
		return false, err
	}
	if last == nil {
		return false, fmt.Errorf("series %d has a point without a value", r.id)
	}
	r.series.Level = &query.Level{Last: *last, Min: level.Min, Max: level.Max, Avg: level.Avg}
	r.series.LastSeen = timeOf(level.LastMs)
	return true, nil
}

type reading struct {
	at, start int64
	value     sql.NullFloat64
	count     uint64
	buckets   []uint64
}

type growth struct {
	since int64
	delta bool
	// seenBefore says the series has points from before the window.
	seenBefore bool

	points          int
	firstAt, lastAt int64
	// from is when the growth counted so far began.
	from  int64
	total reading
	// held is a first reading whose growth can't be dated from this series
	// alone: see resolve.
	held *reading

	// streams holds the last reading for each start time. A restart begins a
	// new stream, and during a rolling deploy the old and new process can
	// report side by side.
	streams map[int64]reading
}

func (g *growth) add(p reading) {
	first := g.points == 0
	g.points++
	g.lastAt = p.at
	if first {
		g.firstAt, g.from = p.at, p.at
		g.streams = map[int64]reading{}
	}

	if g.delta {
		if first {
			if p.start == 0 {
				return // covers an unknown length of time
			}
			g.from = p.start
		}
		g.grow(p)
		return
	}

	prev, continues := g.streams[p.start]
	g.streams[p.start] = p
	switch {
	case continues && !p.below(prev):
		g.grow(p.minus(prev))
	case continues:
		// It restarted without saying so. What it shows now is the least
		// that happened since.
		g.grow(p)
	case p.start >= g.since:
		if first {
			g.from = p.start
		}
		g.grow(p)
	case first && !g.seenBefore:
		g.held = &p
	}
}

func (g *growth) grow(by reading) {
	t := &g.total
	if by.value.Valid {
		t.value.Float64 += by.value.Float64
		t.value.Valid = true
	}
	t.count += by.count
	if len(t.buckets) == 0 {
		t.buckets = slices.Clone(by.buckets)
		return
	}
	for i := range min(len(t.buckets), len(by.buckets)) {
		t.buckets[i] += by.buckets[i]
	}
}

func (p reading) below(prev reading) bool {
	if len(p.buckets) != len(prev.buckets) || p.count < prev.count {
		return true
	}
	for i := range p.buckets {
		if p.buckets[i] < prev.buckets[i] {
			return true
		}
	}
	// A histogram's sum may fall if it observes negative values.
	return p.count == 0 && prev.count == 0 && p.value.Float64 < prev.value.Float64
}

func (p reading) minus(prev reading) reading {
	p.value.Float64 -= prev.value.Float64
	p.value.Valid = p.value.Valid && prev.value.Valid
	p.count -= prev.count
	buckets := make([]uint64, len(p.buckets))
	for i := range buckets {
		buckets[i] = p.buckets[i] - prev.buckets[i]
	}
	p.buckets = buckets
	return p
}

// spanKey picks out the series that one source exports together.
type spanKey struct {
	source      protocol.SourceID
	scope       string
	temporality protocol.Temporality
}

func spanOf(m *query.Series) spanKey { return spanKey{m.Source, m.Scope, m.Temporality} }

// span is when a source was exporting a metric within the window. Rates are
// taken over it rather than over each series' own points, so that a status
// code first seen a minute ago isn't given a minute's worth of rate.
type span struct {
	from, to int64
	// first is the earliest export in the window.
	first int64
}

func (s *span) include(g *growth) {
	s.from = min(s.from, g.from)
	s.first = min(s.first, g.firstAt)
	s.to = max(s.to, g.lastAt)
}

// resolve settles a reading that opened a series whose counter began before
// the window. If its source had already exported in the window without this
// series, the series is new and all of it counts: otherwise the first error
// an app ever returns would go unseen. If not, it is only a baseline.
func (g *growth) resolve(s *span) {
	if g.held != nil && s.first < g.firstAt {
		g.grow(*g.held)
	}
	g.held = nil
}

func (r *seriesRow) finish(s *span) {
	g := &r.growth
	g.resolve(s)
	counter := query.Counter{From: timeOf(s.from), To: timeOf(s.to)}
	if r.series.Kind != protocol.KindHistogram {
		counter.Increase = g.total.value.Float64
		r.series.Counter = &counter
		return
	}
	counter.Increase = float64(g.total.count)
	h := &query.Histogram{Counter: counter, Bounds: r.bounds, Buckets: g.total.buckets}
	if g.total.value.Valid {
		h.Sum = new(float64)
		*h.Sum = g.total.value.Float64
	}
	if len(h.Buckets) == 0 && len(r.bounds) > 0 {
		h.Buckets = make([]uint64, len(r.bounds)+1)
	}
	r.series.Histogram = h
}
