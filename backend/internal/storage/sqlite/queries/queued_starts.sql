-- name: InsertQueuedStartWithinCap :execrows
-- One statement, so two starts queued at once cannot both pass the cap.
INSERT INTO queued_starts (id, project_id, client_request_id, active, dismissed, state_json, request_json, revision)
SELECT sqlc.arg(id), sqlc.arg(project_id), sqlc.arg(client_request_id), 1, 0, sqlc.arg(state_json), sqlc.arg(request_json), 1
WHERE (SELECT COUNT(*) FROM queued_starts WHERE project_id = sqlc.arg(project_id) AND active = 1) < CAST(sqlc.arg(max_active) AS INTEGER);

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
