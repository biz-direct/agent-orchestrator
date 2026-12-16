-- +goose Up
ALTER TABLE review_run ADD COLUMN routing_decision TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE review_run DROP COLUMN routing_decision;
