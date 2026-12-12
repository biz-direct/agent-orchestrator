-- name: ListWorkerHostPlacements :many
SELECT * FROM worker_host_placement ORDER BY project_id;

-- name: UpsertWorkerHostPlacement :exec
INSERT INTO worker_host_placement (project_id, host_name)
VALUES (sqlc.arg(project_id), sqlc.narg(host_name))
ON CONFLICT (project_id) DO UPDATE SET host_name = excluded.host_name;

-- name: DeleteWorkerHostPlacement :exec
DELETE FROM worker_host_placement WHERE project_id = sqlc.arg(project_id);

-- name: ListWorkerHostPlacementPools :many
SELECT * FROM worker_host_placement_pool ORDER BY project_id, host_name;

-- name: DeleteWorkerHostPlacementPool :exec
DELETE FROM worker_host_placement_pool WHERE project_id = sqlc.arg(project_id);

-- name: InsertWorkerHostPlacementPoolHost :exec
INSERT INTO worker_host_placement_pool (project_id, host_name)
VALUES (sqlc.arg(project_id), sqlc.arg(host_name))
ON CONFLICT (project_id, host_name) DO NOTHING;
