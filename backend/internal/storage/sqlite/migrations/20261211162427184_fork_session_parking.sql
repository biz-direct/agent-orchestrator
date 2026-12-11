-- +goose Up
-- A worker AO stopped on purpose, keeping what it needs to resume its exact
-- conversation. launch is the runtime launch (terminal) or controller
-- generation (Chat) that was stopped: a later launch makes the fact stale.
CREATE TABLE session_parking (
    session_id       TEXT      NOT NULL PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
    parked_at        TIMESTAMP NOT NULL,
    reason           TEXT      NOT NULL,
    note             TEXT      NOT NULL DEFAULT '',
    launch           TEXT      NOT NULL DEFAULT '',
    wake_failed_at   TIMESTAMP,
    wake_error       TEXT      NOT NULL DEFAULT '',
    pending_messages TEXT      NOT NULL DEFAULT '[]'
);

-- +goose StatementBegin
CREATE TRIGGER session_parking_cdc_insert
AFTER INSERT ON session_parking
BEGIN
    INSERT INTO change_log (project_id, session_id, event_type, payload, created_at)
    SELECT s.project_id, s.id, 'session_updated', json_object('id', s.id, 'conversationId',
        (SELECT id FROM conversations WHERE current_session_id = s.id LIMIT 1)), CURRENT_TIMESTAMP
    FROM sessions s WHERE s.id = NEW.session_id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER session_parking_cdc_update
AFTER UPDATE ON session_parking
BEGIN
    INSERT INTO change_log (project_id, session_id, event_type, payload, created_at)
    SELECT s.project_id, s.id, 'session_updated', json_object('id', s.id, 'conversationId',
        (SELECT id FROM conversations WHERE current_session_id = s.id LIMIT 1)), CURRENT_TIMESTAMP
    FROM sessions s WHERE s.id = NEW.session_id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER session_parking_cdc_delete
AFTER DELETE ON session_parking
BEGIN
    INSERT INTO change_log (project_id, session_id, event_type, payload, created_at)
    SELECT s.project_id, s.id, 'session_updated', json_object('id', s.id, 'conversationId',
        (SELECT id FROM conversations WHERE current_session_id = s.id LIMIT 1)), CURRENT_TIMESTAMP
    FROM sessions s WHERE s.id = OLD.session_id;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS session_parking_cdc_delete;
DROP TRIGGER IF EXISTS session_parking_cdc_update;
DROP TRIGGER IF EXISTS session_parking_cdc_insert;
DROP TABLE IF EXISTS session_parking;
