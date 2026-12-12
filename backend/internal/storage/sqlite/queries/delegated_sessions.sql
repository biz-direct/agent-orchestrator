-- name: MarkSessionDelegated :exec
INSERT INTO delegated_sessions (session_id) VALUES (sqlc.arg(session_id)) ON CONFLICT (session_id) DO NOTHING;

-- name: ListDelegatedSessions :many
SELECT session_id FROM delegated_sessions ORDER BY session_id;

-- name: IsSessionDelegated :one
SELECT EXISTS (SELECT 1 FROM delegated_sessions WHERE session_id = sqlc.arg(session_id));

-- name: ListTerminatedDelegatedSessions :many
SELECT s.id, s.terminated_at, s.updated_at FROM delegated_sessions d
JOIN sessions s ON s.id = d.session_id
WHERE s.is_terminated = 1
ORDER BY s.id;
