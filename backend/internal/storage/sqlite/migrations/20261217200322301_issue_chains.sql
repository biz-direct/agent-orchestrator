-- +goose Up
CREATE TABLE issue_chains (
    id TEXT PRIMARY KEY NOT NULL,
    project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    worker_id TEXT NOT NULL,
    retain_worker BOOLEAN NOT NULL DEFAULT 0,
    reserved_issue INTEGER NOT NULL DEFAULT 0,
    pending BOOLEAN NOT NULL DEFAULT 1,
    state_json TEXT NOT NULL
);
CREATE INDEX issue_chains_project ON issue_chains(project_id);
CREATE UNIQUE INDEX issue_chains_retained_worker ON issue_chains(worker_id) WHERE retain_worker = 1;
CREATE UNIQUE INDEX issue_chains_reservation ON issue_chains(project_id, reserved_issue) WHERE reserved_issue > 0;
CREATE INDEX issue_chains_pending ON issue_chains(id) WHERE pending = 1;

-- +goose Down
DROP TABLE issue_chains;
