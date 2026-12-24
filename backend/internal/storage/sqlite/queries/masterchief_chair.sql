-- name: GetMasterChiefSetup :one
SELECT * FROM masterchief_setup WHERE id = 1;

-- name: UpsertMasterChiefSetup :execrows
INSERT INTO masterchief_setup (id, step, goals, quiet_start, quiet_end, landing, history_scope, skipped_at, completed_at, version, updated_at)
VALUES (1, sqlc.arg(step), sqlc.arg(goals), sqlc.narg(quiet_start), sqlc.narg(quiet_end), sqlc.arg(landing), sqlc.arg(history_scope),
        sqlc.narg(skipped_at), sqlc.narg(completed_at), 1, sqlc.arg(updated_at))
ON CONFLICT (id) DO UPDATE SET
    step = excluded.step,
    goals = excluded.goals,
    quiet_start = excluded.quiet_start,
    quiet_end = excluded.quiet_end,
    landing = excluded.landing,
    history_scope = excluded.history_scope,
    skipped_at = excluded.skipped_at,
    completed_at = excluded.completed_at,
    version = masterchief_setup.version + 1,
    updated_at = excluded.updated_at
WHERE masterchief_setup.version = sqlc.arg(expected_version);

-- name: ListMasterChiefGroups :many
SELECT * FROM masterchief_groups ORDER BY decided_at, id;

-- name: ListMasterChiefGroupProjects :many
SELECT * FROM masterchief_group_projects ORDER BY group_id, project_id;

-- name: GetMasterChiefGroupByProposal :one
SELECT * FROM masterchief_groups WHERE proposal_key = ?;

-- name: InsertMasterChiefGroup :exec
INSERT INTO masterchief_groups (id, proposal_key, name, state, decided_at) VALUES (?, ?, ?, ?, ?);

-- name: InsertMasterChiefGroupProject :exec
INSERT INTO masterchief_group_projects (group_id, project_id, registered_at) VALUES (?, ?, ?);

-- name: GetMasterChiefChair :one
SELECT * FROM masterchief_chair WHERE id = 1;

-- name: UpsertMasterChiefChair :execrows
INSERT INTO masterchief_chair (id, harness, model, consent_provider, consent_at, version, updated_at)
VALUES (1, sqlc.arg(harness), sqlc.arg(model), sqlc.narg(consent_provider), sqlc.narg(consent_at), 1, sqlc.arg(updated_at))
ON CONFLICT (id) DO UPDATE SET
    harness = excluded.harness,
    model = excluded.model,
    consent_provider = excluded.consent_provider,
    consent_at = excluded.consent_at,
    version = masterchief_chair.version + 1,
    updated_at = excluded.updated_at
WHERE masterchief_chair.version = sqlc.arg(expected_version);

-- name: GetMasterChiefCertification :one
SELECT * FROM masterchief_certifications WHERE harness = ? AND harness_version = ? AND ao_version = ?;

-- name: UpsertMasterChiefCertification :exec
INSERT INTO masterchief_certifications (harness, harness_version, ao_version, passed, detail, checked_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (harness, harness_version, ao_version) DO UPDATE SET
    passed = excluded.passed,
    detail = excluded.detail,
    checked_at = excluded.checked_at;

-- name: GetMasterChiefRequest :one
SELECT * FROM masterchief_requests WHERE id = ?;

-- name: GetMasterChiefRequestByClientKey :one
SELECT * FROM masterchief_requests WHERE client_key = ?;

-- name: InsertMasterChiefRequest :exec
INSERT INTO masterchief_requests (id, client_key, question_message_id, state, reason, harness, model, created_at, updated_at)
VALUES (?, ?, ?, 'queued', '', ?, ?, ?, ?);

-- name: StartMasterChiefRequest :execrows
UPDATE masterchief_requests
SET state = 'running', reservation_id = sqlc.arg(reservation_id), harness_version = sqlc.arg(harness_version),
    evidence_count = sqlc.arg(evidence_count), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND state = 'queued';

-- name: FinishMasterChiefRequest :execrows
UPDATE masterchief_requests
SET state = sqlc.arg(state), reason = sqlc.arg(reason), answer_message_id = sqlc.narg(answer_message_id),
    updated_at = sqlc.arg(at), finished_at = sqlc.arg(finished_at)
WHERE id = sqlc.arg(id) AND state IN ('queued', 'running');

-- name: InterruptOpenMasterChiefRequests :execrows
UPDATE masterchief_requests
SET state = 'interrupted', reason = sqlc.arg(reason), updated_at = sqlc.arg(at), finished_at = sqlc.arg(finished_at)
WHERE state IN ('queued', 'running');

-- name: ListMasterChiefRequests :many
SELECT * FROM masterchief_requests ORDER BY created_at DESC, id LIMIT sqlc.arg(row_limit);

-- name: DeleteMasterChiefGroupProjectsByProject :exec
DELETE FROM masterchief_group_projects WHERE project_id = ?;
