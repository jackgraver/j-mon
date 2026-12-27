-- Where each host was last pulled from, which is where its logs are. host_id
-- has no foreign key because the target is known as soon as the agent names
-- itself, before its first sample is stored.
CREATE TABLE IF NOT EXISTS host_targets (
	host_id TEXT    PRIMARY KEY,
	target  TEXT    NOT NULL UNIQUE,
	seen_ms INTEGER NOT NULL
) WITHOUT ROWID;
