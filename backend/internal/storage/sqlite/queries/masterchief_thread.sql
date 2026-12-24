-- name: GetMasterChiefMessageByClientKey :one
SELECT * FROM masterchief_messages
WHERE thread_id = ? AND author_kind = ? AND author_id = ? AND client_key = ?;

-- name: GetMasterChiefMessage :one
SELECT * FROM masterchief_messages WHERE id = ?;

-- name: MaxMasterChiefMessageSequence :one
SELECT CAST(COALESCE(MAX(sequence), 0) AS INTEGER) AS max_sequence
FROM masterchief_messages WHERE thread_id = ?;

-- name: InsertMasterChiefMessage :exec
INSERT INTO masterchief_messages (id, thread_id, sequence, author_kind, author_id, author_label, client_key, reply_to_id, channel, text, claims_json, provenance_json, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: ListMasterChiefMessagesAfter :many
SELECT * FROM masterchief_messages
WHERE thread_id = sqlc.arg(thread_id) AND sequence > sqlc.arg(after_sequence)
ORDER BY sequence
LIMIT sqlc.arg(row_limit);

-- name: ListMasterChiefMessagesBefore :many
SELECT * FROM masterchief_messages
WHERE thread_id = sqlc.arg(thread_id) AND sequence < sqlc.arg(before_sequence)
ORDER BY sequence DESC
LIMIT sqlc.arg(row_limit);
