-- The newest names are kept (Compose renames containers while recreating
-- them), but not over the bare id that stands in for a name when the agent
-- could not read Docker's record.
-- name: UpsertService :one
INSERT INTO services (host_id, kind, instance, name, container, project, first_seen_ms, last_seen_ms)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(host_id, kind, instance) DO UPDATE SET
	name      = CASE WHEN excluded.last_seen_ms >= services.last_seen_ms AND (excluded.container != '' OR services.container = '') THEN excluded.name ELSE services.name END,
	project   = CASE WHEN excluded.last_seen_ms >= services.last_seen_ms AND (excluded.container != '' OR services.container = '') THEN excluded.project ELSE services.project END,
	container = CASE WHEN excluded.last_seen_ms >= services.last_seen_ms AND excluded.container != '' THEN excluded.container ELSE services.container END,
	first_seen_ms = MIN(services.first_seen_ms, excluded.first_seen_ms),
	last_seen_ms  = MAX(services.last_seen_ms, excluded.last_seen_ms)
RETURNING id;

-- name: InsertServiceSample :exec
INSERT INTO service_samples (
	service_id, at_ms, state, started_ms, finished_ms, exit_code, stopped_by_user,
	cpu_secs, mem_bytes, mem_limit_bytes, restarts, oom_kills
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(service_id, at_ms) DO NOTHING;

-- name: UpsertServiceScan :exec
INSERT INTO service_scans (host_id, at_ms) VALUES (?, ?)
ON CONFLICT(host_id) DO UPDATE SET at_ms = MAX(service_scans.at_ms, excluded.at_ms);

-- name: ServiceScan :one
SELECT at_ms FROM service_scans WHERE host_id = ?;

-- name: ListServices :many
SELECT * FROM services WHERE host_id = ? ORDER BY last_seen_ms, id;

-- name: ListServiceSamples :many
SELECT * FROM service_samples
WHERE service_id = sqlc.arg(service_id) AND at_ms >= sqlc.arg(from_ms) AND at_ms <= sqlc.arg(to_ms)
ORDER BY at_ms DESC LIMIT sqlc.arg(max_rows);

-- Naming the services lets each be deleted by a range of the key.
-- name: PruneServiceSamples :exec
DELETE FROM service_samples WHERE service_id IN (SELECT id FROM services) AND at_ms < ?;

-- name: PruneServices :exec
DELETE FROM services WHERE last_seen_ms < ?;

-- name: PruneServiceScans :exec
DELETE FROM service_scans WHERE at_ms < ?;
