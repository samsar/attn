-- +goose Up

-- Operations: multi-step actions attn records as it goes, so that a
-- request retried under its idempotency key is answered from the record,
-- and a daemon that stops midway knows on start where it was. A reply is
-- typed at the prompt of an agent attn hosts: never its text, only the
-- hash of its words that Claude's UserPromptSubmit must carry to confirm
-- it. The run is the node's key for it (pid plus kernel
-- start time) and its id in attn's runtime. Kept a day once ended, as an
-- action's idempotency key is.
CREATE TABLE operations (
    id          TEXT    PRIMARY KEY,
    key         TEXT    NOT NULL UNIQUE,
    kind        TEXT    NOT NULL CHECK (kind IN ('reply')),
    agent_id    TEXT    NOT NULL REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    run_key     TEXT    NOT NULL,
    run_id      TEXT    NOT NULL,
    hash        TEXT    NOT NULL,
    prompt_hash TEXT    NOT NULL,
    command     INTEGER NOT NULL,
    state       TEXT    NOT NULL
                CHECK (state IN ('typing', 'sent', 'delivered', 'unconfirmed', 'failed')),
    detail      TEXT    NOT NULL,
    created_at  INTEGER NOT NULL,
    deadline    INTEGER,
    ended_at    INTEGER
) STRICT;

-- What a daemon finds unfinished as it starts.
CREATE INDEX operations_open ON operations (state) WHERE state IN ('typing', 'sent');
CREATE INDEX operations_ended ON operations (ended_at) WHERE ended_at IS NOT NULL;

-- +goose Down
DROP TABLE operations;
