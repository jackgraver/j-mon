-- An upsert, so that a pull whose first write failed is still recorded by a
-- later one.
-- name: SavePull :exec
INSERT INTO pulls (id, target, host_id, live, started_ms, updated_ms, caught_up_ms, ended_ms, result,
                   accepted, duplicate, rejected, received_bytes, wait_ms, save_ms, error, agent_version)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
	host_id        = excluded.host_id,
	updated_ms     = excluded.updated_ms,
	caught_up_ms   = excluded.caught_up_ms,
	ended_ms       = excluded.ended_ms,
	result         = excluded.result,
	accepted       = excluded.accepted,
	duplicate      = excluded.duplicate,
	rejected       = excluded.rejected,
	received_bytes = excluded.received_bytes,
	wait_ms        = excluded.wait_ms,
	save_ms        = excluded.save_ms,
	error          = excluded.error,
	agent_version  = excluded.agent_version;

-- name: ListPulls :many
SELECT * FROM pulls
WHERE CAST(sqlc.arg(server) AS TEXT) = '' OR target = sqlc.arg(server) OR host_id = sqlc.arg(server)
ORDER BY started_ms DESC, id
LIMIT sqlc.arg(max_rows);

-- By the last update, so that a connection open for longer than the retention
-- keeps its row.
-- name: PrunePulls :exec
DELETE FROM pulls WHERE updated_ms < ?;
