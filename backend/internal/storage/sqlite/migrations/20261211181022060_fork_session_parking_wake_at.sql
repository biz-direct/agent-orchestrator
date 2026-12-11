-- +goose Up
-- When a daemon sweep wakes the parked worker and delivers its note; NULL when
-- the worker waits for something else to wake it.
ALTER TABLE session_parking ADD COLUMN wake_at TIMESTAMP;

-- +goose Down
ALTER TABLE session_parking DROP COLUMN wake_at;
