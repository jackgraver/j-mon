-- name: FindMetricSource :one
SELECT id FROM metric_sources WHERE service = ? AND namespace = ? AND instance = ? AND host = ?;

-- name: InsertMetricSource :execlastid
INSERT INTO metric_sources (service, namespace, instance, host) VALUES (?, ?, ?, ?);

-- name: FindMetricSeries :one
SELECT id FROM metric_series
WHERE source_id = ? AND name = ? AND labels = ? AND scope = ? AND unit = ?
	AND kind = ? AND temporality = ? AND monotonic = ? AND bounds = ?;

-- name: InsertMetricSeries :execlastid
INSERT INTO metric_series (source_id, name, labels, scope, unit, kind, temporality, monotonic, bounds)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: CountMetricSeries :one
SELECT COUNT(*) FROM metric_series;

-- name: CountMetricSeriesOf :one
SELECT COUNT(*) FROM metric_series WHERE source_id = ?;

-- Dropping a point already held is what lets a sender retry safely.
-- name: InsertMetricPoint :execrows
INSERT INTO metric_points (series_id, at_ms, start_ms, value, count, buckets)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(series_id, at_ms) DO NOTHING;

-- name: LastMetricSeriesID :one
SELECT CAST(COALESCE(MAX(id), 0) AS INTEGER) FROM metric_series;

-- name: PruneMetricPoints :execrows
DELETE FROM metric_points
WHERE series_id IN (SELECT id FROM metric_series WHERE id >= sqlc.arg(from_id) AND id < sqlc.arg(until_id))
	AND at_ms < sqlc.arg(cutoff_ms);

-- name: DropEmptyMetricSeries :exec
DELETE FROM metric_series WHERE NOT EXISTS (SELECT 1 FROM metric_points WHERE series_id = metric_series.id);

-- name: DropEmptyMetricSources :exec
DELETE FROM metric_sources WHERE NOT EXISTS (SELECT 1 FROM metric_series WHERE source_id = metric_sources.id);

-- name: ListMetrics :many
SELECT sqlc.embed(src), ser.name, ser.unit, ser.kind, COUNT(*) AS series,
	CAST(COALESCE(MAX((SELECT MAX(at_ms) FROM metric_points WHERE series_id = ser.id)), 0) AS INTEGER) AS last_ms
FROM metric_sources src JOIN metric_series ser ON ser.source_id = src.id
GROUP BY src.id, ser.name, ser.unit, ser.kind
ORDER BY src.service, src.namespace, src.host, src.instance, src.id, ser.name;

-- An empty source selects every source. One without a service name goes by
-- its host.
-- name: ListMetricSeries :many
SELECT sqlc.embed(ser), sqlc.embed(src)
FROM metric_series ser JOIN metric_sources src ON src.id = ser.source_id
WHERE ser.name = sqlc.arg(name)
	AND (CAST(sqlc.arg(source) AS TEXT) = '' OR src.service = sqlc.arg(source) OR (src.service = '' AND src.host = sqlc.arg(source)))
ORDER BY src.service, src.namespace, src.host, src.instance, ser.labels, ser.id;

-- name: HasMetricPointsBefore :one
SELECT EXISTS (SELECT 1 FROM metric_points WHERE series_id = ? AND at_ms < ?);

-- name: ListMetricPoints :many
SELECT * FROM metric_points WHERE series_id = ? AND at_ms >= ? ORDER BY at_ms;

-- A last_ms of zero means there are no points.
-- name: MetricLevel :one
SELECT CAST(COALESCE(MAX(at_ms), 0) AS INTEGER) AS last_ms,
	CAST(COALESCE(MIN(value), 0) AS REAL) AS min,
	CAST(COALESCE(MAX(value), 0) AS REAL) AS max,
	CAST(COALESCE(AVG(value), 0) AS REAL) AS avg
FROM metric_points WHERE series_id = ? AND at_ms >= ?;

-- name: MetricValueAt :one
SELECT value FROM metric_points WHERE series_id = ? AND at_ms = ?;
