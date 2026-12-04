-- +goose Up
CREATE TABLE users (
    discord_id       text PRIMARY KEY,
    display_name     text        NOT NULL DEFAULT '',
    seerr_user_id    integer     NOT NULL DEFAULT 0,
    jellyfin_user_id text        NOT NULL DEFAULT '',
    linked_at        timestamptz,
    linked_by        text        NOT NULL DEFAULT '',
    created_at       timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE requests (
    id                uuid PRIMARY KEY,
    kind              text             NOT NULL,
    requester_id      text             NOT NULL,
    title             text             NOT NULL,
    year              text             NOT NULL DEFAULT '',
    poster_url        text             NOT NULL DEFAULT '',
    tmdb_id           integer          NOT NULL DEFAULT 0,
    tvdb_id           integer          NOT NULL DEFAULT 0,
    book_id           text             NOT NULL DEFAULT '',
    seasons           integer[]        NOT NULL DEFAULT '{}',
    seerr_request_id  integer          NOT NULL DEFAULT 0,
    arr_id            integer          NOT NULL DEFAULT 0,
    shelfmark_task_id text             NOT NULL DEFAULT '',
    stage             text             NOT NULL,
    detail            text             NOT NULL DEFAULT '',
    app               text             NOT NULL DEFAULT '',
    progress          double precision,
    eta               timestamptz,
    thread_channel_id text             NOT NULL DEFAULT '',
    thread_id         text             NOT NULL DEFAULT '',
    card_message_id   text             NOT NULL DEFAULT '',
    render_hash       text             NOT NULL DEFAULT '',
    last_edit_at      timestamptz,
    notified          boolean          NOT NULL DEFAULT false,
    created_at        timestamptz      NOT NULL DEFAULT now(),
    updated_at        timestamptz      NOT NULL DEFAULT now(),
    done_at           timestamptz
);
CREATE INDEX requests_open ON requests (created_at) WHERE done_at IS NULL;
CREATE INDEX requests_requester ON requests (requester_id, created_at);
CREATE INDEX requests_seerr ON requests (seerr_request_id) WHERE seerr_request_id <> 0;
CREATE INDEX requests_tmdb ON requests (tmdb_id) WHERE tmdb_id <> 0;

CREATE TABLE follows (
    discord_id   text        NOT NULL,
    subject_kind text        NOT NULL,
    subject_ref  text        NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (discord_id, subject_kind, subject_ref)
);

CREATE TABLE jobs (
    id           bigserial PRIMARY KEY,
    kind         text        NOT NULL,
    request_id   uuid,
    payload      jsonb       NOT NULL DEFAULT '{}',
    attempts     integer     NOT NULL DEFAULT 0,
    run_after    timestamptz NOT NULL DEFAULT now(),
    leased_until timestamptz,
    last_error   text        NOT NULL DEFAULT '',
    done_at      timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX jobs_due ON jobs (run_after) WHERE done_at IS NULL;

CREATE TABLE pending_actions (
    token_hash   text PRIMARY KEY,
    action       text        NOT NULL,
    target       jsonb       NOT NULL,
    requested_by text        NOT NULL,
    confirm_by   text        NOT NULL,
    expires_at   timestamptz NOT NULL,
    used_at      timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE conversations (
    id               bigserial PRIMARY KEY,
    discord_id       text        NOT NULL,
    channel_id       text        NOT NULL,
    provider         text        NOT NULL,
    started_at       timestamptz NOT NULL DEFAULT now(),
    last_activity_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX conversations_user ON conversations (discord_id, channel_id, last_activity_at DESC);

CREATE TABLE messages (
    id              bigserial PRIMARY KEY,
    conversation_id bigint      NOT NULL REFERENCES conversations (id) ON DELETE CASCADE,
    role            text        NOT NULL,
    parts           jsonb       NOT NULL,
    opaque          jsonb,
    created_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX messages_conversation ON messages (conversation_id, id);

CREATE TABLE agent_turns (
    id                 bigserial PRIMARY KEY,
    conversation_id    bigint,
    discord_id         text        NOT NULL,
    trace_id           text        NOT NULL DEFAULT '',
    provider           text        NOT NULL,
    input_tokens       integer     NOT NULL,
    output_tokens      integer     NOT NULL,
    cache_read_tokens  integer     NOT NULL,
    cache_write_tokens integer     NOT NULL,
    cost_micros        bigint      NOT NULL,
    tool_calls         integer     NOT NULL,
    stop_reason        text        NOT NULL,
    latency_ms         integer     NOT NULL,
    created_at         timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE tool_calls (
    id          bigserial PRIMARY KEY,
    trace_id    text        NOT NULL DEFAULT '',
    discord_id  text        NOT NULL,
    tool        text        NOT NULL,
    frontend    text        NOT NULL,
    args        jsonb,
    outcome     text        NOT NULL,
    error       text        NOT NULL DEFAULT '',
    duration_ms integer     NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE usage_daily (
    discord_id  text    NOT NULL,
    day         date    NOT NULL,
    turns       integer NOT NULL DEFAULT 0,
    tokens_in   integer NOT NULL DEFAULT 0,
    tokens_out  integer NOT NULL DEFAULT 0,
    cost_micros bigint  NOT NULL DEFAULT 0,
    book_jobs   integer NOT NULL DEFAULT 0,
    PRIMARY KEY (discord_id, day)
);

CREATE TABLE audit_log (
    id     bigserial PRIMARY KEY,
    actor  text        NOT NULL,
    action text        NOT NULL,
    target text        NOT NULL,
    result text        NOT NULL,
    at     timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE webhook_events (
    id           bigserial PRIMARY KEY,
    source       text        NOT NULL,
    event_type   text        NOT NULL,
    payload_hash bytea       NOT NULL UNIQUE,
    payload      bytea       NOT NULL,
    received_at  timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE webhook_events, audit_log, usage_daily, tool_calls, agent_turns, messages, conversations,
    pending_actions, jobs, follows, requests, users;
