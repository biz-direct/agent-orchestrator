-- +goose Up
ALTER TABLE sessions ADD COLUMN routing_decision TEXT NOT NULL DEFAULT ''
    CHECK (routing_decision = '' OR json_valid(routing_decision));

-- +goose Down
ALTER TABLE sessions DROP COLUMN routing_decision;
