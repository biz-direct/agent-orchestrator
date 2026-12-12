-- +goose Up
-- Workers of a worker host this computer removed, so a later get or restore of
-- one can say its server was removed instead of not knowing the id.
CREATE TABLE removed_worker_host_sessions (
    session_id TEXT      NOT NULL PRIMARY KEY,
    host_name  TEXT      NOT NULL,
    removed_at TIMESTAMP NOT NULL
);

-- +goose Down
DROP TABLE IF EXISTS removed_worker_host_sessions;
