-- App metrics, beside the fixed host tables.
--
-- metric_points is clustered by series, so reading a time range of one
-- series is a single seek and a scan. Expiry therefore goes series by series
-- (see pruneSeries) rather than paying for a second index on at_ms.

CREATE TABLE IF NOT EXISTS metric_sources (
	id        INTEGER PRIMARY KEY,
	service   TEXT NOT NULL,
	namespace TEXT NOT NULL,
	instance  TEXT NOT NULL,
	host      TEXT NOT NULL,
	UNIQUE (service, namespace, instance, host)
);

CREATE TABLE IF NOT EXISTS metric_series (
	id          INTEGER PRIMARY KEY,
	source_id   INTEGER NOT NULL REFERENCES metric_sources(id) ON DELETE CASCADE,
	name        TEXT    NOT NULL,
	scope       TEXT    NOT NULL,
	unit        TEXT    NOT NULL,
	kind        TEXT    NOT NULL,
	temporality TEXT    NOT NULL,
	monotonic   INTEGER NOT NULL,
	-- A JSON object of strings with sorted keys.
	labels      TEXT    NOT NULL,
	-- A JSON array of histogram bucket bounds, or ''. Part of the identity
	-- because counts in different buckets can't be subtracted.
	bounds      TEXT    NOT NULL,
	UNIQUE (source_id, name, labels, scope, unit, kind, temporality, monotonic, bounds)
);

CREATE INDEX IF NOT EXISTS metric_series_name ON metric_series(name);

CREATE TABLE IF NOT EXISTS metric_points (
	series_id INTEGER NOT NULL REFERENCES metric_series(id) ON DELETE CASCADE,
	at_ms     INTEGER NOT NULL,
	-- When a sum or histogram began counting; 0 when the sender didn't say.
	start_ms  INTEGER NOT NULL,
	-- As sent, never a rate. A histogram's is its sum, NULL if it had none.
	value     REAL,
	-- NULL except for histograms. Buckets are uvarints, one per bucket.
	count     INTEGER,
	buckets   BLOB,
	PRIMARY KEY (series_id, at_ms)
) WITHOUT ROWID;
