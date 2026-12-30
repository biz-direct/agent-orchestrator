-- name: ListWorkerHosts :many
SELECT * FROM worker_hosts ORDER BY name;

-- name: GetWorkerHost :one
SELECT * FROM worker_hosts WHERE name = sqlc.arg(name);

-- name: InsertWorkerHost :exec
INSERT INTO worker_hosts (name, url, host_id, worker_limit, retention_days, idle_notice_minutes, added_at, auto_limit)
VALUES (sqlc.arg(name), sqlc.arg(url), sqlc.arg(host_id), sqlc.arg(worker_limit), sqlc.arg(retention_days), sqlc.arg(idle_notice_minutes), sqlc.arg(added_at), sqlc.arg(auto_limit));

-- name: UpdateWorkerHostAddress :exec
UPDATE worker_hosts SET url = sqlc.arg(url) WHERE name = sqlc.arg(name);

-- name: UpdateWorkerHostSettings :exec
UPDATE worker_hosts
SET worker_limit = sqlc.arg(worker_limit),
    retention_days = sqlc.arg(retention_days),
    idle_notice_minutes = sqlc.arg(idle_notice_minutes),
    auto_limit = sqlc.arg(auto_limit)
WHERE name = sqlc.arg(name);

-- name: UpdateWorkerHostHealth :exec
UPDATE worker_hosts
SET state = sqlc.arg(state),
    state_reason = sqlc.arg(state_reason),
    live_workers = sqlc.arg(live_workers),
    checked_at = sqlc.arg(checked_at),
    protocol_version = sqlc.arg(protocol_version)
WHERE name = sqlc.arg(name);

-- name: DeleteWorkerHost :execrows
DELETE FROM worker_hosts WHERE name = sqlc.arg(name);

-- name: ListWorkerHostProjects :many
SELECT * FROM worker_host_projects ORDER BY host_name, local_project_id;

-- name: InsertWorkerHostProject :exec
INSERT INTO worker_host_projects (host_name, local_project_id, remote_project_id)
VALUES (sqlc.arg(host_name), sqlc.arg(local_project_id), sqlc.arg(remote_project_id))
ON CONFLICT (host_name, local_project_id) DO NOTHING;

-- name: ListWorkerHostSessions :many
SELECT * FROM worker_host_sessions ORDER BY host_name, created_at, session_id;

-- name: InsertWorkerHostSession :exec
INSERT INTO worker_host_sessions (host_name, session_id, remote_project_id, local_project_id, display_name, created_at, pool_choice, routing_decision, account_key)
VALUES (sqlc.arg(host_name), sqlc.arg(session_id), sqlc.arg(remote_project_id), sqlc.arg(local_project_id), sqlc.arg(display_name), sqlc.arg(created_at), sqlc.arg(pool_choice), sqlc.arg(routing_decision), sqlc.arg(account_key))
ON CONFLICT (host_name, session_id) DO NOTHING;

-- name: ListWorkerHostRelayedReports :many
SELECT report_id FROM worker_host_relayed_reports WHERE host_name = sqlc.arg(host_name) ORDER BY report_id;

-- name: InsertWorkerHostRelayedReport :exec
INSERT INTO worker_host_relayed_reports (host_name, report_id)
VALUES (sqlc.arg(host_name), sqlc.arg(report_id))
ON CONFLICT (host_name, report_id) DO NOTHING;

-- name: DeleteWorkerHostRelayedReport :exec
DELETE FROM worker_host_relayed_reports WHERE host_name = sqlc.arg(host_name) AND report_id = sqlc.arg(report_id);

-- name: RecordRemovedWorkerHostSessions :exec
INSERT INTO removed_worker_host_sessions (session_id, host_name, removed_at)
SELECT w.session_id, w.host_name, sqlc.arg(removed_at) FROM worker_host_sessions w WHERE w.host_name = sqlc.arg(host_name)
ON CONFLICT (session_id) DO UPDATE SET host_name = excluded.host_name, removed_at = excluded.removed_at;

-- name: GetRemovedWorkerHostSession :one
SELECT session_id, host_name, removed_at FROM removed_worker_host_sessions WHERE session_id = sqlc.arg(session_id);

-- name: ForgetRemovedWorkerHostSession :exec
DELETE FROM removed_worker_host_sessions WHERE session_id = sqlc.arg(session_id);

-- name: UpdateWorkerHostAutoUpdate :exec
UPDATE worker_hosts SET auto_update = sqlc.narg(auto_update) WHERE name = sqlc.arg(name);

-- name: RecordWorkerHostUpdated :exec
UPDATE worker_hosts
SET last_updated_at = sqlc.arg(last_updated_at),
    last_updated_to = sqlc.arg(last_updated_to)
WHERE name = sqlc.arg(name);

-- name: GetWorkerHostDefaults :one
SELECT * FROM worker_host_defaults WHERE id = 1;

-- name: UpdateWorkerHostDefaults :exec
UPDATE worker_host_defaults SET auto_update = sqlc.arg(auto_update) WHERE id = 1;
