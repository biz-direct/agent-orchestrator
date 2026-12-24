-- name: InsertMasterChiefConsultation :exec
INSERT INTO masterchief_consultations (id, client_key, question_message_id, recorded, state, epoch, version, payload_hash, expires_at, created_at, updated_at)
VALUES (?, ?, ?, ?, 'prepared', ?, 1, ?, ?, ?, ?);

-- name: InsertMasterChiefConsultTarget :exec
INSERT INTO masterchief_consult_targets (id, consultation_id, position, project_id, project_name, session_id, generation, harness,
    provider_conversation_id, anchor_turn_id, availability, availability_reason, state, reason, observed_at, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetMasterChiefConsultation :one
SELECT * FROM masterchief_consultations WHERE id = ?;

-- name: GetMasterChiefConsultationByClientKey :one
SELECT * FROM masterchief_consultations WHERE client_key = ?;

-- name: ListMasterChiefConsultations :many
SELECT * FROM masterchief_consultations ORDER BY created_at DESC, id DESC LIMIT ?;

-- name: ListMasterChiefConsultationsInState :many
SELECT * FROM masterchief_consultations WHERE state = ? ORDER BY created_at, id;

-- name: ListUnsummarizedMasterChiefConsultations :many
SELECT * FROM masterchief_consultations
WHERE state IN ('closed', 'cancelled') AND summary_message_id = '' AND confirmed_at IS NOT NULL
ORDER BY created_at, id;

-- name: ListMasterChiefConsultTargets :many
SELECT * FROM masterchief_consult_targets WHERE consultation_id = ? ORDER BY position;

-- name: GetMasterChiefConsultTarget :one
SELECT * FROM masterchief_consult_targets WHERE id = ?;

-- name: ConfirmMasterChiefConsultation :execrows
UPDATE masterchief_consultations
SET state = 'open', version = version + 1, recorded = MAX(recorded, sqlc.arg(recorded)),
    deadline_at = sqlc.arg(deadline_at), confirmed_at = sqlc.arg(confirmed_at), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND state = 'prepared' AND version = sqlc.arg(expected_version)
  AND payload_hash = sqlc.arg(payload_hash) AND expires_at > sqlc.arg(now);

-- name: RecordOnlyMasterChiefConsultTargets :exec
UPDATE masterchief_consult_targets
SET state = 'recorded', reason = 'recorded_only', finished_at = sqlc.arg(finished_at), updated_at = sqlc.arg(at)
WHERE consultation_id = sqlc.arg(consultation_id) AND state IN ('prepared', 'held');

-- name: ClosePreparedMasterChiefConsultation :execrows
UPDATE masterchief_consultations
SET state = sqlc.arg(state), reason = sqlc.arg(reason), version = version + 1, closed_at = sqlc.arg(closed_at), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND state = 'prepared';

-- name: EndOpenMasterChiefConsultation :execrows
UPDATE masterchief_consultations
SET state = sqlc.arg(state), reason = sqlc.arg(reason), version = version + 1, updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND state = 'open';

-- name: CancelPendingMasterChiefConsultTargets :exec
UPDATE masterchief_consult_targets
SET state = 'cancelled', reason = sqlc.arg(reason), finished_at = sqlc.arg(finished_at), updated_at = sqlc.arg(at)
WHERE consultation_id = sqlc.arg(consultation_id) AND state IN ('prepared', 'held', 'claimed');

-- name: SummarizeMasterChiefConsultation :execrows
UPDATE masterchief_consultations
SET summary_message_id = sqlc.arg(summary_message_id), state = CASE WHEN state = 'open' THEN 'closed' ELSE state END,
    version = version + 1, closed_at = sqlc.arg(closed_at), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND summary_message_id = '' AND state IN ('open', 'closed', 'cancelled');

-- name: HoldMasterChiefConsultTarget :execrows
UPDATE masterchief_consult_targets
SET state = 'held', reason = sqlc.arg(reason), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND state IN ('prepared', 'held');

-- name: ClaimMasterChiefConsultTarget :execrows
UPDATE masterchief_consult_targets
SET state = 'claimed', reason = '', attempt = attempt + 1, anchor_turn_id = sqlc.arg(anchor_turn_id),
    claimed_at = sqlc.arg(claimed_at), updated_at = sqlc.arg(at)
WHERE masterchief_consult_targets.id = sqlc.arg(id) AND state IN ('prepared', 'held') AND attempt < sqlc.arg(max_attempts)
  AND EXISTS (SELECT 1 FROM masterchief_consultations c WHERE c.id = masterchief_consult_targets.consultation_id AND c.state = 'open');

-- name: ReleaseMasterChiefConsultTarget :execrows
UPDATE masterchief_consult_targets
SET state = 'held', reason = sqlc.arg(reason), reservation_id = '', updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND state = 'claimed';

-- name: SubmitMasterChiefConsultTarget :execrows
UPDATE masterchief_consult_targets
SET state = 'submitted', reservation_id = sqlc.arg(reservation_id), submitted_at = sqlc.arg(submitted_at), updated_at = sqlc.arg(at)
WHERE masterchief_consult_targets.id = sqlc.arg(id) AND state = 'claimed'
  AND EXISTS (SELECT 1 FROM masterchief_consultations c WHERE c.id = masterchief_consult_targets.consultation_id AND c.state = 'open');

-- name: ReopenMasterChiefConsultTarget :execrows
UPDATE masterchief_consult_targets
SET state = 'held', reason = sqlc.arg(reason), reservation_id = '', updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND state = 'submitted';

-- name: TimeOutMasterChiefConsultTarget :execrows
UPDATE masterchief_consult_targets
SET state = 'timed_out', reason = sqlc.arg(reason), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND state = 'submitted';

-- name: AnswerMasterChiefConsultTarget :execrows
UPDATE masterchief_consult_targets
SET state = 'answered', reason = '', answer_message_id = sqlc.arg(answer_message_id),
    late = CASE WHEN state = 'timed_out' THEN 1 ELSE 0 END, finished_at = sqlc.arg(finished_at), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND state IN ('submitted', 'timed_out');

-- name: EndMasterChiefConsultTarget :execrows
UPDATE masterchief_consult_targets
SET state = sqlc.arg(state), reason = sqlc.arg(reason), finished_at = sqlc.arg(finished_at), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND state IN ('prepared', 'held', 'claimed', 'submitted', 'timed_out');

-- name: ListMasterChiefConsultTargetsInState :many
SELECT * FROM masterchief_consult_targets WHERE state = ? ORDER BY created_at, id;

-- name: ExhaustUnsentMasterChiefConsultTargets :execrows
UPDATE masterchief_consult_targets
SET state = 'unanswered', reason = sqlc.arg(reason), reservation_id = '', finished_at = sqlc.arg(finished_at), updated_at = sqlc.arg(at)
WHERE state = 'claimed' AND attempt >= sqlc.arg(max_attempts);

-- name: RetryUnsentMasterChiefConsultTargets :execrows
UPDATE masterchief_consult_targets
SET state = 'prepared', reason = sqlc.arg(reason), reservation_id = '', updated_at = sqlc.arg(at)
WHERE state = 'claimed';
