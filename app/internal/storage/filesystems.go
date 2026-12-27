package storage

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"j-mon/internal/query"
	"j-mon/internal/storage/db"
)

func (s *Store) FilesystemHistory(ctx context.Context, hostID string, f query.FilesystemFilter) ([]query.FilesystemSeries, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	if err := s.requireHost(ctx, hostID); err != nil {
		return nil, err
	}

	fromMs := msOf(f.From)
	rows, err := s.q.FilesystemHistory(ctx, db.FilesystemHistoryParams{
		HostID: hostID, FromMs: fromMs, SpanMs: msOf(f.To) - fromMs, Points: int64(f.Points),
	})
	if err != nil {
		return nil, fmt.Errorf("select filesystem history: %w", err)
	}

	byMount := map[string]*query.FilesystemSeries{}
	for _, row := range rows {
		r := query.FilesystemReading{At: timeOf(row.AtMs), Filesystem: filesystemOf(row.Filesystem)}
		series := byMount[r.MountPoint]
		if series == nil {
			series = &query.FilesystemSeries{MountPoint: r.MountPoint}
			byMount[r.MountPoint] = series
		}
		series.Readings = append(series.Readings, r)
	}

	out := make([]query.FilesystemSeries, 0, len(byMount))
	for _, series := range byMount {
		slices.SortFunc(series.Readings, func(a, b query.FilesystemReading) int { return b.At.Compare(a.At) })
		out = append(out, *series)
	}
	slices.SortFunc(out, func(a, b query.FilesystemSeries) int { return cmp.Compare(a.MountPoint, b.MountPoint) })
	return out, nil
}

func filesystemOf(f db.Filesystem) query.Filesystem {
	return query.Filesystem{
		Device: f.Device, MountPoint: f.MountPoint, FSType: f.FsType,
		TotalBytes: f.TotalBytes, UsedBytes: f.UsedBytes, AvailableBytes: f.AvailableBytes,
		InodesTotal: f.InodesTotal, InodesUsed: f.InodesUsed,
	}
}
