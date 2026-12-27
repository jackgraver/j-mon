package storage

import (
	"context"
	_ "embed"
	"fmt"
	"time"

	"j-mon/internal/query"
	"j-mon/internal/storage/db"
)

// targetsSchema is applied with schema. host_id has no foreign key: a target
// is recorded before it has ever answered.
//
//go:embed sql/schema/targets.sql
var targetsSchema string

// SetTargets makes targets the whole set being pulled into this database,
// keeping what is recorded about those that stay.
func (s *Store) SetTargets(ctx context.Context, targets []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("set pull targets: %w", err)
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)

	stored, err := q.ListTargetNames(ctx)
	if err != nil {
		return fmt.Errorf("set pull targets: %w", err)
	}
	gone := map[string]bool{}
	for _, target := range stored {
		gone[target] = true
	}
	for _, target := range targets {
		delete(gone, target)
		if err := q.AddTarget(ctx, target); err != nil {
			return fmt.Errorf("add pull target %s: %w", target, err)
		}
	}
	for target := range gone {
		if err := q.RemoveTarget(ctx, target); err != nil {
			return fmt.Errorf("remove pull target %s: %w", target, err)
		}
	}
	return tx.Commit()
}

func (s *Store) PullStarted(ctx context.Context, target string, at time.Time) error {
	return recordPull(s.q.PullStarted(ctx, db.PullStartedParams{Target: target, LastAttemptMs: msPtr(at)}))
}

// PullSucceeded records that everything the agent had is stored as of at.
// cursor is the last spool sequence number acked.
func (s *Store) PullSucceeded(ctx context.Context, target, hostID string, cursor uint64, at time.Time) error {
	return recordPull(s.q.PullSucceeded(ctx, db.PullSucceededParams{
		Target: target, HostID: hostID, Cursor: int64(cursor), LastSuccessMs: msPtr(at),
	}))
}

func (s *Store) PullFailed(ctx context.Context, target, reason string, at time.Time) error {
	return recordPull(s.q.PullFailed(ctx, db.PullFailedParams{
		Target: target, LastError: reason, LastErrorMs: msPtr(at),
	}))
}

// PullGap records that the agent no longer had the samples between from and
// until.
func (s *Store) PullGap(ctx context.Context, target string, from, until time.Time) error {
	return recordPull(s.q.PullGap(ctx, db.PullGapParams{
		Target: target, GapFromMs: msPtr(from), GapUntilMs: msPtr(until),
	}))
}

func recordPull(err error) error {
	if err != nil {
		return fmt.Errorf("record pull: %w", err)
	}
	return nil
}

// PullPosition returns where pulling from target had got to: the cursor last
// recorded, if hostID is the host that was there, and the newest sample held
// for hostID. Either is zero if there is none.
func (s *Store) PullPosition(ctx context.Context, target, hostID string) (cursor uint64, newest time.Time, err error) {
	p, err := s.q.PullPosition(ctx, db.PullPositionParams{Target: target, HostID: hostID})
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("read pull position: %w", err)
	}
	if p.NewestMs != 0 {
		newest = timeOf(p.NewestMs)
	}
	return uint64(p.Cursor), newest, nil
}

func (s *Store) Targets(ctx context.Context) ([]query.TargetStatus, error) {
	rows, err := s.q.ListTargets(ctx)
	if err != nil {
		return nil, fmt.Errorf("read pull targets: %w", err)
	}
	var out []query.TargetStatus
	for _, r := range rows {
		out = append(out, query.TargetStatus{
			Target:      r.Target,
			HostID:      r.HostID,
			LastAttempt: timePtr(r.LastAttemptMs),
			LastSuccess: timePtr(r.LastSuccessMs),
			LastError:   r.LastError,
			LastErrorAt: timePtr(r.LastErrorMs),
			Failures:    int(r.Failures),
			GapFrom:     timePtr(r.GapFromMs),
			GapUntil:    timePtr(r.GapUntilMs),
		})
	}
	return out, nil
}

func msPtr(t time.Time) *int64 {
	ms := msOf(t)
	return &ms
}
