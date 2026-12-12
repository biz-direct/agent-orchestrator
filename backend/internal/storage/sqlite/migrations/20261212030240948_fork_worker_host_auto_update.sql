-- +goose Up
-- Keeping servers on this computer's release. auto_update is a server's own
-- choice: NULL follows the global default, 0 off, 1 on. last_updated_at and
-- last_updated_to are the last update that succeeded, whoever started it.
ALTER TABLE worker_hosts ADD COLUMN auto_update INTEGER CHECK (auto_update IN (0, 1));
ALTER TABLE worker_hosts ADD COLUMN last_updated_at TIMESTAMP;
ALTER TABLE worker_hosts ADD COLUMN last_updated_to TEXT NOT NULL DEFAULT '';

-- The global default, off until switched on.
CREATE TABLE worker_host_defaults (
    id          INTEGER PRIMARY KEY CHECK (id = 1),
    auto_update INTEGER NOT NULL DEFAULT 0 CHECK (auto_update IN (0, 1))
);
INSERT INTO worker_host_defaults (id, auto_update) VALUES (1, 0);

-- +goose Down
DROP TABLE IF EXISTS worker_host_defaults;
ALTER TABLE worker_hosts DROP COLUMN last_updated_to;
ALTER TABLE worker_hosts DROP COLUMN last_updated_at;
ALTER TABLE worker_hosts DROP COLUMN auto_update;
