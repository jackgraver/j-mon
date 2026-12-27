-- How the agent itself was doing at each sample. A sample from an agent that
-- does not say has no row.
CREATE TABLE IF NOT EXISTS agent_samples (
	sample_id           INTEGER PRIMARY KEY REFERENCES samples(id) ON DELETE CASCADE,
	backlog_bytes       INTEGER NOT NULL,
	backlog_limit_bytes INTEGER NOT NULL,
	oldest_ms           INTEGER,
	samples_lost        INTEGER NOT NULL,
	files_thinned       INTEGER NOT NULL,
	files_dropped       INTEGER NOT NULL,
	files_damaged       INTEGER NOT NULL,
	cpu_secs            REAL,
	mem_bytes           INTEGER
);
