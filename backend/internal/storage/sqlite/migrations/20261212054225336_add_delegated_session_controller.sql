-- +goose Up
ALTER TABLE delegated_sessions ADD COLUMN controller_account TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE delegated_sessions DROP COLUMN controller_account;
