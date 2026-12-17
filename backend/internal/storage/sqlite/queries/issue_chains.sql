-- name: InsertIssueChain :execrows
INSERT INTO issue_chains (id, project_id, worker_id, retain_worker, pending, state_json)
VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING;

-- name: GetIssueChain :one
SELECT state_json FROM issue_chains WHERE id = ?;

-- name: ListPendingIssueChains :many
SELECT state_json FROM issue_chains WHERE pending = 1 ORDER BY id;

-- name: UpdateIssueChain :exec
UPDATE issue_chains SET worker_id = ?, retain_worker = ?, reserved_issue = ?, pending = ?, state_json = ? WHERE id = ?;

-- name: RetainedIssueChainWorker :one
SELECT EXISTS(SELECT 1 FROM issue_chains WHERE worker_id = ? AND retain_worker = 1);

-- name: AssignIssueChainTicket :exec
UPDATE sessions SET issue_id = ?, updated_at = ? WHERE id = ?;

-- name: GetIssueChainReservation :one
SELECT worker_id FROM issue_chains WHERE project_id = ? AND reserved_issue = ? AND id <> ?;
