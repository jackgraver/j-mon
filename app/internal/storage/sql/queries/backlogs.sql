-- Also when seq is lower than before: numbers go back when a server is restored
-- from a snapshot, and only the last connection knows which are in use.
-- name: SaveBacklogPosition :exec
INSERT OR REPLACE INTO backlog_positions (backlog, seq, at_ms, updated_ms) VALUES (?, ?, ?, ?);

-- name: BacklogPosition :one
SELECT seq, at_ms FROM backlog_positions WHERE backlog = ?;
