-- +goose Up
CREATE TABLE masterchief_setup (
    id            INTEGER PRIMARY KEY CHECK (id = 1),
    step          TEXT NOT NULL CHECK (step IN ('discovery', 'goals', 'quiet_hours', 'landing', 'history', 'groups', 'done')),
    goals         TEXT NOT NULL DEFAULT '',
    quiet_start   TEXT,
    quiet_end     TEXT,
    landing       TEXT NOT NULL CHECK (landing IN ('unchanged', 'masterchief')),
    history_scope TEXT NOT NULL CHECK (history_scope IN ('active')),
    skipped_at    TIMESTAMP,
    completed_at  TIMESTAMP,
    version       INTEGER NOT NULL CHECK (version > 0),
    updated_at    TIMESTAMP NOT NULL
);

CREATE TABLE masterchief_groups (
    id           TEXT PRIMARY KEY,
    proposal_key TEXT NOT NULL UNIQUE,
    name         TEXT NOT NULL,
    state        TEXT NOT NULL CHECK (state IN ('accepted', 'rejected')),
    decided_at   TIMESTAMP NOT NULL
);

CREATE TABLE masterchief_group_projects (
    group_id      TEXT NOT NULL REFERENCES masterchief_groups (id) ON DELETE CASCADE,
    project_id    TEXT NOT NULL,
    registered_at TIMESTAMP NOT NULL,
    PRIMARY KEY (group_id, project_id)
);

CREATE TABLE masterchief_chair (
    id               INTEGER PRIMARY KEY CHECK (id = 1),
    harness          TEXT NOT NULL,
    model            TEXT NOT NULL,
    consent_provider TEXT,
    consent_at       TIMESTAMP,
    version          INTEGER NOT NULL CHECK (version > 0),
    updated_at       TIMESTAMP NOT NULL
);

CREATE TABLE masterchief_certifications (
    harness         TEXT NOT NULL,
    harness_version TEXT NOT NULL,
    ao_version      TEXT NOT NULL,
    passed          INTEGER NOT NULL CHECK (passed IN (0, 1)),
    detail          TEXT NOT NULL,
    checked_at      TIMESTAMP NOT NULL,
    PRIMARY KEY (harness, harness_version, ao_version)
);

CREATE TABLE masterchief_requests (
    id                  TEXT PRIMARY KEY,
    client_key          TEXT NOT NULL UNIQUE,
    question_message_id TEXT NOT NULL,
    state               TEXT NOT NULL CHECK (state IN ('queued', 'running', 'answered', 'failed', 'cancelled', 'interrupted', 'refused')),
    reason              TEXT NOT NULL DEFAULT '',
    reservation_id      TEXT,
    answer_message_id   TEXT,
    harness             TEXT NOT NULL,
    model               TEXT NOT NULL,
    harness_version     TEXT NOT NULL DEFAULT '',
    evidence_count      INTEGER NOT NULL DEFAULT 0,
    created_at          TIMESTAMP NOT NULL,
    updated_at          TIMESTAMP NOT NULL,
    finished_at         TIMESTAMP
);

CREATE INDEX idx_masterchief_requests_state ON masterchief_requests (state, created_at);

ALTER TABLE masterchief_messages ADD COLUMN claims_json TEXT;

-- +goose Down
ALTER TABLE masterchief_messages DROP COLUMN claims_json;
DROP INDEX idx_masterchief_requests_state;
DROP TABLE masterchief_requests;
DROP TABLE masterchief_certifications;
DROP TABLE masterchief_chair;
DROP TABLE masterchief_group_projects;
DROP TABLE masterchief_groups;
DROP TABLE masterchief_setup;
