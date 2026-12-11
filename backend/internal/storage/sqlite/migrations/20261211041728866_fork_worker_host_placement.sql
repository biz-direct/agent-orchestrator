-- +goose Up
-- Where development work runs. project_id '' is the global default; no row for
-- a project means it follows the global default. A NULL host means this
-- computer, so removing a host sends everything that named it back here.
CREATE TABLE worker_host_placement (
    project_id TEXT NOT NULL PRIMARY KEY,
    host_name  TEXT REFERENCES worker_hosts(name) ON DELETE SET NULL
);

-- +goose Down
DROP TABLE IF EXISTS worker_host_placement;
