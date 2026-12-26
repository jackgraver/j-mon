package storage

import (
	"context"
	"fmt"
	"time"
)

// hostTargetsSchema is applied with schema, so a database from before it
// gains the table on the next Open. host_id has no foreign key because the
// target is known as soon as the agent names itself, before its first sample
// is stored.
const hostTargetsSchema = `
-- Where each host was last pulled from, which is where its logs are.
CREATE TABLE IF NOT EXISTS host_targets (
	host_id TEXT    PRIMARY KEY,
	target  TEXT    NOT NULL UNIQUE,
	seen_ms INTEGER NOT NULL
) WITHOUT ROWID;
`

// SaveHostTarget records that the agent at target (an ssh destination, or
// "local") is hostID. A target answers for one host, so a host that used to
// be there is forgotten.
func (s *Store) SaveHostTarget(ctx context.Context, hostID, target string, at time.Time) error {
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO host_targets (host_id, target, seen_ms) VALUES (?, ?, ?)`,
		hostID, target, msOf(at)); err != nil {
		return fmt.Errorf("record where %q was pulled from: %w", hostID, err)
	}
	return nil
}
