-- name: GetSessionParking :one
SELECT * FROM session_parking WHERE session_id = sqlc.arg(session_id);

-- name: ListSessionParkings :many
SELECT * FROM session_parking ORDER BY session_id;

-- name: InsertSessionParking :execrows
-- A session holds at most one parked fact; an existing one is replaced only
-- when it belongs to an earlier launch.
INSERT INTO session_parking (session_id, parked_at, reason, note, launch, wake_at)
VALUES (sqlc.arg(session_id), sqlc.arg(parked_at), sqlc.arg(reason), sqlc.arg(note), sqlc.arg(launch), sqlc.narg(wake_at))
ON CONFLICT (session_id) DO UPDATE SET
    parked_at = excluded.parked_at,
    reason = excluded.reason,
    note = excluded.note,
    launch = excluded.launch,
    wake_at = excluded.wake_at,
    wake_failed_at = NULL,
    wake_error = '',
    pending_messages = '[]'
WHERE session_parking.launch <> excluded.launch;

-- name: SetSessionParkingWakeFailed :execrows
UPDATE session_parking
SET wake_failed_at = sqlc.arg(failed_at), wake_error = sqlc.arg(wake_error), launch = sqlc.arg(launch)
WHERE session_id = sqlc.arg(session_id);

-- name: SetSessionParkingPendingMessages :execrows
UPDATE session_parking
SET pending_messages = sqlc.arg(pending_messages)
WHERE session_id = sqlc.arg(session_id);

-- name: SetSessionParkingWakeAt :execrows
UPDATE session_parking
SET wake_at = sqlc.narg(wake_at), note = sqlc.arg(note)
WHERE session_id = sqlc.arg(session_id);

-- name: SetSessionParkingLaunch :execrows
UPDATE session_parking
SET launch = sqlc.arg(launch)
WHERE session_id = sqlc.arg(session_id);

-- name: DeleteSessionParking :execrows
DELETE FROM session_parking WHERE session_id = sqlc.arg(session_id);
