-- name: MarkSessionDelegated :exec
INSERT INTO delegated_sessions (session_id) VALUES (sqlc.arg(session_id)) ON CONFLICT (session_id) DO NOTHING;

-- name: ListDelegatedSessions :many
SELECT session_id FROM delegated_sessions ORDER BY session_id;

-- name: IsSessionDelegated :one
SELECT EXISTS (SELECT 1 FROM delegated_sessions WHERE session_id = sqlc.arg(session_id));
