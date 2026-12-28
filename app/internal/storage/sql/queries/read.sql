-- name: CountHost :one
SELECT COUNT(*) FROM hosts WHERE id = ?;

-- An empty id lists every host.
-- name: ListHosts :many
SELECT hosts.*, COALESCE(host_targets.target, '') AS pulled_from
FROM hosts LEFT JOIN host_targets ON host_targets.host_id = hosts.id
WHERE hosts.id = sqlc.arg(id) OR CAST(sqlc.arg(id) AS TEXT) = ''
ORDER BY hosts.id;

-- name: RecentSamples :many
SELECT * FROM samples WHERE host_id = ? ORDER BY at_ms DESC LIMIT ?;

-- name: CountSamples :one
SELECT COUNT(*) AS count, CAST(COALESCE(MIN(at_ms), 0) AS INTEGER) AS oldest_ms
FROM samples WHERE host_id = ?;

-- name: ListFilesystems :many
SELECT * FROM filesystems WHERE sample_id IN (sqlc.slice(sample_ids)) ORDER BY mount_point;

-- name: ListNetUsage :many
SELECT * FROM net_usage WHERE sample_id IN (sqlc.slice(sample_ids)) ORDER BY iface;

-- name: GetProcesses :one
SELECT * FROM host_processes WHERE host_id = ?;

-- name: ListProcessTop :many
SELECT * FROM host_process_top WHERE host_id = ? ORDER BY idx;

-- Reads the newest sample in each slice of a period. It seeks samples_host_at
-- once per slice, so its cost follows the number of points and not the
-- thousands of samples a day between them.
-- name: FilesystemHistory :many
WITH RECURSIVE slice(n) AS (
	SELECT 0 UNION ALL SELECT n + 1 FROM slice WHERE n + 1 < CAST(sqlc.arg(points) AS INTEGER)
), picked AS (
	SELECT (
		SELECT samples.id FROM samples
		WHERE samples.host_id = sqlc.arg(host_id)
		  AND samples.at_ms >  CAST(sqlc.arg(from_ms) AS INTEGER) + slice.n * CAST(sqlc.arg(span_ms) AS INTEGER) / CAST(sqlc.arg(points) AS INTEGER)
		  AND samples.at_ms <= CAST(sqlc.arg(from_ms) AS INTEGER) + (slice.n + 1) * CAST(sqlc.arg(span_ms) AS INTEGER) / CAST(sqlc.arg(points) AS INTEGER)
		ORDER BY samples.at_ms DESC LIMIT 1
	) AS id FROM slice
)
SELECT sqlc.embed(filesystems), samples.at_ms
FROM picked
JOIN samples ON samples.id = picked.id
JOIN filesystems ON filesystems.sample_id = picked.id;
