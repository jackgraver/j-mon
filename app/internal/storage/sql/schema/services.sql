-- service_samples is keyed by time rather than by sample id so that one
-- service's history is one range of the primary key.

-- One row per container (not per name: a recreated one is a new row) or
-- systemd unit.
CREATE TABLE IF NOT EXISTS services (
	id            INTEGER PRIMARY KEY,
	host_id       TEXT    NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
	kind          TEXT    NOT NULL,
	instance      TEXT    NOT NULL,
	name          TEXT    NOT NULL,
	container     TEXT    NOT NULL DEFAULT '',
	project       TEXT    NOT NULL DEFAULT '',
	first_seen_ms INTEGER NOT NULL,
	last_seen_ms  INTEGER NOT NULL,
	UNIQUE (host_id, kind, instance)
);

-- NULL is "not known" in every column.
CREATE TABLE IF NOT EXISTS service_samples (
	service_id      INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	at_ms           INTEGER NOT NULL,
	state           TEXT,
	started_ms      INTEGER,
	finished_ms     INTEGER,
	exit_code       INTEGER,
	stopped_by_user INTEGER NOT NULL DEFAULT 0,
	cpu_secs        REAL,
	mem_bytes       INTEGER,
	mem_limit_bytes INTEGER,
	restarts        INTEGER,
	oom_kills       INTEGER,
	PRIMARY KEY (service_id, at_ms)
) WITHOUT ROWID;

-- The newest sample that said what the host was running, which is how an
-- empty list is told from no list.
CREATE TABLE IF NOT EXISTS service_scans (
	host_id TEXT    PRIMARY KEY REFERENCES hosts(id) ON DELETE CASCADE,
	at_ms   INTEGER NOT NULL
) WITHOUT ROWID;
