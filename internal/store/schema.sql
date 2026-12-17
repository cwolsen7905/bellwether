-- Bellwether's tables. Applied at startup; every statement is idempotent.
-- Visitors are anonymous: session_hash is a SHA-256 of a random browser token. No IPs are stored.
-- Retention: everything older than RETENTION_DAYS (default 90) is purged nightly.

CREATE TABLE IF NOT EXISTS bellwether_conversations (
    id              bigserial PRIMARY KEY,
    session_hash    text        NOT NULL,
    page_path       text        NOT NULL DEFAULT '',
    created_at      timestamptz NOT NULL DEFAULT now(),
    last_message_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS bellwether_conversations_last_idx ON bellwether_conversations (last_message_at);

CREATE TABLE IF NOT EXISTS bellwether_messages (
    id              bigserial PRIMARY KEY,
    conversation_id bigint      NOT NULL REFERENCES bellwether_conversations (id) ON DELETE CASCADE,
    role            text        NOT NULL CHECK (role IN ('user', 'assistant')),
    content         text        NOT NULL,
    tools           text[]      NOT NULL DEFAULT '{}',
    model           text        NOT NULL DEFAULT '',
    input_tokens    integer     NOT NULL DEFAULT 0,
    output_tokens   integer     NOT NULL DEFAULT 0,
    rounds          integer     NOT NULL DEFAULT 0,
    duration_ms     integer     NOT NULL DEFAULT 0,
    fallback        boolean     NOT NULL DEFAULT false,
    rating          smallint    CHECK (rating IN (-1, 1)),
    rating_reason   text,
    rating_note     text,
    rated_at        timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS bellwether_messages_conv_idx ON bellwether_messages (conversation_id, id);

-- What the site could not answer: the docs backlog, and any GitHub issue drafted for it.
CREATE TABLE IF NOT EXISTS bellwether_gaps (
    id              bigserial PRIMARY KEY,
    conversation_id bigint      REFERENCES bellwether_conversations (id) ON DELETE SET NULL,
    message_id      bigint      REFERENCES bellwether_messages (id) ON DELETE SET NULL,
    question        text        NOT NULL,
    missing         text        NOT NULL DEFAULT '',
    project         text        NOT NULL DEFAULT '',
    issue_title     text        NOT NULL DEFAULT '',
    issue_body      text        NOT NULL DEFAULT '',
    page_path       text        NOT NULL DEFAULT '',
    created_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS bellwether_gaps_created_idx ON bellwether_gaps (created_at);
