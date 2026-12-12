-- +goose Up
ALTER TABLE worker_hosts ADD COLUMN auto_limit TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(auto_limit));

-- +goose Down
ALTER TABLE worker_hosts DROP COLUMN auto_limit;
