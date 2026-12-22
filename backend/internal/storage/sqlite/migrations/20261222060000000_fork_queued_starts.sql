-- +goose Up
-- A worker start that Smart Routing refused because every eligible account
-- was used up, kept to begin by itself once one has room. state_json holds the
-- domain.QueuedStart; request_json the request it replays, cleared once it
-- ends. There is no foreign key to projects: a removed project must still be
-- seen, so the start ends as cancelled with a reason instead of vanishing.
-- revision grows on every write; writes are made at the revision read.
CREATE TABLE queued_starts (
    id                TEXT    NOT NULL PRIMARY KEY,
    project_id        TEXT    NOT NULL,
    client_request_id TEXT    NOT NULL DEFAULT '',
    active            BOOLEAN NOT NULL DEFAULT 1,
    dismissed         BOOLEAN NOT NULL DEFAULT 0,
    state_json        TEXT    NOT NULL,
    request_json      TEXT    NOT NULL DEFAULT '',
    revision          INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX queued_starts_active ON queued_starts(project_id) WHERE active = 1;
CREATE UNIQUE INDEX queued_starts_client_request ON queued_starts(client_request_id) WHERE client_request_id <> '';

-- +goose Down
DROP TABLE IF EXISTS queued_starts;
