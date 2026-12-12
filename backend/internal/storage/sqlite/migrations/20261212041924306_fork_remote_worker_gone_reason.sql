-- +goose Up
-- Why a remote worker is gone when the host did not just drop it, such as a
-- reset of the host's copy of its project.
ALTER TABLE worker_host_sessions ADD COLUMN gone_reason TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE worker_host_sessions DROP COLUMN gone_reason;
