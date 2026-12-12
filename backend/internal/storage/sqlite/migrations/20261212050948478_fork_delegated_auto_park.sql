-- +goose Up
ALTER TABLE delegated_sessions ADD COLUMN auto_park_idle_minutes INTEGER NOT NULL DEFAULT 0
    CHECK (auto_park_idle_minutes BETWEEN 0 AND 1440);

-- +goose Down
ALTER TABLE delegated_sessions DROP COLUMN auto_park_idle_minutes;
