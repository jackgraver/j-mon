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
)

// MetricSources lists everything that has sent app metrics, by name.
func (s *Store) MetricSources(ctx context.Context) ([]query.MetricSource, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT src.id, src.service, src.namespace, src.instance, src.host,
			ser.name, ser.unit, ser.kind, COUNT(*),
			COALESCE(MAX((SELECT MAX(at_ms) FROM metric_points WHERE series_id = ser.id)), 0)
		FROM metric_sources src JOIN metric_series ser ON ser.source_id = src.id
		GROUP BY src.id, ser.name, ser.unit, ser.kind
		ORDER BY src.service, src.namespace, src.host, src.instance, src.id, ser.name`)
	if err != nil {
		return nil, fmt.Errorf("read metric sources: %w", err)
	}
	defer rows.Close()

	var out []query.MetricSource
	var current int64
	for rows.Next() {
		var id, last int64
		var src protocol.SourceID
		var m query.MetricInfo
		if err := rows.Scan(&id, &src.Service, &src.Namespace, &src.Instance, &src.Host,
			&m.Name, &m.Unit, &m.Kind, &m.Series, &last); err != nil {
			return nil, fmt.Errorf("read metric sources: %w", err)
		}
		m.LastSeen = timeOf(last)
		if len(out) == 0 || id != current {
			out = append(out, query.MetricSource{SourceID: src})
			current = id
		}
		at := &out[len(out)-1]
		at.Metrics = append(at.Metrics, m)
		if m.LastSeen.After(at.LastSeen) {
			at.LastSeen = m.LastSeen
		}
	}
	return out, rows.Err()
}

type seriesRow struct {
	id     int64
	series query.Series
	bounds []float64
	growth growth
}

// Series sums up each series q selects over its window.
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
	rows, err := s.db.QueryContext(ctx, `
		SELECT ser.id, src.service, src.namespace, src.instance, src.host,
			ser.scope, ser.unit, ser.kind, ser.temporality, ser.monotonic, ser.labels, ser.bounds
		FROM metric_series ser JOIN metric_sources src ON src.id = ser.source_id
		WHERE ser.name = ?1 AND (?2 = '' OR src.service = ?2 OR (src.service = '' AND src.host = ?2))
		ORDER BY src.service, src.namespace, src.host, src.instance, ser.labels, ser.id`, q.Metric, q.Source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*seriesRow
	for rows.Next() {
		r := &seriesRow{series: query.Series{Metric: q.Metric}}
		m := &r.series
		var labels, bounds string
		if err := rows.Scan(&r.id, &m.Source.Service, &m.Source.Namespace, &m.Source.Instance, &m.Source.Host,
			&m.Scope, &m.Unit, &m.Kind, &m.Temporality, &m.Monotonic, &labels, &bounds); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(labels), &m.Labels); err != nil {
			return nil, fmt.Errorf("labels of series %d: %w", r.id, err)
		}
		if bounds != "" {
			if err := json.Unmarshal([]byte(bounds), &r.bounds); err != nil {
				return nil, fmt.Errorf("bounds of series %d: %w", r.id, err)
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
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
	if err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM metric_points WHERE series_id = ? AND at_ms < ?)`, r.id, since,
	).Scan(&g.seenBefore); err != nil {
		return false, err
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT at_ms, start_ms, value, count, buckets FROM metric_points
		WHERE series_id = ? AND at_ms >= ? ORDER BY at_ms`, r.id, since)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var raw sql.RawBytes
	for rows.Next() {
		var p reading
		var count sql.NullInt64
		if err := rows.Scan(&p.at, &p.start, &p.value, &count, &raw); err != nil {
			return false, err
		}
		p.count = uint64(count.Int64)
		if p.buckets, err = unpackBuckets(raw); err != nil {
			return false, err
		}
		g.add(p)
	}
	m.LastSeen = timeOf(g.lastAt)
	return g.points > 0, rows.Err()
}

func (s *Store) readLevel(ctx context.Context, r *seriesRow, since int64) (bool, error) {
	var at sql.NullInt64
	var least, most, avg sql.NullFloat64
	if err := s.db.QueryRowContext(ctx, `
		SELECT MAX(at_ms), MIN(value), MAX(value), AVG(value) FROM metric_points
		WHERE series_id = ? AND at_ms >= ?`, r.id, since).Scan(&at, &least, &most, &avg); err != nil {
		return false, err
	}
	if !at.Valid {
		return false, nil
	}
	level := &query.Level{Min: least.Float64, Max: most.Float64, Avg: avg.Float64}
	if err := s.db.QueryRowContext(ctx,
		`SELECT value FROM metric_points WHERE series_id = ? AND at_ms = ?`, r.id, at.Int64).Scan(&level.Last); err != nil {
		return false, err
	}
	r.series.Level, r.series.LastSeen = level, timeOf(at.Int64)
	return true, nil
}

// reading is one stored point of a sum or histogram.
type reading struct {
	at, start int64
	value     sql.NullFloat64
	count     uint64
	buckets   []uint64
}

// growth works out how much a sum or histogram grew over a window.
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

// below reports whether a counter went backwards from prev to p.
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
