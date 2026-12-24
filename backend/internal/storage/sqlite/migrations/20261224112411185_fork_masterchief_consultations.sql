-- +goose Up
CREATE TABLE masterchief_consultations (
    id                  TEXT PRIMARY KEY,
    client_key          TEXT NOT NULL UNIQUE,
    question_message_id TEXT NOT NULL,
    recorded            INTEGER NOT NULL DEFAULT 0 CHECK (recorded IN (0, 1)),
    state               TEXT NOT NULL CHECK (state IN ('prepared', 'open', 'closed', 'cancelled', 'expired')),
    reason              TEXT NOT NULL DEFAULT '',
    epoch               INTEGER NOT NULL,
    version             INTEGER NOT NULL CHECK (version > 0),
    payload_hash        TEXT NOT NULL,
    expires_at          TIMESTAMP NOT NULL,
    deadline_at         TIMESTAMP,
    summary_message_id  TEXT NOT NULL DEFAULT '',
    created_at          TIMESTAMP NOT NULL,
    updated_at          TIMESTAMP NOT NULL,
    confirmed_at        TIMESTAMP,
    closed_at           TIMESTAMP
);

CREATE INDEX idx_masterchief_consultations_state ON masterchief_consultations (state, created_at);

CREATE TABLE masterchief_consult_targets (
    id                       TEXT PRIMARY KEY,
    consultation_id          TEXT NOT NULL REFERENCES masterchief_consultations (id) ON DELETE CASCADE,
    position                 INTEGER NOT NULL,
    project_id               TEXT NOT NULL,
    project_name             TEXT NOT NULL,
    session_id               TEXT NOT NULL DEFAULT '',
    generation               TEXT NOT NULL DEFAULT '',
    harness                  TEXT NOT NULL DEFAULT '',
    provider_conversation_id TEXT NOT NULL DEFAULT '',
    anchor_turn_id           TEXT NOT NULL DEFAULT '',
    availability             TEXT NOT NULL,
    availability_reason      TEXT NOT NULL DEFAULT '',
    state                    TEXT NOT NULL CHECK (state IN ('prepared', 'held', 'claimed', 'submitted', 'timed_out', 'answered',
                                 'unanswered', 'unavailable', 'unsupported', 'recorded', 'failed', 'cancelled', 'uncertain')),
    reason                   TEXT NOT NULL DEFAULT '',
    attempt                  INTEGER NOT NULL DEFAULT 0,
    reservation_id           TEXT NOT NULL DEFAULT '',
    answer_message_id        TEXT NOT NULL DEFAULT '',
    late                     INTEGER NOT NULL DEFAULT 0 CHECK (late IN (0, 1)),
    observed_at              TIMESTAMP NOT NULL,
    claimed_at               TIMESTAMP,
    submitted_at             TIMESTAMP,
    finished_at              TIMESTAMP,
    created_at               TIMESTAMP NOT NULL,
    updated_at               TIMESTAMP NOT NULL,
    UNIQUE (consultation_id, project_id),
    UNIQUE (consultation_id, position)
);

CREATE TABLE masterchief_messages_next (
    id              TEXT PRIMARY KEY,
    thread_id       TEXT NOT NULL,
    sequence        INTEGER NOT NULL CHECK (sequence > 0),
    author_kind     TEXT NOT NULL CHECK (author_kind IN ('operator', 'chief', 'project')),
    author_id       TEXT NOT NULL,
    author_label    TEXT NOT NULL,
    client_key      TEXT NOT NULL,
    reply_to_id     TEXT,
    channel         TEXT NOT NULL,
    text            TEXT NOT NULL,
    created_at      TIMESTAMP NOT NULL,
    claims_json     TEXT,
    provenance_json TEXT,
    UNIQUE (thread_id, sequence),
    UNIQUE (thread_id, author_kind, author_id, client_key)
);

INSERT INTO masterchief_messages_next (id, thread_id, sequence, author_kind, author_id, author_label, client_key, reply_to_id, channel, text, created_at, claims_json)
SELECT id, thread_id, sequence, author_kind, author_id, author_label, client_key, reply_to_id, channel, text, created_at, claims_json
FROM masterchief_messages;

DROP TABLE masterchief_messages;

ALTER TABLE masterchief_messages_next RENAME TO masterchief_messages;

-- +goose Down
CREATE TABLE masterchief_messages_prev (
    id           TEXT PRIMARY KEY,
    thread_id    TEXT NOT NULL,
    sequence     INTEGER NOT NULL CHECK (sequence > 0),
    author_kind  TEXT NOT NULL CHECK (author_kind IN ('operator', 'chief')),
    author_id    TEXT NOT NULL,
    author_label TEXT NOT NULL,
    client_key   TEXT NOT NULL,
    reply_to_id  TEXT,
    channel      TEXT NOT NULL,
    text         TEXT NOT NULL,
    created_at   TIMESTAMP NOT NULL,
    claims_json  TEXT,
    UNIQUE (thread_id, sequence),
    UNIQUE (thread_id, author_kind, author_id, client_key)
);

INSERT INTO masterchief_messages_prev (id, thread_id, sequence, author_kind, author_id, author_label, client_key, reply_to_id, channel, text, created_at, claims_json)
SELECT id, thread_id, sequence, author_kind, author_id, author_label, client_key, reply_to_id, channel, text, created_at, claims_json
FROM masterchief_messages WHERE author_kind <> 'project';

DROP TABLE masterchief_messages;

ALTER TABLE masterchief_messages_prev RENAME TO masterchief_messages;

DROP TABLE masterchief_consult_targets;

DROP TABLE masterchief_consultations;
