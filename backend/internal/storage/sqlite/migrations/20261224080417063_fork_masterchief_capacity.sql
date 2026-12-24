-- +goose Up
CREATE TABLE masterchief_capacity (
    id                  INTEGER PRIMARY KEY CHECK (id = 1),
    max_concurrent      INTEGER NOT NULL CHECK (max_concurrent BETWEEN 1 AND 3),
    window_units        INTEGER NOT NULL CHECK (window_units BETWEEN 1 AND 100),
    window_seconds      INTEGER NOT NULL CHECK (window_seconds BETWEEN 300 AND 86400),
    spend_ceiling_cents INTEGER CHECK (spend_ceiling_cents IS NULL OR spend_ceiling_cents >= 0),
    version             INTEGER NOT NULL CHECK (version > 0),
    updated_at          TIMESTAMP NOT NULL
);

CREATE TABLE masterchief_reservations (
    id            TEXT PRIMARY KEY,
    request_key   TEXT NOT NULL UNIQUE,
    purpose       TEXT NOT NULL,
    units         INTEGER NOT NULL CHECK (units > 0),
    state         TEXT NOT NULL CHECK (state IN ('held', 'running', 'settled', 'released', 'uncertain')),
    epoch         INTEGER NOT NULL,
    window_start  TIMESTAMP NOT NULL,
    usage_known   INTEGER NOT NULL DEFAULT 0 CHECK (usage_known IN (0, 1)),
    input_tokens  INTEGER,
    output_tokens INTEGER,
    reason        TEXT NOT NULL DEFAULT '',
    created_at    TIMESTAMP NOT NULL,
    started_at    TIMESTAMP,
    finished_at   TIMESTAMP,
    updated_at    TIMESTAMP NOT NULL
);

CREATE INDEX idx_masterchief_reservations_state ON masterchief_reservations(state, created_at);
CREATE INDEX idx_masterchief_reservations_window ON masterchief_reservations(window_start);

-- +goose Down
DROP TABLE masterchief_reservations;
DROP TABLE masterchief_capacity;
