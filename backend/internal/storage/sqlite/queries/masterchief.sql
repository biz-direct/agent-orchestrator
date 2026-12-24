-- name: GetMasterChief :one
SELECT * FROM masterchief_identity WHERE id = 1;

-- name: CreateMasterChief :execrows
INSERT INTO masterchief_identity (id, chief_id, home_thread_id, active, epoch, version, activated_at, created_at, updated_at)
VALUES (1, ?, ?, 1, 1, 1, ?, ?, ?)
ON CONFLICT (id) DO NOTHING;

-- name: PauseMasterChief :execrows
UPDATE masterchief_identity
SET active = 0, epoch = epoch + 1, version = version + 1, paused_at = sqlc.arg(at), updated_at = sqlc.arg(at)
WHERE id = 1 AND active = 1 AND version = sqlc.arg(expected_version);

-- name: ResumeMasterChief :execrows
UPDATE masterchief_identity
SET active = 1, epoch = epoch + 1, version = version + 1, activated_at = sqlc.arg(at), updated_at = sqlc.arg(at)
WHERE id = 1 AND active = 0 AND version = sqlc.arg(expected_version);

-- name: InsertMasterChiefDecision :exec
INSERT INTO masterchief_decisions (id, request_id, action, allowed, reason, caller_kind, epoch, egress_provider, egress_evidence_count, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: PruneMasterChiefDecisions :exec
DELETE FROM masterchief_decisions
WHERE id NOT IN (SELECT keep.id FROM masterchief_decisions AS keep ORDER BY keep.created_at DESC, keep.id DESC LIMIT sqlc.arg(keep));

-- name: ListMasterChiefDecisions :many
SELECT * FROM masterchief_decisions ORDER BY created_at DESC, id DESC LIMIT ?;

-- The newest turn on the active lineage that the given session ran to completion
-- and the provider named. A predecessor's turns never count for its successor.
-- name: SelectLatestFinishedProviderTurn :one
WITH RECURSIVE active_path(branch_id, max_sequence) AS (
    SELECT conversations.active_branch_id, CAST(NULL AS INTEGER)
    FROM conversations
    WHERE conversations.id = sqlc.arg(conversation_id)
    UNION ALL
    SELECT branch.parent_branch_id,
           CASE
               WHEN path.max_sequence IS NULL THEN branch.fork_after_sequence
               WHEN branch.fork_after_sequence < path.max_sequence THEN branch.fork_after_sequence
               ELSE path.max_sequence
           END
    FROM active_path AS path
    JOIN conversation_branches AS branch ON branch.id = path.branch_id
    WHERE branch.parent_branch_id IS NOT NULL
)
SELECT conversation_turns.id, conversation_turns.provider_turn_id, conversation_turns.completed_at
FROM conversation_turns
JOIN active_path AS path ON path.branch_id = conversation_turns.branch_id
WHERE conversation_turns.conversation_id = sqlc.arg(conversation_id)
  AND conversation_turns.handled_by_session_id = sqlc.arg(session_id)
  AND conversation_turns.state = 'completed'
  AND conversation_turns.provider_turn_id <> ''
  AND conversation_turns.promoted_to_turn_id IS NULL
  AND conversation_turns.rolled_back_at IS NULL
  AND (path.max_sequence IS NULL OR EXISTS (
      SELECT 1 FROM conversation_messages AS lineage_message
      WHERE lineage_message.turn_id = conversation_turns.id
        AND lineage_message.conversation_id = conversation_turns.conversation_id
        AND lineage_message.sequence <= path.max_sequence
  ))
ORDER BY conversation_turns.completed_at DESC, conversation_turns.rowid DESC
LIMIT 1;
