-- +goose Up
-- Fork setting, on by default: idle and finished workers are parked.
ALTER TABLE app_settings ADD COLUMN auto_park INTEGER NOT NULL DEFAULT 1
    CHECK (auto_park IN (0, 1));
ALTER TABLE app_settings ADD COLUMN auto_park_idle_minutes INTEGER NOT NULL DEFAULT 15
    CHECK (auto_park_idle_minutes >= 1);

-- +goose Down
ALTER TABLE app_settings DROP COLUMN auto_park_idle_minutes;
ALTER TABLE app_settings DROP COLUMN auto_park;
