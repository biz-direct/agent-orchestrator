-- +goose Up
-- The mirror of each remote worker: the worker host's own view of the
-- session, when it was last read, and whether the host no longer has it.
ALTER TABLE worker_host_sessions ADD COLUMN snapshot TEXT NOT NULL DEFAULT '';
ALTER TABLE worker_host_sessions ADD COLUMN synced_at TIMESTAMP;
ALTER TABLE worker_host_sessions ADD COLUMN gone INTEGER NOT NULL DEFAULT 0;
-- Not unique: workers recorded before host projects carried the host's name
-- can share a session id across hosts, and must not stop the upgrade.
CREATE INDEX idx_worker_host_sessions_session_id ON worker_host_sessions(session_id);

-- +goose Down
DROP INDEX IF EXISTS idx_worker_host_sessions_session_id;
ALTER TABLE worker_host_sessions DROP COLUMN gone;
ALTER TABLE worker_host_sessions DROP COLUMN synced_at;
ALTER TABLE worker_host_sessions DROP COLUMN snapshot;
