-- +goose Up
CREATE TABLE chat_threads (
    thread_id      text PRIMARY KEY,
    channel_id     text        NOT NULL,
    starter_id     text        NOT NULL,
    pending_events text[]      NOT NULL DEFAULT '{}',
    created_at     timestamptz NOT NULL DEFAULT now(),
    closed_at      timestamptz
);
CREATE INDEX requests_thread ON requests (thread_id) WHERE thread_id <> '';
CREATE INDEX conversations_channel ON conversations (channel_id, last_activity_at DESC);

-- +goose Down
DROP INDEX conversations_channel;
DROP INDEX requests_thread;
DROP TABLE chat_threads;
