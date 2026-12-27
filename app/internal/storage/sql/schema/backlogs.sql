-- The last sample saved from each agent's backlog, by the backlog's own id.
-- Written in the transaction that saves the sample, so that it never claims
-- one that isn't here: the agent deletes what it covers.
CREATE TABLE IF NOT EXISTS backlog_positions (
	backlog    TEXT    PRIMARY KEY,
	seq        INTEGER NOT NULL,
	at_ms      INTEGER NOT NULL,
	updated_ms INTEGER NOT NULL
) WITHOUT ROWID;
