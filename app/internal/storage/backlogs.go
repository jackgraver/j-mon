package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/storage/db"
)

// BacklogPosition returns the last sample saved from an agent's backlog, or
// nil if there is none.
func (s *Store) BacklogPosition(ctx context.Context, backlog string) (*protocol.BacklogPosition, error) {
	row, err := s.q.BacklogPosition(ctx, backlog)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read backlog position: %w", err)
	}
	return &protocol.BacklogPosition{Backlog: backlog, Seq: uint64(row.Seq), AtMs: uint64(row.AtMs)}, nil
}

// SaveBacklogPosition is for when there are no samples to save with it. See
// protocol.Report.Position.
func (s *Store) SaveBacklogPosition(ctx context.Context, p *protocol.BacklogPosition, at time.Time) error {
	return saveBacklogPosition(ctx, s.q, p, at)
}

func saveBacklogPosition(ctx context.Context, q *db.Queries, p *protocol.BacklogPosition, at time.Time) error {
	if err := q.SaveBacklogPosition(ctx, db.SaveBacklogPositionParams{
		Backlog: p.Backlog, Seq: int64(p.Seq), AtMs: int64(p.AtMs), UpdatedMs: msOf(at),
	}); err != nil {
		return fmt.Errorf("save backlog position: %w", err)
	}
	return nil
}
