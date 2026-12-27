-- name: ListTargetNames :many
SELECT target FROM pull_targets;

-- name: AddTarget :exec
INSERT OR IGNORE INTO pull_targets (target) VALUES (?);

-- name: RemoveTarget :exec
DELETE FROM pull_targets WHERE target = ?;

-- name: PullStarted :exec
UPDATE pull_targets SET last_attempt_ms = ? WHERE target = ?;

-- name: PullSucceeded :exec
UPDATE pull_targets
SET last_success_ms = ?, host_id = ?, cursor = ?, failures = 0
WHERE target = ?;

-- name: PullFailed :exec
UPDATE pull_targets
SET last_error = ?, last_error_ms = ?, failures = failures + 1
WHERE target = ?;

-- name: PullGap :exec
UPDATE pull_targets SET gap_from_ms = ?, gap_until_ms = ? WHERE target = ?;

-- Zero stands for "none": sqlc can't tell that a subquery may be NULL.
-- name: PullPosition :one
SELECT CAST(COALESCE((SELECT cursor FROM pull_targets
                      WHERE target = sqlc.arg(target) AND pull_targets.host_id = sqlc.arg(host_id)), 0) AS INTEGER) AS cursor,
       CAST(COALESCE((SELECT MAX(at_ms) FROM samples
                      WHERE samples.host_id = sqlc.arg(host_id)), 0) AS INTEGER) AS newest_ms;

-- name: ListTargets :many
SELECT target, host_id, last_attempt_ms, last_success_ms,
       last_error, last_error_ms, failures, gap_from_ms, gap_until_ms
FROM pull_targets ORDER BY target;
