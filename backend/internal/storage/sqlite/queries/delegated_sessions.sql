-- name: MarkSessionDelegated :exec
INSERT INTO delegated_sessions (session_id, auto_park_idle_minutes, controller_account)
VALUES (sqlc.arg(session_id), sqlc.arg(auto_park_idle_minutes), sqlc.arg(controller_account))
ON CONFLICT (session_id) DO UPDATE SET
    auto_park_idle_minutes = excluded.auto_park_idle_minutes,
    controller_account = COALESCE(NULLIF(delegated_sessions.controller_account, ''), excluded.controller_account);

-- name: DelegatingController :one
SELECT controller_account FROM delegated_sessions WHERE session_id = sqlc.arg(session_id);

-- name: ListDelegatedSessions :many
SELECT session_id, auto_park_idle_minutes FROM delegated_sessions ORDER BY session_id;

-- name: IsSessionDelegated :one
SELECT EXISTS (SELECT 1 FROM delegated_sessions WHERE session_id = sqlc.arg(session_id));

-- name: ListTerminatedDelegatedSessions :many
SELECT s.id, s.terminated_at, s.updated_at FROM delegated_sessions d
JOIN sessions s ON s.id = d.session_id
WHERE s.is_terminated = 1
ORDER BY s.id;
