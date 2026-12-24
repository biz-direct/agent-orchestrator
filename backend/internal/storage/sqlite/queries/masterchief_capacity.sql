-- name: GetMasterChiefCapacity :one
SELECT * FROM masterchief_capacity WHERE id = 1;

-- name: InsertMasterChiefCapacity :execrows
INSERT INTO masterchief_capacity (id, max_concurrent, window_units, window_seconds, spend_ceiling_cents, version, updated_at)
VALUES (1, ?, ?, ?, ?, 1, ?)
ON CONFLICT (id) DO NOTHING;

-- name: UpdateMasterChiefCapacity :execrows
UPDATE masterchief_capacity
SET max_concurrent = sqlc.arg(max_concurrent), window_units = sqlc.arg(window_units), window_seconds = sqlc.arg(window_seconds),
    spend_ceiling_cents = sqlc.arg(spend_ceiling_cents), version = version + 1, updated_at = sqlc.arg(updated_at)
WHERE id = 1 AND version = sqlc.arg(expected_version);

-- name: GetMasterChiefReservationByKey :one
SELECT * FROM masterchief_reservations WHERE request_key = ?;

-- name: GetMasterChiefReservation :one
SELECT * FROM masterchief_reservations WHERE id = ?;

-- name: CountMasterChiefActiveReservations :one
SELECT COUNT(*) FROM masterchief_reservations WHERE state IN ('held', 'running');

-- name: SumMasterChiefWindowUnits :one
SELECT CAST(COALESCE(SUM(units), 0) AS INTEGER) AS units
FROM masterchief_reservations
WHERE window_start = ? AND state <> 'released';

-- name: InsertMasterChiefReservation :exec
INSERT INTO masterchief_reservations (id, request_key, purpose, units, state, epoch, window_start, created_at, updated_at)
VALUES (?, ?, ?, ?, 'held', ?, ?, ?, ?);

-- The epoch must still be the active installation's: a pause in between fences the start.
-- name: StartMasterChiefReservation :execrows
UPDATE masterchief_reservations
SET state = 'running', started_at = sqlc.arg(at), updated_at = sqlc.arg(at)
WHERE masterchief_reservations.id = sqlc.arg(id) AND masterchief_reservations.state = 'held'
  AND masterchief_reservations.epoch = (SELECT chief.epoch FROM masterchief_identity AS chief WHERE chief.id = 1 AND chief.active = 1);

-- name: SettleMasterChiefReservation :execrows
UPDATE masterchief_reservations
SET state = 'settled', usage_known = sqlc.arg(usage_known), input_tokens = sqlc.arg(input_tokens),
    output_tokens = sqlc.arg(output_tokens), reason = sqlc.arg(reason), finished_at = sqlc.arg(at), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND state IN ('running', 'uncertain');

-- name: ReleaseMasterChiefReservation :execrows
UPDATE masterchief_reservations
SET state = 'released', reason = sqlc.arg(reason), finished_at = sqlc.arg(at), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND state = 'held';

-- Running work the adapter refused before any provider call costs nothing.
-- name: ReturnUnsentMasterChiefReservation :execrows
UPDATE masterchief_reservations
SET state = 'released', reason = sqlc.arg(reason), finished_at = sqlc.arg(at), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND state = 'running';

-- name: ReleaseHeldMasterChiefReservations :execrows
UPDATE masterchief_reservations
SET state = 'released', reason = sqlc.arg(reason), finished_at = sqlc.arg(at), updated_at = sqlc.arg(at)
WHERE state = 'held';

-- name: MarkRunningMasterChiefReservationsUncertain :execrows
UPDATE masterchief_reservations
SET state = 'uncertain', reason = sqlc.arg(reason), updated_at = sqlc.arg(at)
WHERE state = 'running';

-- name: ListMasterChiefReservations :many
SELECT * FROM masterchief_reservations
WHERE state IN ('held', 'running', 'uncertain') OR window_start = sqlc.arg(window_start)
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(row_limit);
