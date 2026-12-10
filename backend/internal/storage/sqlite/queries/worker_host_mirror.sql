-- name: GetWorkerHostSessionByID :one
SELECT * FROM worker_host_sessions WHERE session_id = sqlc.arg(session_id);

-- name: UpdateWorkerHostSessionMirror :exec
UPDATE worker_host_sessions
SET snapshot = sqlc.arg(snapshot),
    synced_at = sqlc.arg(synced_at),
    gone = sqlc.arg(gone)
WHERE host_name = sqlc.arg(host_name) AND session_id = sqlc.arg(session_id);
