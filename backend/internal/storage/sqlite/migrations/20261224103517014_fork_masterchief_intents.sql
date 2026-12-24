-- +goose Up
CREATE TABLE masterchief_intents (
    id           TEXT PRIMARY KEY,
    client_key   TEXT NOT NULL UNIQUE,
    kind         TEXT NOT NULL CHECK (kind IN ('instruct', 'wake')),
    state        TEXT NOT NULL CHECK (state IN ('prepared', 'confirmed', 'handed_off', 'uncertain', 'failed', 'cancelled', 'expired', 'stale')),
    reason       TEXT NOT NULL DEFAULT '',
    project_id   TEXT NOT NULL,
    project_name TEXT NOT NULL,
    session_id   TEXT NOT NULL,
    generation   TEXT NOT NULL,
    permissions  TEXT NOT NULL DEFAULT '',
    message_id   TEXT NOT NULL DEFAULT '',
    request_id   TEXT NOT NULL DEFAULT '',
    text         TEXT NOT NULL DEFAULT '',
    payload_hash TEXT NOT NULL,
    wake_kind    TEXT NOT NULL DEFAULT '',
    epoch        INTEGER NOT NULL,
    version      INTEGER NOT NULL CHECK (version > 0),
    receipt      TEXT NOT NULL DEFAULT '',
    expires_at   TIMESTAMP NOT NULL,
    created_at   TIMESTAMP NOT NULL,
    updated_at   TIMESTAMP NOT NULL,
    decided_at   TIMESTAMP,
    finished_at  TIMESTAMP
);

CREATE INDEX idx_masterchief_intents_state ON masterchief_intents (state, created_at);

-- +goose Down
DROP INDEX idx_masterchief_intents_state;
DROP TABLE masterchief_intents;
