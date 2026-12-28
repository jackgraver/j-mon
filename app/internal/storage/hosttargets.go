package storage

import (
	"context"
	"fmt"
	"time"

	"j-mon/internal/storage/db"
)

// SaveHostTarget records that the agent at target (an ssh destination, or
// "local") is hostID. A target answers for one host, so a host that used to
// be there is forgotten.
func (s *Store) SaveHostTarget(ctx context.Context, hostID, target string, at time.Time) error {
	if err := s.q.SaveHostTarget(ctx, db.SaveHostTargetParams{HostID: hostID, Target: target, SeenMs: msOf(at)}); err != nil {
		return fmt.Errorf("record where %q was pulled from: %w", hostID, err)
	}
	return nil
}

// HostTargets lists where every host was last pulled from.
func (s *Store) HostTargets(ctx context.Context) ([]string, error) {
	targets, err := s.q.ListHostTargets(ctx)
	if err != nil {
		return nil, fmt.Errorf("read where servers were pulled from: %w", err)
	}
	return targets, nil
}
