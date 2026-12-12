-- +goose Up
-- A placement whose host is NULL and that has pool rows runs on the
-- least-loaded server of its pool. Removing a host drops it from every pool;
-- an empty pool means this computer.
CREATE TABLE worker_host_placement_pool (
    project_id TEXT NOT NULL REFERENCES worker_host_placement(project_id) ON DELETE CASCADE,
    host_name  TEXT NOT NULL REFERENCES worker_hosts(name) ON DELETE CASCADE,
    PRIMARY KEY (project_id, host_name)
);
-- The pool choice that put a worker on its server, as JSON; empty otherwise.
ALTER TABLE worker_host_sessions ADD COLUMN pool_choice TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE worker_host_sessions DROP COLUMN pool_choice;
DROP TABLE IF EXISTS worker_host_placement_pool;
