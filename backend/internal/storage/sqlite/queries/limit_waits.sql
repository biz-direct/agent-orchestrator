-- name: UpsertLimitWait :exec
INSERT INTO limit_waits (session_id, active, state_json, revision) VALUES (?, ?, ?, 1)
ON CONFLICT (session_id) DO UPDATE SET
    active = excluded.active, state_json = excluded.state_json, revision = limit_waits.revision + 1;

-- name: UpdateLimitWaitAtRevision :execrows
UPDATE limit_waits SET active = ?, state_json = ?, revision = revision + 1
WHERE session_id = ? AND revision = ?;

-- name: GetLimitWait :one
SELECT state_json, revision FROM limit_waits WHERE session_id = ?;

-- name: ListActiveLimitWaits :many
SELECT state_json, revision FROM limit_waits WHERE active = 1 ORDER BY session_id;

-- name: ListLimitWaits :many
SELECT state_json, revision FROM limit_waits ORDER BY session_id;
