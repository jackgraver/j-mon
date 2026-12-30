-- name: SaveHostTarget :exec
INSERT OR REPLACE INTO host_targets (host_id, target, seen_ms) VALUES (?, ?, ?);

-- name: ListHostTargets :many
SELECT host_id, target FROM host_targets ORDER BY target;
