-- +goose Up
CREATE TABLE masterchief_identity (
    id             INTEGER PRIMARY KEY CHECK (id = 1),
    chief_id       TEXT NOT NULL UNIQUE,
    home_thread_id TEXT NOT NULL UNIQUE,
    active         INTEGER NOT NULL CHECK (active IN (0, 1)),
    epoch          INTEGER NOT NULL CHECK (epoch > 0),
    version        INTEGER NOT NULL CHECK (version > 0),
    activated_at   TIMESTAMP,
    paused_at      TIMESTAMP,
    created_at     TIMESTAMP NOT NULL,
    updated_at     TIMESTAMP NOT NULL
);

-- +goose Down
DROP TABLE masterchief_identity;
