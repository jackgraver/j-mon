-- The schema as it was before services, with a sample in it.
CREATE TABLE IF NOT EXISTS hosts (
	id            TEXT PRIMARY KEY,
	hostname      TEXT    NOT NULL DEFAULT '',
	os            TEXT    NOT NULL DEFAULT '',
	kernel        TEXT    NOT NULL DEFAULT '',
	cores         INTEGER NOT NULL DEFAULT 0,
	agent_version TEXT    NOT NULL DEFAULT '',
	first_seen_ms INTEGER NOT NULL,
	last_seen_ms  INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS samples (
	id                  INTEGER PRIMARY KEY,
	host_id             TEXT    NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
	at_ms               INTEGER NOT NULL,
	received_ms         INTEGER NOT NULL,
	uptime_secs         INTEGER NOT NULL DEFAULT 0,
	elapsed_secs        REAL    NOT NULL DEFAULT 0,

	-- Host-level gauges, not part of the process snapshot: paired with
	-- cpu_iowait they separate "stuck on storage" from "busy", and that
	-- only reads as an answer over time.
	procs_running       INTEGER NOT NULL DEFAULT 0,
	procs_blocked       INTEGER NOT NULL DEFAULT 0,

	-- Cumulative CPU time by state, straight from /proc/stat.
	cpu_user            REAL    NOT NULL DEFAULT 0,
	cpu_nice            REAL    NOT NULL DEFAULT 0,
	cpu_system          REAL    NOT NULL DEFAULT 0,
	cpu_idle            REAL    NOT NULL DEFAULT 0,
	cpu_iowait          REAL    NOT NULL DEFAULT 0,
	cpu_irq             REAL    NOT NULL DEFAULT 0,
	cpu_softirq         REAL    NOT NULL DEFAULT 0,
	cpu_steal           REAL    NOT NULL DEFAULT 0,

	load1               REAL    NOT NULL DEFAULT 0,
	load5               REAL    NOT NULL DEFAULT 0,
	load15              REAL    NOT NULL DEFAULT 0,

	mem_total_bytes     INTEGER NOT NULL DEFAULT 0,
	mem_used_bytes      INTEGER NOT NULL DEFAULT 0,
	mem_available_bytes INTEGER NOT NULL DEFAULT 0,
	swap_total_bytes    INTEGER NOT NULL DEFAULT 0,
	swap_used_bytes     INTEGER NOT NULL DEFAULT 0
);

-- Serves both duplicate rejection on ingest and the "newest N samples for
-- this host" scan every read does.
CREATE UNIQUE INDEX IF NOT EXISTS samples_host_at ON samples(host_id, at_ms);

CREATE TABLE IF NOT EXISTS filesystems (
	sample_id       INTEGER NOT NULL REFERENCES samples(id) ON DELETE CASCADE,
	mount_point     TEXT    NOT NULL,
	device          TEXT    NOT NULL DEFAULT '',
	fs_type         TEXT    NOT NULL DEFAULT '',
	total_bytes     INTEGER NOT NULL DEFAULT 0,
	used_bytes      INTEGER NOT NULL DEFAULT 0,
	available_bytes INTEGER NOT NULL DEFAULT 0,
	inodes_total    INTEGER NOT NULL DEFAULT 0,
	inodes_used     INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (sample_id, mount_point)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS net_usage (
	sample_id  INTEGER NOT NULL REFERENCES samples(id) ON DELETE CASCADE,
	iface      TEXT    NOT NULL,
	rx_bytes   INTEGER NOT NULL DEFAULT 0,
	tx_bytes   INTEGER NOT NULL DEFAULT 0,
	rx_packets INTEGER NOT NULL DEFAULT 0,
	tx_packets INTEGER NOT NULL DEFAULT 0,
	rx_errors  INTEGER NOT NULL DEFAULT 0,
	tx_errors  INTEGER NOT NULL DEFAULT 0,
	rx_dropped INTEGER NOT NULL DEFAULT 0,
	tx_dropped INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (sample_id, iface)
) WITHOUT ROWID;

-- Process data is kept as a snapshot: one row per host, replaced on each
-- report, rather than a row per sample. A busy host has 500+ processes and
-- high-cardinality command strings; storing every interval would dominate
-- the database to answer a question ("what is eating this box?") that is
-- almost always about right now. Widening this to full history later is an
-- added table, not a reshape of these.
CREATE TABLE IF NOT EXISTS host_processes (
	host_id  TEXT    PRIMARY KEY REFERENCES hosts(id) ON DELETE CASCADE,
	at_ms    INTEGER NOT NULL,
	total    INTEGER NOT NULL DEFAULT 0,
	threads  INTEGER NOT NULL DEFAULT 0,
	running  INTEGER NOT NULL DEFAULT 0,
	sleeping INTEGER NOT NULL DEFAULT 0,
	blocked  INTEGER NOT NULL DEFAULT 0,
	zombie   INTEGER NOT NULL DEFAULT 0,
	stopped  INTEGER NOT NULL DEFAULT 0
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS host_process_top (
	host_id       TEXT    NOT NULL REFERENCES host_processes(host_id) ON DELETE CASCADE,
	idx           INTEGER NOT NULL,
	pid           INTEGER NOT NULL,
	ppid          INTEGER NOT NULL DEFAULT 0,
	name          TEXT    NOT NULL DEFAULT '',
	command       TEXT    NOT NULL DEFAULT '',
	state         TEXT    NOT NULL DEFAULT '',
	uid           INTEGER NOT NULL DEFAULT 0,
	-- NULL when the uid could not be resolved to a name.
	user          TEXT,
	threads       INTEGER NOT NULL DEFAULT 0,
	-- A share of one CPU: legitimately exceeds 100 on a multi-core box.
	cpu_pct       REAL    NOT NULL DEFAULT 0,
	rss_bytes     INTEGER NOT NULL DEFAULT 0,
	virtual_bytes INTEGER NOT NULL DEFAULT 0,
	mem_pct       REAL    NOT NULL DEFAULT 0,
	-- NULL means "not measured" (ptrace denied), never zero.
	io_read_per_sec  REAL,
	io_write_per_sec REAL,
	PRIMARY KEY (host_id, idx)
) WITHOUT ROWID;
INSERT INTO hosts (id, hostname, cores, first_seen_ms, last_seen_ms) VALUES ('web-01', 'web-01.example.com', 4, 1794650400000, 1794650410000);
INSERT INTO samples (id, host_id, at_ms, received_ms, uptime_secs, cpu_user, cpu_idle, mem_total_bytes, mem_used_bytes)
VALUES (1, 'web-01', 1794650400000, 1794650400000, 1000, 100, 900, 1000, 250),
       (2, 'web-01', 1794650410000, 1794650410000, 1010, 110, 930, 1000, 500);
INSERT INTO net_usage (sample_id, iface, rx_bytes) VALUES (1, 'eth0', 1000), (2, 'eth0', 2000);
PRAGMA user_version = 4;
