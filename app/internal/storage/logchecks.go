package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"j-mon/internal/logs/logcheck"
	"j-mon/internal/storage/db"
)

// SaveLogCheck replaces what a host's logs said before.
func (s *Store) SaveLogCheck(ctx context.Context, hostID string, check *logcheck.Snapshot) error {
	data, err := check.MarshalBinary()
	if err == nil {
		err = s.q.SaveLogCheck(ctx, db.SaveLogCheckParams{HostID: hostID, AtMs: msOf(check.At), Data: data})
	}
	if err != nil {
		return fmt.Errorf("save what the logs of %s said: %w", hostID, err)
	}
	return nil
}

// LogCheck returns what a host's logs said when last read, or nil if they never
// were.
func (s *Store) LogCheck(ctx context.Context, hostID string) (*logcheck.Snapshot, error) {
	data, err := s.q.LogCheck(ctx, hostID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read what the logs of %s said: %w", hostID, err)
	}
	check := &logcheck.Snapshot{}
	if check.UnmarshalBinary(data) != nil {
		// Another version's, or damaged: reading the logs again replaces it.
		return nil, nil
	}
	return check, nil
}
