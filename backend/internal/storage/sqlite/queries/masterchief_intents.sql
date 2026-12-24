-- name: GetMasterChiefIntent :one
SELECT * FROM masterchief_intents WHERE id = ?;

-- name: GetMasterChiefIntentByClientKey :one
SELECT * FROM masterchief_intents WHERE client_key = ?;

-- name: InsertMasterChiefIntent :exec
INSERT INTO masterchief_intents (
    id, client_key, kind, state, reason, project_id, project_name, session_id, generation, permissions,
    message_id, request_id, text, payload_hash, wake_kind, epoch, version, expires_at, created_at, updated_at
) VALUES (?, ?, ?, 'prepared', '', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?);

-- name: ConfirmMasterChiefIntent :execrows
UPDATE masterchief_intents
SET state = 'confirmed', version = version + 1, updated_at = sqlc.arg(at), decided_at = sqlc.arg(decided_at)
WHERE id = sqlc.arg(id) AND state = 'prepared' AND version = sqlc.arg(expected_version)
  AND payload_hash = sqlc.arg(payload_hash) AND expires_at > sqlc.arg(now);

-- name: CloseMasterChiefIntent :execrows
UPDATE masterchief_intents
SET state = sqlc.arg(state), reason = sqlc.arg(reason), version = version + 1, updated_at = sqlc.arg(at),
    decided_at = COALESCE(decided_at, sqlc.arg(decided_at)), finished_at = sqlc.arg(finished_at)
WHERE id = sqlc.arg(id) AND state = 'prepared';

-- name: FinishMasterChiefIntent :execrows
UPDATE masterchief_intents
SET state = sqlc.arg(state), reason = sqlc.arg(reason), receipt = sqlc.arg(receipt), version = version + 1,
    updated_at = sqlc.arg(at), finished_at = sqlc.arg(finished_at)
WHERE id = sqlc.arg(id) AND state IN ('confirmed', 'uncertain');

-- name: ListMasterChiefIntentsInState :many
SELECT * FROM masterchief_intents WHERE state = sqlc.arg(state) ORDER BY created_at, id LIMIT sqlc.arg(row_limit);

-- name: ListMasterChiefIntents :many
SELECT * FROM masterchief_intents ORDER BY created_at DESC, id LIMIT sqlc.arg(row_limit);
