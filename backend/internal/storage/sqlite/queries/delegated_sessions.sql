-- name: MarkSessionDelegated :exec
INSERT INTO delegated_sessions (session_id, auto_park_idle_minutes, controller_account, account_handoff)
VALUES (sqlc.arg(session_id), sqlc.arg(auto_park_idle_minutes), sqlc.arg(controller_account), sqlc.narg(account_handoff))
ON CONFLICT (session_id) DO UPDATE SET
    auto_park_idle_minutes = excluded.auto_park_idle_minutes,
    controller_account = COALESCE(NULLIF(delegated_sessions.controller_account, ''), excluded.controller_account),
    account_handoff = COALESCE(excluded.account_handoff, delegated_sessions.account_handoff);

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

-- name: DelegatedAccountHandoff :one
SELECT account_handoff FROM delegated_sessions WHERE session_id = sqlc.arg(session_id);

-- name: AnyLiveDelegatedAccountHandoff :one
SELECT EXISTS (
    SELECT 1 FROM delegated_sessions d
    JOIN sessions s ON s.id = d.session_id
    WHERE d.account_handoff = 1 AND s.is_terminated = 0
);

-- name: SetControllerAccountHandoff :execrows
UPDATE delegated_sessions SET account_handoff = sqlc.arg(account_handoff)
WHERE controller_account = sqlc.arg(controller_account)
  AND session_id IN (SELECT id FROM sessions WHERE is_terminated = 0);
