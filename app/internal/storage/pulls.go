package storage

import (
	"context"
	"fmt"

	"j-mon/internal/query"
	"j-mon/internal/storage/db"
)

// SavePull adds p to the history of pulls, or updates it there.
func (s *Store) SavePull(ctx context.Context, p query.Pull) error {
	return recordPull(s.q.SavePull(ctx, db.SavePullParams{
		ID: p.ID, Target: p.Target, HostID: p.HostID, Live: p.Live,
		StartedMs: msOf(p.Started), UpdatedMs: msOf(p.Updated),
		CaughtUpMs: msPtr(p.CaughtUp), EndedMs: msPtr(p.Ended), Result: p.Result,
		Accepted: p.Accepted, Duplicate: p.Duplicate, Rejected: p.Rejected,
		ReceivedBytes: p.ReceivedBytes, WaitMs: p.WaitMs, SaveMs: p.SaveMs,
		Error: p.Error, AgentVersion: p.AgentVersion,
	}))
}

func (s *Store) Pulls(ctx context.Context, f query.PullFilter) ([]query.Pull, error) {
	limit := min(max(f.Limit, 1), query.MaxPulls)
	rows, err := s.q.ListPulls(ctx, db.ListPullsParams{Server: f.Server, MaxRows: int64(limit)})
	if err != nil {
		return nil, fmt.Errorf("read pull history: %w", err)
	}
	out := make([]query.Pull, 0, len(rows))
	for _, r := range rows {
		out = append(out, query.Pull{
			ID: r.ID, Target: r.Target, HostID: r.HostID, Live: r.Live,
			Started: timeOf(r.StartedMs), Updated: timeOf(r.UpdatedMs),
			CaughtUp: timePtr(r.CaughtUpMs), Ended: timePtr(r.EndedMs), Result: r.Result,
			Accepted: r.Accepted, Duplicate: r.Duplicate, Rejected: r.Rejected,
			ReceivedBytes: r.ReceivedBytes, WaitMs: r.WaitMs, SaveMs: r.SaveMs,
			Error: r.Error, AgentVersion: r.AgentVersion,
		})
	}
	return out, nil
}
