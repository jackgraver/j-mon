-- name: SaveLogCheck :exec
INSERT OR REPLACE INTO log_checks (host_id, at_ms, data) VALUES (?, ?, ?);

-- name: LogCheck :one
SELECT data FROM log_checks WHERE host_id = ?;

-- name: PruneLogChecks :exec
DELETE FROM log_checks WHERE at_ms < ?;
