-- name: InsertAgentSample :exec
INSERT INTO agent_samples (
	sample_id, backlog_bytes, backlog_limit_bytes, oldest_ms,
	samples_lost, files_thinned, files_dropped, files_damaged, cpu_secs, mem_bytes
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: ListAgentSamples :many
SELECT * FROM agent_samples WHERE sample_id IN (sqlc.slice(sample_ids));

-- The newest sample that had arrived by then. Samples arrive about in order, so
-- this only reads those that arrived since.
-- name: NewestReceivedBefore :one
SELECT at_ms FROM samples
WHERE host_id = ? AND received_ms < ?
ORDER BY at_ms DESC LIMIT 1;

-- name: ListAgentCounts :many
SELECT samples.at_ms, samples_lost, files_thinned, files_dropped, files_damaged
FROM samples JOIN agent_samples ON agent_samples.sample_id = samples.id
WHERE samples.host_id = ? AND samples.at_ms >= ?
ORDER BY samples.at_ms;
