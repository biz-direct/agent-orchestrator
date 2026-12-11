-- +goose Up
-- A session another AO daemon (a controller using this one as a worker host)
-- started through the LAN listener. Automatic parking leaves these alone.
CREATE TABLE delegated_sessions (
    session_id TEXT NOT NULL PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE
);

-- +goose Down
DROP TABLE IF EXISTS delegated_sessions;
