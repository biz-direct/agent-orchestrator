-- +goose Up
-- Fork setting, on by default: under critical memory pressure idle workers
-- are parked, longest-idle first.
ALTER TABLE app_settings ADD COLUMN auto_park_pressure INTEGER NOT NULL DEFAULT 1
    CHECK (auto_park_pressure IN (0, 1));

-- +goose Down
ALTER TABLE app_settings DROP COLUMN auto_park_pressure;
