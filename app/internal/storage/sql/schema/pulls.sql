-- One row per connection to an agent, written when it starts and refreshed
-- while it is open. ended_ms stays NULL if the collector died. host_id has no
-- foreign key: a pull is recorded before anything has answered.
CREATE TABLE IF NOT EXISTS pulls (
	id             TEXT    PRIMARY KEY,
	target         TEXT    NOT NULL,
	host_id        TEXT    NOT NULL,
	live           INTEGER NOT NULL,
	started_ms     INTEGER NOT NULL,
	updated_ms     INTEGER NOT NULL,
	caught_up_ms   INTEGER,
	ended_ms       INTEGER,
	result         TEXT    NOT NULL,
	accepted       INTEGER NOT NULL,
	duplicate      INTEGER NOT NULL,
	rejected       INTEGER NOT NULL,
	received_bytes INTEGER NOT NULL,
	wait_ms        INTEGER NOT NULL,
	save_ms        INTEGER NOT NULL,
	error          TEXT    NOT NULL,
	agent_version  TEXT    NOT NULL
) WITHOUT ROWID;

CREATE INDEX IF NOT EXISTS pulls_by_start ON pulls (started_ms);
