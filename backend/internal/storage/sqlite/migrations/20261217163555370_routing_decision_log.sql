-- +goose Up
CREATE TABLE routing_decision_log (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    decision_ns INTEGER NOT NULL,
    remote_session_id TEXT,
    decision_json TEXT NOT NULL,
    prompt TEXT NOT NULL,
    outcome TEXT,
    UNIQUE (project_id, remote_session_id)
);
CREATE INDEX routing_decision_log_recent ON routing_decision_log (project_id, decision_ns DESC, id DESC);

-- +goose StatementBegin
CREATE TRIGGER routing_decision_log_prune AFTER INSERT ON routing_decision_log
BEGIN
    DELETE FROM routing_decision_log
    WHERE id IN (
        SELECT id FROM routing_decision_log WHERE project_id = NEW.project_id
        ORDER BY decision_ns DESC, id DESC LIMIT -1 OFFSET 1000
    );
END;
-- +goose StatementEnd

-- +goose Down
DROP TABLE routing_decision_log;
