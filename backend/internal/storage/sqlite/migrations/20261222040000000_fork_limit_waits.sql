-- +goose Up
-- A terminal session whose turn ended on its account's usage limit, and what
-- AO does about it: move it to an account with room or wait for the reset,
-- then tell it to continue. One row per session; state_json holds the
-- domain.LimitWait. active rows are the ones the recovery sweep still acts on.
-- revision grows on every write: the sweep writes only the row it read, so a
-- limit lifecycle records meanwhile is never overwritten.
CREATE TABLE limit_waits (
    session_id TEXT    NOT NULL PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
    active     BOOLEAN NOT NULL DEFAULT 1,
    state_json TEXT    NOT NULL,
    revision   INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX limit_waits_active ON limit_waits(session_id) WHERE active = 1;

-- +goose StatementBegin
CREATE TRIGGER limit_waits_cdc_insert
AFTER INSERT ON limit_waits
BEGIN
    INSERT INTO change_log (project_id, session_id, event_type, payload, created_at)
    SELECT s.project_id, s.id, 'session_updated', json_object('id', s.id, 'conversationId',
        (SELECT id FROM conversations WHERE current_session_id = s.id LIMIT 1)), CURRENT_TIMESTAMP
    FROM sessions s WHERE s.id = NEW.session_id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER limit_waits_cdc_update
AFTER UPDATE ON limit_waits
BEGIN
    INSERT INTO change_log (project_id, session_id, event_type, payload, created_at)
    SELECT s.project_id, s.id, 'session_updated', json_object('id', s.id, 'conversationId',
        (SELECT id FROM conversations WHERE current_session_id = s.id LIMIT 1)), CURRENT_TIMESTAMP
    FROM sessions s WHERE s.id = NEW.session_id;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS limit_waits_cdc_update;
DROP TRIGGER IF EXISTS limit_waits_cdc_insert;
DROP TABLE IF EXISTS limit_waits;
