package storage

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"j-mon/internal/query"
)

// thinnedSamples picks the newest sample in each slice of a period. It seeks
// samples_host_at once per slice, so its cost follows the number of points
// and not the thousands of samples a day between them.
const thinnedSamples = `
WITH RECURSIVE slice(n) AS (
	SELECT 0 UNION ALL SELECT n + 1 FROM slice WHERE n + 1 < ?3
)
SELECT id FROM (
	SELECT (
		SELECT id FROM samples
		WHERE host_id = ?1
		  AND at_ms >  ?2 + n * ?4 / ?3
		  AND at_ms <= ?2 + (n + 1) * ?4 / ?3
		ORDER BY at_ms DESC LIMIT 1
	) AS id FROM slice
) WHERE id IS NOT NULL`

// FilesystemHistory returns the thinned history of the host's filesystems.
func (s *Store) FilesystemHistory(ctx context.Context, hostID string, f query.FilesystemFilter) ([]query.FilesystemSeries, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	if err := s.requireHost(ctx, hostID); err != nil {
		return nil, err
	}

	fromMs := msOf(f.From)
	rows, err := s.db.QueryContext(ctx, `
		SELECT fs.mount_point, fs.device, fs.fs_type, fs.total_bytes, fs.used_bytes,
		       fs.available_bytes, fs.inodes_total, fs.inodes_used, samples.at_ms
		FROM (`+thinnedSamples+`) AS picked
		JOIN samples ON samples.id = picked.id
		JOIN filesystems AS fs ON fs.sample_id = picked.id`,
		hostID, fromMs, f.Points, msOf(f.To)-fromMs)
	if err != nil {
		return nil, fmt.Errorf("select filesystem history: %w", err)
	}
	defer rows.Close()

	byMount := map[string]*query.FilesystemSeries{}
	for rows.Next() {
		var r query.FilesystemReading
		var atMs int64
		if err := rows.Scan(&r.MountPoint, &r.Device, &r.FSType, &r.TotalBytes, &r.UsedBytes,
			&r.AvailableBytes, &r.InodesTotal, &r.InodesUsed, &atMs); err != nil {
			return nil, fmt.Errorf("scan filesystem history: %w", err)
		}
		r.At = timeOf(atMs)
		series := byMount[r.MountPoint]
		if series == nil {
			series = &query.FilesystemSeries{MountPoint: r.MountPoint}
			byMount[r.MountPoint] = series
		}
		series.Readings = append(series.Readings, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read filesystem history: %w", err)
	}

	out := make([]query.FilesystemSeries, 0, len(byMount))
	for _, series := range byMount {
		slices.SortFunc(series.Readings, func(a, b query.FilesystemReading) int { return b.At.Compare(a.At) })
		out = append(out, *series)
	}
	slices.SortFunc(out, func(a, b query.FilesystemSeries) int { return cmp.Compare(a.MountPoint, b.MountPoint) })
	return out, nil
}
