-- What each host's logs said when last read, for the problem rules: a
-- logcheck.Snapshot. The lines themselves are not kept.
CREATE TABLE IF NOT EXISTS log_checks (
	host_id TEXT    PRIMARY KEY,
	at_ms   INTEGER NOT NULL,
	data    BLOB    NOT NULL
) WITHOUT ROWID;
