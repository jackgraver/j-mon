package storage

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"j-mon/internal/protocol"
)

// Caps on how many series are kept, so a label with unbounded values (a user
// id, a raw URL) can't grow the database without limit. Once at a cap,
// existing series go on being stored and new ones are refused, until
// retention sweeps out series that have gone quiet.
const (
	MaxSeriesPerSource = 2_000
	MaxSeries          = 50_000
)

// seriesSchema holds app metrics, beside the fixed host tables.
//
// metric_points is clustered by series, so reading a time range of one
// series is a single seek and a scan. Expiry therefore goes series by series
// (see pruneSeries) rather than paying for a second index on at_ms.
const seriesSchema = `
CREATE TABLE IF NOT EXISTS metric_sources (
	id        INTEGER PRIMARY KEY,
	service   TEXT NOT NULL,
	namespace TEXT NOT NULL,
	instance  TEXT NOT NULL,
	host      TEXT NOT NULL,
	UNIQUE (service, namespace, instance, host)
);

CREATE TABLE IF NOT EXISTS metric_series (
	id          INTEGER PRIMARY KEY,
	source_id   INTEGER NOT NULL REFERENCES metric_sources(id) ON DELETE CASCADE,
	name        TEXT    NOT NULL,
	scope       TEXT    NOT NULL,
	unit        TEXT    NOT NULL,
	kind        TEXT    NOT NULL,
	temporality TEXT    NOT NULL,
	monotonic   INTEGER NOT NULL,
	-- A JSON object of strings with sorted keys.
	labels      TEXT    NOT NULL,
	-- A JSON array of histogram bucket bounds, or ''. Part of the identity
	-- because counts in different buckets can't be subtracted.
	bounds      TEXT    NOT NULL,
	UNIQUE (source_id, name, labels, scope, unit, kind, temporality, monotonic, bounds)
);

CREATE INDEX IF NOT EXISTS metric_series_name ON metric_series(name);

CREATE TABLE IF NOT EXISTS metric_points (
	series_id INTEGER NOT NULL REFERENCES metric_series(id) ON DELETE CASCADE,
	at_ms     INTEGER NOT NULL,
	-- When a sum or histogram began counting; 0 when the sender didn't say.
	start_ms  INTEGER NOT NULL,
	-- As sent, never a rate. A histogram's is its sum, NULL if it had none.
	value     REAL,
	-- NULL except for histograms. Buckets are uvarints, one per bucket.
	count     INTEGER,
	buckets   BLOB,
	PRIMARY KEY (series_id, at_ms)
) WITHOUT ROWID;
`

const (
	sourceSelect = `SELECT id FROM metric_sources WHERE service = ? AND namespace = ? AND instance = ? AND host = ?`
	sourceInsert = `INSERT INTO metric_sources (service, namespace, instance, host) VALUES (?, ?, ?, ?)`

	seriesSelect = `
SELECT id FROM metric_series
WHERE source_id = ? AND name = ? AND labels = ? AND scope = ? AND unit = ?
	AND kind = ? AND temporality = ? AND monotonic = ? AND bounds = ?`
	seriesInsert = `
INSERT INTO metric_series (source_id, name, labels, scope, unit, kind, temporality, monotonic, bounds)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`

	// Dropping a point already held is what lets a sender retry safely.
	pointInsert = `
INSERT INTO metric_points (series_id, at_ms, start_ms, value, count, buckets)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(series_id, at_ms) DO NOTHING`
)

// SeriesResult says what became of the points given to SaveSeries.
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

	w, err := newSeriesWriter(ctx, tx)
	if err != nil {
		return SeriesResult{}, err
	}
	defer w.stmts.close()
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
	tx     *sql.Tx
	stmts  *stmtSet
	result SeriesResult

	sources map[protocol.SourceID]int64
	// Counts are read only once a series has to be created, which in steady
	// state is never.
	perSource map[int64]int
	total     int
}

func newSeriesWriter(ctx context.Context, tx *sql.Tx) (*seriesWriter, error) {
	stmts, err := prepareAll(ctx, tx, seriesSelect, pointInsert)
	if err != nil {
		return nil, err
	}
	return &seriesWriter{
		tx: tx, stmts: stmts, total: -1,
		sources: map[protocol.SourceID]int64{}, perSource: map[int64]int{},
	}, nil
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
		var value, count, buckets any
		if p.Value != nil {
			value = *p.Value
		}
		if series.Kind == protocol.KindHistogram {
			count, buckets = int64(p.Count), packBuckets(p.Buckets)
		}
		res, err := w.stmts.s[1].ExecContext(ctx, id, msOf(p.At), start, value, count, buckets)
		if err != nil {
			return err
		}
		added, err := res.RowsAffected()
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
		err := w.tx.QueryRowContext(ctx, sourceSelect,
			k.Source.Service, k.Source.Namespace, k.Source.Instance, k.Source.Host).Scan(&source)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, "", err
		}
		if known = err == nil; known {
			w.sources[k.Source] = source
		}
	}
	args := func() []any {
		return []any{source, k.Name, k.Labels, k.Scope, k.Unit, k.Kind, k.Temporality, k.Monotonic, k.Bounds}
	}
	if known {
		err := w.stmts.s[0].QueryRowContext(ctx, args()...).Scan(&id)
		if !errors.Is(err, sql.ErrNoRows) {
			return id, "", err
		}
	}

	if w.total < 0 {
		if err := w.tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM metric_series`).Scan(&w.total); err != nil {
			return 0, "", err
		}
	}
	if w.total >= MaxSeries {
		return 0, fmt.Sprintf("the collector is at its limit of %d series", MaxSeries), nil
	}
	if !known {
		res, err := w.tx.ExecContext(ctx, sourceInsert,
			k.Source.Service, k.Source.Namespace, k.Source.Instance, k.Source.Host)
		if err != nil {
			return 0, "", err
		}
		if source, err = res.LastInsertId(); err != nil {
			return 0, "", err
		}
		w.sources[k.Source] = source
	}
	held, counted := w.perSource[source]
	if !counted {
		if err := w.tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM metric_series WHERE source_id = ?`, source).Scan(&held); err != nil {
			return 0, "", err
		}
		w.perSource[source] = held
	}
	if held >= MaxSeriesPerSource {
		return 0, fmt.Sprintf("their source is at its limit of %d series; "+
			"look for a label with unbounded values", MaxSeriesPerSource), nil
	}

	res, err := w.tx.ExecContext(ctx, seriesInsert, args()...)
	if err != nil {
		return 0, "", err
	}
	w.perSource[source]++
	w.total++
	id, err = res.LastInsertId()
	return id, "", err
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
	var last sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(id) FROM metric_series`).Scan(&last); err != nil {
		return 0, fmt.Errorf("prune app metrics: %w", err)
	}
	var removed int64
	for from := int64(0); from <= last.Int64; from += pruneBatch {
		res, err := s.db.ExecContext(ctx, `
			DELETE FROM metric_points
			WHERE series_id IN (SELECT id FROM metric_series WHERE id >= ? AND id < ?) AND at_ms < ?`,
			from, from+pruneBatch, msOf(cutoff))
		if err != nil {
			return removed, fmt.Errorf("prune app metrics: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return removed, fmt.Errorf("prune app metrics: %w", err)
		}
		removed += n
	}
	for _, q := range []string{
		`DELETE FROM metric_series WHERE NOT EXISTS (SELECT 1 FROM metric_points WHERE series_id = metric_series.id)`,
		`DELETE FROM metric_sources WHERE NOT EXISTS (SELECT 1 FROM metric_series WHERE source_id = metric_sources.id)`,
	} {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			return removed, fmt.Errorf("prune app metrics: %w", err)
		}
	}
	return removed, nil
}
