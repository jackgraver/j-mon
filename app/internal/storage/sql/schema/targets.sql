-- host_id has no foreign key: a target is recorded before it has ever
-- answered.
CREATE TABLE IF NOT EXISTS pull_targets (
	target          TEXT PRIMARY KEY,
	host_id         TEXT    NOT NULL DEFAULT '',
	last_attempt_ms INTEGER,
	last_success_ms INTEGER,
	last_error      TEXT    NOT NULL DEFAULT '',
	last_error_ms   INTEGER,
	failures        INTEGER NOT NULL DEFAULT 0,
	-- The agent's spool sequence number as of last_success_ms.
	cursor          INTEGER NOT NULL DEFAULT 0,
	gap_from_ms     INTEGER,
	gap_until_ms    INTEGER
) WITHOUT ROWID;
