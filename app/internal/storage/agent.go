package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/query"
	"j-mon/internal/storage/db"
)

func saveAgentHealth(ctx context.Context, q *db.Queries, sampleID int64, a *protocol.AgentHealth) error {
	return q.InsertAgentSample(ctx, db.InsertAgentSampleParams{
		SampleID: sampleID, BacklogBytes: a.BacklogBytes, BacklogLimitBytes: a.BacklogLimitBytes, OldestMs: msPtr(a.OldestAt),
		SamplesLost: a.SamplesLost, FilesThinned: a.FilesThinned, FilesDropped: a.FilesDropped, FilesDamaged: a.FilesDamaged,
		CpuSecs: a.CPUSecs, MemBytes: a.MemBytes,
	})
}

func agentHealthOf(r db.AgentSample) *protocol.AgentHealth {
	return &protocol.AgentHealth{
		BacklogBytes: r.BacklogBytes, BacklogLimitBytes: r.BacklogLimitBytes, OldestAt: timePtr(r.OldestMs),
		AgentCounts: protocol.AgentCounts{
			SamplesLost: r.SamplesLost, FilesThinned: r.FilesThinned, FilesDropped: r.FilesDropped, FilesDamaged: r.FilesDamaged,
		},
		CPUSecs: r.CpuSecs, MemBytes: r.MemBytes,
	}
}

func (s *Store) AgentChanges(ctx context.Context, hostID string, receivedSince time.Time) ([]query.AgentReading, error) {
	if err := s.requireHost(ctx, hostID); err != nil {
		return nil, err
	}
	from, err := s.q.NewestReceivedBefore(ctx, db.NewestReceivedBeforeParams{HostID: hostID, ReceivedMs: msOf(receivedSince)})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("select newest sample received: %w", err)
	}
	rows, err := s.q.ListAgentCounts(ctx, db.ListAgentCountsParams{HostID: hostID, AtMs: from})
	if err != nil {
		return nil, fmt.Errorf("select agent counts: %w", err)
	}
	out := []query.AgentReading{}
	for _, r := range rows {
		counts := protocol.AgentCounts{
			SamplesLost: r.SamplesLost, FilesThinned: r.FilesThinned, FilesDropped: r.FilesDropped, FilesDamaged: r.FilesDamaged,
		}
		if len(out) == 0 || out[len(out)-1].AgentCounts != counts {
			out = append(out, query.AgentReading{At: timeOf(r.AtMs), AgentCounts: counts})
		}
	}
	return out, nil
}
