-- name: ListWorkerHostSessionsByID :many
SELECT * FROM worker_host_sessions WHERE session_id = sqlc.arg(session_id) ORDER BY host_name;

-- name: UpdateWorkerHostSessionMirror :exec
UPDATE worker_host_sessions
SET snapshot = sqlc.arg(snapshot),
    synced_at = sqlc.arg(synced_at),
    gone = sqlc.arg(gone),
    gone_reason = sqlc.arg(gone_reason)
WHERE host_name = sqlc.arg(host_name) AND session_id = sqlc.arg(session_id);

-- name: SetWorkerHostProjectRemoteID :exec
INSERT INTO worker_host_projects (host_name, local_project_id, remote_project_id)
VALUES (sqlc.arg(host_name), sqlc.arg(local_project_id), sqlc.arg(remote_project_id))
ON CONFLICT (host_name, local_project_id) DO UPDATE SET remote_project_id = excluded.remote_project_id;
