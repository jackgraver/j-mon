-- Optional metadata only overwrites what we already have when the agent
-- actually sent a value, so a report that omits, say, the kernel version does
-- not erase the one we know. first_seen/last_seen widen rather than jump,
-- which keeps them correct when an agent flushes a buffer of older samples
-- after an outage.
-- name: UpsertHost :exec
INSERT INTO hosts (id, hostname, os, kernel, cores, agent_version, first_seen_ms, last_seen_ms)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	hostname      = COALESCE(NULLIF(excluded.hostname, ''), hosts.hostname),
	os            = COALESCE(NULLIF(excluded.os, ''), hosts.os),
	kernel        = COALESCE(NULLIF(excluded.kernel, ''), hosts.kernel),
	cores         = COALESCE(NULLIF(excluded.cores, 0), hosts.cores),
	agent_version = COALESCE(NULLIF(excluded.agent_version, ''), hosts.agent_version),
	first_seen_ms = MIN(hosts.first_seen_ms, excluded.first_seen_ms),
	last_seen_ms  = MAX(hosts.last_seen_ms, excluded.last_seen_ms);

-- A sample already held is dropped rather than failing the batch, so an agent
-- can safely retry a flush it is unsure landed. See the idempotency note in
-- package protocol.
-- name: InsertSample :execresult
INSERT INTO samples (
	host_id, at_ms, received_ms, uptime_secs, elapsed_secs,
	procs_running, procs_blocked,
	cpu_user, cpu_nice, cpu_system, cpu_idle, cpu_iowait, cpu_irq, cpu_softirq, cpu_steal,
	load1, load5, load15,
	mem_total_bytes, mem_used_bytes, mem_available_bytes, swap_total_bytes, swap_used_bytes
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(host_id, at_ms) DO NOTHING;

-- name: InsertFilesystem :exec
INSERT INTO filesystems (
	sample_id, mount_point, device, fs_type,
	total_bytes, used_bytes, available_bytes, inodes_total, inodes_used
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(sample_id, mount_point) DO NOTHING;

-- name: InsertNetUsage :exec
INSERT INTO net_usage (
	sample_id, iface, rx_bytes, tx_bytes, rx_packets, tx_packets,
	rx_errors, tx_errors, rx_dropped, tx_dropped
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(sample_id, iface) DO NOTHING;

-- Only a newer snapshot replaces the one held, which it reports as a row
-- affected. The guard matters because an agent flushing a buffer after an
-- outage delivers old samples: without it, a backfill would overwrite a
-- current process list with a stale one.
-- name: UpsertProcesses :execrows
INSERT INTO host_processes (host_id, at_ms, total, threads, running, sleeping, blocked, zombie, stopped)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(host_id) DO UPDATE SET
	at_ms    = excluded.at_ms,
	total    = excluded.total,
	threads  = excluded.threads,
	running  = excluded.running,
	sleeping = excluded.sleeping,
	blocked  = excluded.blocked,
	zombie   = excluded.zombie,
	stopped  = excluded.stopped
WHERE excluded.at_ms > host_processes.at_ms;

-- name: ClearProcessTop :exec
DELETE FROM host_process_top WHERE host_id = ?;

-- name: InsertProcessTop :exec
INSERT INTO host_process_top (
	host_id, idx, pid, ppid, name, command, state, uid, user, threads,
	cpu_pct, rss_bytes, virtual_bytes, mem_pct, io_read_per_sec, io_write_per_sec
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: PruneSamples :execrows
DELETE FROM samples WHERE at_ms < ?;
