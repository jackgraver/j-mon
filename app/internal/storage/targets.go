package storage

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"j-mon/internal/query"
)

// targetsSchema is applied with schema. host_id has no foreign key: a target
// is recorded before it has ever answered.
const targetsSchema = `
CREATE TABLE IF NOT EXISTS pull_targets (
	target          TEXT PRIMARY KEY,
	host_id         TEXT    NOT NULL DEFAULT '',
	last_attempt_ms INTEGER,
	last_success_ms INTEGER,
	last_error      TEXT    NOT NULL DEFAULT '',
	last_error_ms   INTEGER,
	failures        INTEGER NOT NULL DEFAULT 0,
	-- The agent's spool sequence number as of last_success_ms.
	cursor          INTEGER NOT NULL DEFAULT 0,
	gap_from_ms     INTEGER,
	gap_until_ms    INTEGER
) WITHOUT ROWID;
`

// SetTargets makes targets the whole set being pulled into this database,
// keeping what is recorded about those that stay.
func (s *Store) SetTargets(ctx context.Context, targets []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("set pull targets: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `SELECT target FROM pull_targets`)
	if err != nil {
		return fmt.Errorf("set pull targets: %w", err)
	}
	gone := map[string]bool{}
	for rows.Next() {
		var target string
		if err := rows.Scan(&target); err != nil {
			rows.Close()
			return fmt.Errorf("set pull targets: %w", err)
		}
		gone[target] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("set pull targets: %w", err)
	}

	for _, target := range targets {
		delete(gone, target)
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO pull_targets (target) VALUES (?)`, target); err != nil {
			return fmt.Errorf("add pull target %s: %w", target, err)
		}
	}
	for target := range gone {
		if _, err := tx.ExecContext(ctx, `DELETE FROM pull_targets WHERE target = ?`, target); err != nil {
			return fmt.Errorf("remove pull target %s: %w", target, err)
		}
	}
	return tx.Commit()
}

// PullStarted records that a session to target is being opened.
func (s *Store) PullStarted(ctx context.Context, target string, at time.Time) error {
	return s.updateTarget(ctx, `UPDATE pull_targets SET last_attempt_ms = ? WHERE target = ?`, msOf(at), target)
}

// PullSucceeded records that everything the agent had is stored as of at.
// cursor is the last spool sequence number acked.
func (s *Store) PullSucceeded(ctx context.Context, target, hostID string, cursor uint64, at time.Time) error {
	return s.updateTarget(ctx,
		`UPDATE pull_targets SET last_success_ms = ?, host_id = ?, cursor = ?, failures = 0 WHERE target = ?`,
		msOf(at), hostID, int64(cursor), target)
}

// PullFailed records why a session to target ended.
func (s *Store) PullFailed(ctx context.Context, target, reason string, at time.Time) error {
	return s.updateTarget(ctx,
		`UPDATE pull_targets SET last_error = ?, last_error_ms = ?, failures = failures + 1 WHERE target = ?`,
		reason, msOf(at), target)
}

// PullGap records that the agent no longer had the samples between from and
// until.
func (s *Store) PullGap(ctx context.Context, target string, from, until time.Time) error {
	return s.updateTarget(ctx,
		`UPDATE pull_targets SET gap_from_ms = ?, gap_until_ms = ? WHERE target = ?`,
		msOf(from), msOf(until), target)
}

func (s *Store) updateTarget(ctx context.Context, stmt string, args ...any) error {
	if _, err := s.db.ExecContext(ctx, stmt, args...); err != nil {
		return fmt.Errorf("record pull: %w", err)
	}
	return nil
}

// PullPosition returns where pulling from target had got to: the cursor last
// recorded, if hostID is the host that was there, and the newest sample held
// for hostID. Either is zero if there is none.
func (s *Store) PullPosition(ctx context.Context, target, hostID string) (cursor uint64, newest time.Time, err error) {
	var cur, at sql.NullInt64
	err = s.db.QueryRowContext(ctx, `
		SELECT (SELECT cursor FROM pull_targets WHERE target = ? AND host_id = ?),
		       (SELECT MAX(at_ms) FROM samples WHERE host_id = ?)`,
		target, hostID, hostID).Scan(&cur, &at)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("read pull position: %w", err)
	}
	if at.Valid {
		newest = timeOf(at.Int64)
	}
	return uint64(cur.Int64), newest, nil
}

// Targets returns every agent an always-on collector pulls into this
// database.
func (s *Store) Targets(ctx context.Context) ([]query.TargetStatus, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT target, host_id, last_attempt_ms, last_success_ms,
		       last_error, last_error_ms, failures, gap_from_ms, gap_until_ms
		FROM pull_targets ORDER BY target`)
	if err != nil {
		return nil, fmt.Errorf("read pull targets: %w", err)
	}
	defer rows.Close()

	var out []query.TargetStatus
	for rows.Next() {
		var t query.TargetStatus
		var attempt, success, failed, from, until sql.NullInt64
		if err := rows.Scan(&t.Target, &t.HostID, &attempt, &success,
			&t.LastError, &failed, &t.Failures, &from, &until); err != nil {
			return nil, fmt.Errorf("read pull targets: %w", err)
		}
		t.LastAttempt, t.LastSuccess, t.LastErrorAt = optionalTime(attempt), optionalTime(success), optionalTime(failed)
		t.GapFrom, t.GapUntil = optionalTime(from), optionalTime(until)
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read pull targets: %w", err)
	}
	return out, nil
}

func optionalTime(ms sql.NullInt64) *time.Time {
	if !ms.Valid {
		return nil
	}
	t := timeOf(ms.Int64)
	return &t
}
