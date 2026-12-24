-- +goose Up
CREATE TABLE masterchief_decisions (
    id                    TEXT PRIMARY KEY,
    request_id            TEXT NOT NULL,
    action                TEXT NOT NULL,
    allowed               INTEGER NOT NULL CHECK (allowed IN (0, 1)),
    reason                TEXT NOT NULL,
    caller_kind           TEXT NOT NULL,
    epoch                 INTEGER NOT NULL,
    egress_provider       TEXT NOT NULL DEFAULT '',
    egress_evidence_count INTEGER NOT NULL DEFAULT 0,
    created_at            TIMESTAMP NOT NULL
);

CREATE INDEX idx_masterchief_decisions_created ON masterchief_decisions(created_at, id);

-- +goose Down
DROP TABLE masterchief_decisions;
