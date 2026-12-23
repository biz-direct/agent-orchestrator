-- +goose Up
ALTER TABLE delegated_sessions ADD COLUMN account_handoff INTEGER
    CHECK (account_handoff IS NULL OR account_handoff IN (0, 1));

-- +goose Down
ALTER TABLE delegated_sessions DROP COLUMN account_handoff;
