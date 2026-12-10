-- +goose Up
-- Fork setting, off by default: no next-message suggestion is generated.
ALTER TABLE app_settings ADD COLUMN suggest_next_message INTEGER NOT NULL DEFAULT 0
    CHECK (suggest_next_message IN (0, 1));

-- +goose Down
ALTER TABLE app_settings DROP COLUMN suggest_next_message;
