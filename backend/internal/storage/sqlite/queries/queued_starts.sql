-- name: InsertQueuedStart :exec
INSERT INTO queued_starts (id, project_id, client_request_id, active, dismissed, state_json, request_json, revision)
VALUES (?, ?, ?, 1, 0, ?, ?, 1);

-- name: UpdateQueuedStartAtRevision :execrows
UPDATE queued_starts SET active = ?, dismissed = ?, state_json = ?, revision = revision + 1
WHERE id = ? AND revision = ?;

-- name: ClearQueuedStartRequest :exec
UPDATE queued_starts SET request_json = '' WHERE id = ?;

-- name: DismissQueuedStart :execrows
UPDATE queued_starts SET dismissed = 1, revision = revision + 1 WHERE id = ? AND active = 0;

-- name: GetQueuedStart :one
SELECT state_json, revision FROM queued_starts WHERE id = ?;

-- name: GetQueuedStartRequest :one
SELECT request_json FROM queued_starts WHERE id = ?;

-- name: GetQueuedStartByClientRequest :one
SELECT state_json, revision FROM queued_starts WHERE client_request_id = ? AND client_request_id <> '';

-- name: ListActiveQueuedStarts :many
SELECT state_json, revision FROM queued_starts WHERE active = 1 ORDER BY id;

-- name: ListVisibleQueuedStarts :many
SELECT state_json, revision FROM queued_starts WHERE dismissed = 0 ORDER BY id;

-- name: CountActiveQueuedStartsForProject :one
SELECT COUNT(*) FROM queued_starts WHERE project_id = ? AND active = 1;
