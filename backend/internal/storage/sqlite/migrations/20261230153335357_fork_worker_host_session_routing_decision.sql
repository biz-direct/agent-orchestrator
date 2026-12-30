-- +goose Up
-- The Smart Routing decision that chose a server worker's start, as JSON; empty otherwise.
ALTER TABLE worker_host_sessions ADD COLUMN routing_decision TEXT NOT NULL DEFAULT '';
-- The subscription (provider and email) of the server account the worker started on; empty when unknown.
ALTER TABLE worker_host_sessions ADD COLUMN account_key TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE worker_host_sessions DROP COLUMN account_key;
ALTER TABLE worker_host_sessions DROP COLUMN routing_decision;
