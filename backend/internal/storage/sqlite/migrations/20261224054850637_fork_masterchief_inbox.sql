-- +goose Up
CREATE TABLE masterchief_inbox_items (
    id            TEXT PRIMARY KEY,
    project_id    TEXT NOT NULL,
    session_id    TEXT NOT NULL,
    revision      TEXT NOT NULL,
    report_state  TEXT NOT NULL,
    category      TEXT NOT NULL CHECK (category IN ('urgent', 'decision', 'informational', 'background')),
    state         TEXT NOT NULL CHECK (state IN ('open', 'acknowledged', 'snoozed', 'resolved')),
    snooze_until  TIMESTAMP,
    explanation   TEXT NOT NULL DEFAULT '',
    version       INTEGER NOT NULL CHECK (version > 0),
    source_at     TIMESTAMP NOT NULL,
    first_seen_at TIMESTAMP NOT NULL,
    updated_at    TIMESTAMP NOT NULL,
    resolved_at   TIMESTAMP,
    UNIQUE (project_id, session_id),
    CHECK ((state = 'snoozed') = (snooze_until IS NOT NULL))
);

-- +goose Down
DROP TABLE masterchief_inbox_items;
