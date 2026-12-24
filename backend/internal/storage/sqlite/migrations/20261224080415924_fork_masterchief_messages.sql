-- +goose Up
CREATE TABLE masterchief_messages (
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
    UNIQUE (thread_id, sequence),
    UNIQUE (thread_id, author_kind, author_id, client_key)
);

-- +goose Down
DROP TABLE masterchief_messages;
