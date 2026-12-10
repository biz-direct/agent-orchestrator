-- +goose Up
-- Worker hosts this daemon paired with, and what it placed on them. The
-- scoped credential of each host is kept in an owner-only file, never here.
CREATE TABLE worker_hosts (
    name                TEXT      NOT NULL PRIMARY KEY,
    url                 TEXT      NOT NULL,
    host_id             TEXT      NOT NULL,
    worker_limit        INTEGER   NOT NULL DEFAULT 3 CHECK (worker_limit BETWEEN 1 AND 64),
    retention_days      INTEGER   NOT NULL DEFAULT 30 CHECK (retention_days BETWEEN 1 AND 3650),
    idle_notice_minutes INTEGER   NOT NULL DEFAULT 120 CHECK (idle_notice_minutes BETWEEN 1 AND 10080),
    state               TEXT      NOT NULL DEFAULT 'unknown',
    state_reason        TEXT      NOT NULL DEFAULT '',
    live_workers        INTEGER   NOT NULL DEFAULT 0,
    checked_at          TIMESTAMP,
    added_at            TIMESTAMP NOT NULL
);

CREATE TABLE worker_host_projects (
    host_name         TEXT NOT NULL REFERENCES worker_hosts(name) ON DELETE CASCADE,
    local_project_id  TEXT NOT NULL,
    remote_project_id TEXT NOT NULL,
    PRIMARY KEY (host_name, local_project_id)
);

CREATE TABLE worker_host_sessions (
    host_name         TEXT      NOT NULL REFERENCES worker_hosts(name) ON DELETE CASCADE,
    session_id        TEXT      NOT NULL,
    remote_project_id TEXT      NOT NULL,
    local_project_id  TEXT      NOT NULL,
    display_name      TEXT      NOT NULL DEFAULT '',
    created_at        TIMESTAMP NOT NULL,
    PRIMARY KEY (host_name, session_id)
);

CREATE TABLE worker_host_relayed_reports (
    host_name TEXT NOT NULL REFERENCES worker_hosts(name) ON DELETE CASCADE,
    report_id TEXT NOT NULL,
    PRIMARY KEY (host_name, report_id)
);

-- +goose Down
DROP TABLE IF EXISTS worker_host_relayed_reports;
DROP TABLE IF EXISTS worker_host_sessions;
DROP TABLE IF EXISTS worker_host_projects;
DROP TABLE IF EXISTS worker_hosts;
