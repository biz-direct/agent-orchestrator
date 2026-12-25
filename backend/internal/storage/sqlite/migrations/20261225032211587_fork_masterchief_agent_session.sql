-- +goose Up
ALTER TABLE masterchief_identity ADD COLUMN session_id TEXT;

CREATE TABLE masterchief_projects (
    project_id TEXT PRIMARY KEY,
    added_at   TIMESTAMP NOT NULL
);

-- +goose Down
DROP TABLE masterchief_projects;
ALTER TABLE masterchief_identity DROP COLUMN session_id;
