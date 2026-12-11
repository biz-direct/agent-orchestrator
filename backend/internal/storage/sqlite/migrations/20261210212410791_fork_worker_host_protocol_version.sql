-- +goose Up
-- The worker-host protocol each host last announced; 0 when it announced none.
ALTER TABLE worker_hosts ADD COLUMN protocol_version INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE worker_hosts DROP COLUMN protocol_version;
