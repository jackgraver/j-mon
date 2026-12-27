package storage

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/storage/db"
)

// Caps on how many series are kept, so a label with unbounded values (a user
// id, a raw URL) can't grow the database without limit. Once at a cap,
// existing series go on being stored and new ones are refused, until
// retention sweeps out series that have gone quiet.
const (
	MaxSeriesPerSource = 2_000
	MaxSeries          = 50_000
)

type SeriesResult struct {
	Accepted  int
	Duplicate int
	Rejected  protocol.Rejections
}

// SaveSeries stores app metrics in one transaction. Points that would need a
// series past a cap are refused; the rest are stored.
func (s *Store) SaveSeries(ctx context.Context, series []protocol.Series) (SeriesResult, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SeriesResult{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback()

	w := seriesWriter{
		q: s.q.WithTx(tx), total: -1,
		sources: map[protocol.SourceID]int64{}, perSource: map[int64]int64{},
	}
	for i := range series {
		if err := w.save(ctx, &series[i]); err != nil {
			return SeriesResult{}, fmt.Errorf("save metric %q: %w", series[i].Name, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return SeriesResult{}, fmt.Errorf("commit: %w", err)
	}
	return w.result, nil
}

type seriesWriter struct {
	q      *db.Queries
	result SeriesResult

	sources map[protocol.SourceID]int64
	// Counts are read only once a series has to be created, which in steady
	// state is never.
	perSource map[int64]int64
	total     int64
}

func (w *seriesWriter) save(ctx context.Context, series *protocol.Series) error {
	id, refusal, err := w.seriesID(ctx, &series.SeriesKey)
	if err != nil {
		return err
	}
	if refusal != "" {
		w.result.Rejected.Add(refusal, len(series.Points))
		return nil
	}
	for _, p := range series.Points {
		var start int64
		if !p.Start.IsZero() {
			start = msOf(p.Start)
		}
		point := db.InsertMetricPointParams{SeriesID: id, AtMs: msOf(p.At), StartMs: start, Value: p.Value}
		if series.Kind == protocol.KindHistogram {
			count := int64(p.Count)
			point.Count, point.Buckets = &count, packBuckets(p.Buckets)
		}
		added, err := w.q.InsertMetricPoint(ctx, point)
		if err != nil {
			return err
		}
		if added == 0 {
			w.result.Duplicate++
		} else {
			w.result.Accepted++
		}
	}
	return nil
}

// seriesID finds a series or creates it. A non-empty refusal says which cap
// stood in the way.
func (w *seriesWriter) seriesID(ctx context.Context, k *protocol.SeriesKey) (id int64, refusal string, err error) {
	source, known := w.sources[k.Source]
	if !known {
		source, err = w.q.FindMetricSource(ctx, db.FindMetricSourceParams(k.Source))
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, "", err
		}
		if known = err == nil; known {
			w.sources[k.Source] = source
		}
	}
	if known {
		id, err := w.q.FindMetricSeries(ctx, db.FindMetricSeriesParams{
			SourceID: source, Name: k.Name, Labels: k.Labels, Scope: k.Scope, Unit: k.Unit,
			Kind: k.Kind, Temporality: k.Temporality, Monotonic: k.Monotonic, Bounds: k.Bounds,
		})
		if !errors.Is(err, sql.ErrNoRows) {
			return id, "", err
		}
	}

	if w.total < 0 {
		if w.total, err = w.q.CountMetricSeries(ctx); err != nil {
			return 0, "", err
		}
	}
	if w.total >= MaxSeries {
		return 0, fmt.Sprintf("the collector is at its limit of %d series", MaxSeries), nil
	}
	if !known {
		if source, err = w.q.InsertMetricSource(ctx, db.InsertMetricSourceParams(k.Source)); err != nil {
			return 0, "", err
		}
		w.sources[k.Source] = source
	}
	held, counted := w.perSource[source]
	if !counted {
		if held, err = w.q.CountMetricSeriesOf(ctx, source); err != nil {
			return 0, "", err
		}
		w.perSource[source] = held
	}
	if held >= MaxSeriesPerSource {
		return 0, fmt.Sprintf("their source is at its limit of %d series; "+
			"look for a label with unbounded values", MaxSeriesPerSource), nil
	}

	id, err = w.q.InsertMetricSeries(ctx, db.InsertMetricSeriesParams{
		SourceID: source, Name: k.Name, Labels: k.Labels, Scope: k.Scope, Unit: k.Unit,
		Kind: k.Kind, Temporality: k.Temporality, Monotonic: k.Monotonic, Bounds: k.Bounds,
	})
	if err != nil {
		return 0, "", err
	}
	w.perSource[source]++
	w.total++
	return id, "", nil
}

func packBuckets(counts []uint64) []byte {
	out := make([]byte, 0, len(counts)*2)
	for _, n := range counts {
		out = binary.AppendUvarint(out, n)
	}
	return out
}

func unpackBuckets(raw []byte) ([]uint64, error) {
	var out []uint64
	for len(raw) > 0 {
		v, n := binary.Uvarint(raw)
		if n <= 0 {
			return nil, errors.New("stored histogram is corrupt")
		}
		out = append(out, v)
		raw = raw[n:]
	}
	return out, nil
}

// pruneBatch is how many series one delete covers. Each batch is its own
// transaction, so a long sweep lets ingest in between them.
const pruneBatch = 200

// pruneSeries deletes points taken before cutoff, then any series and source
// left empty, which is what frees room under the caps. It returns the number
// of points deleted.
func (s *Store) pruneSeries(ctx context.Context, cutoff time.Time) (int64, error) {
	last, err := s.q.LastMetricSeriesID(ctx)
	if err != nil {
		return 0, fmt.Errorf("prune app metrics: %w", err)
	}
	var removed int64
	for from := int64(0); from <= last; from += pruneBatch {
		n, err := s.q.PruneMetricPoints(ctx, db.PruneMetricPointsParams{
			FromID: from, UntilID: from + pruneBatch, CutoffMs: msOf(cutoff),
		})
		if err != nil {
			return removed, fmt.Errorf("prune app metrics: %w", err)
		}
		removed += n
	}
	if err := s.q.DropEmptyMetricSeries(ctx); err != nil {
		return removed, fmt.Errorf("prune app metrics: %w", err)
	}
	if err := s.q.DropEmptyMetricSources(ctx); err != nil {
		return removed, fmt.Errorf("prune app metrics: %w", err)
	}
	return removed, nil
}
