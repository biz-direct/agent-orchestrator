-- name: ListWorkerHostPlacements :many
SELECT * FROM worker_host_placement ORDER BY project_id;

-- name: UpsertWorkerHostPlacement :exec
INSERT INTO worker_host_placement (project_id, host_name)
VALUES (sqlc.arg(project_id), sqlc.narg(host_name))
ON CONFLICT (project_id) DO UPDATE SET host_name = excluded.host_name;

-- name: DeleteWorkerHostPlacement :exec
DELETE FROM worker_host_placement WHERE project_id = sqlc.arg(project_id);
