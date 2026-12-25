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

-- name: ListLiveWorkerLatestReports :many
SELECT s.id AS session_id, s.project_id AS project_id, s.display_name, s.owner_name, s.num,
       r.id AS report_id, r.state AS report_state, r.note AS report_note, r.created_at AS reported_at
FROM sessions s
LEFT JOIN reports r ON r.id = (
    SELECT latest.id FROM reports AS latest
    WHERE latest.session_id = s.id AND latest.state <> ''
    ORDER BY latest.created_at DESC, latest.id DESC
    LIMIT 1
)
WHERE s.is_terminated = 0 AND s.kind = 'worker' AND s.is_task_preparation = 0 AND s.project_id IS NOT NULL
ORDER BY s.project_id, s.id
LIMIT sqlc.arg(row_limit);

-- name: ListSessionStateReports :many
SELECT id, state, note, created_at, repeat_count FROM reports
WHERE session_id = sqlc.arg(session_id) AND state <> ''
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(row_limit);

-- name: GetMasterChiefInboxItemBySource :one
SELECT * FROM masterchief_inbox_items WHERE project_id = ? AND session_id = ?;

-- name: GetMasterChiefInboxItem :one
SELECT * FROM masterchief_inbox_items WHERE id = ?;

-- name: InsertMasterChiefInboxItem :execrows
INSERT INTO masterchief_inbox_items (id, project_id, session_id, revision, report_state, category, state, explanation, version, source_at, first_seen_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, 'open', '', 1, ?, ?, ?)
ON CONFLICT (project_id, session_id) DO NOTHING;

-- name: UpdateMasterChiefInboxEvidence :execrows
UPDATE masterchief_inbox_items
SET revision = sqlc.arg(revision), report_state = sqlc.arg(report_state), category = sqlc.arg(category),
    state = sqlc.arg(state), snooze_until = sqlc.arg(snooze_until), explanation = sqlc.arg(explanation),
    resolved_at = sqlc.arg(resolved_at), source_at = sqlc.arg(source_at),
    version = version + 1, updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id) AND version = sqlc.arg(expected_version);

-- name: SetMasterChiefInboxState :execrows
UPDATE masterchief_inbox_items
SET state = sqlc.arg(state), snooze_until = sqlc.arg(snooze_until), resolved_at = sqlc.arg(resolved_at),
    explanation = sqlc.arg(explanation), version = version + 1, updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id) AND version = sqlc.arg(expected_version);

-- name: ListMasterChiefInboxItems :many
SELECT * FROM masterchief_inbox_items
ORDER BY CASE state WHEN 'resolved' THEN 1 ELSE 0 END, source_at DESC, id
LIMIT sqlc.arg(row_limit);

-- name: SetMasterChiefSession :execrows
UPDATE masterchief_identity SET session_id = sqlc.narg(session_id), updated_at = sqlc.arg(at) WHERE id = 1;

-- name: ListMasterChiefProjects :many
SELECT project_id FROM masterchief_projects ORDER BY project_id;

-- name: ClearMasterChiefProjects :exec
DELETE FROM masterchief_projects;

-- name: InsertMasterChiefProject :exec
INSERT INTO masterchief_projects (project_id, added_at) VALUES (?, ?) ON CONFLICT (project_id) DO NOTHING;
