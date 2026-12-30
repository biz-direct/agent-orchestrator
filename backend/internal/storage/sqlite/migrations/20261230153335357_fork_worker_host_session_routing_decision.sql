-- +goose Up
-- The Smart Routing decision that chose a server worker's start, as JSON; empty otherwise.
ALTER TABLE worker_host_sessions ADD COLUMN routing_decision TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE worker_host_sessions DROP COLUMN routing_decision;
