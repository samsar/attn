-- +goose Up

-- Hosted runs: each run attn starts in its runtime, kept so
-- that one its runtime loses (the Mac restarted, attn's tmux killed)
-- comes back, its conversation resumed. A run is named by its run id in
-- attn's tmux; its agent is the one the poll found it to be, '' until it
-- has; its folder; Claude's arguments as given (a JSON array; a resume
-- leaves out its prompts and what can't go with it); the tmux server that
-- hosted it, by the name the node gives it for as long as it runs, ''
-- until a listing showed the run there; and whether its own turn ran, as
-- last seen. A live run ends when its process exits while its server
-- runs ('ended'), or is lost with its server ('lost'), which is when attn
-- decides whether to resume it.
CREATE TABLE hosted (
    run_id     TEXT    PRIMARY KEY,
    agent_id   TEXT    NOT NULL,
    dir        TEXT    NOT NULL,
    args       TEXT    NOT NULL,
    server     TEXT    NOT NULL,
    state      TEXT    NOT NULL CHECK (state IN ('live', 'ended', 'lost')),
    turn       INTEGER NOT NULL,
    created_at INTEGER NOT NULL,
    ended_at   INTEGER
) STRICT;

CREATE INDEX hosted_live ON hosted (run_id) WHERE state = 'live';
CREATE INDEX hosted_agent ON hosted (agent_id, created_at);

-- Why attn couldn't resume an agent's conversation, the last time it
-- tried, while you haven't archived it: such an agent needs you, saying
-- why, until a live run of it is seen or you change its status, as one
-- whose process ended without you ending it does.
ALTER TABLE agents ADD COLUMN resume_failed TEXT NOT NULL DEFAULT '';

-- Operations take a second kind, resume: attn starting an agent's
-- conversation again in its runtime, after its runtime lost it or as you
-- bring it back, recorded before it starts, so a daemon that stops midway
-- starts it again under the same run id, which starts nothing twice. Its
-- states are starting, then started, failed or skipped (it runs already).
-- SQLite can't change a CHECK, so the table is made again.
CREATE TABLE operations_next (
    id          TEXT    PRIMARY KEY,
    key         TEXT    NOT NULL UNIQUE,
    kind        TEXT    NOT NULL CHECK (kind IN ('reply', 'resume')),
    agent_id    TEXT    NOT NULL REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    run_key     TEXT    NOT NULL,
    run_id      TEXT    NOT NULL,
    hash        TEXT    NOT NULL,
    prompt_hash TEXT    NOT NULL,
    command     INTEGER NOT NULL,
    state       TEXT    NOT NULL
                CHECK (state IN ('typing', 'sent', 'delivered', 'unconfirmed', 'failed', 'starting', 'started', 'skipped')),
    detail      TEXT    NOT NULL,
    created_at  INTEGER NOT NULL,
    deadline    INTEGER,
    ended_at    INTEGER
) STRICT;

INSERT INTO operations_next SELECT * FROM operations;
DROP TABLE operations;
ALTER TABLE operations_next RENAME TO operations;

CREATE INDEX operations_open ON operations (state) WHERE state IN ('typing', 'sent', 'starting');
CREATE INDEX operations_ended ON operations (ended_at) WHERE ended_at IS NOT NULL;

-- +goose Down
DELETE FROM operations WHERE kind = 'resume';
CREATE TABLE operations_prev (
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
INSERT INTO operations_prev SELECT * FROM operations;
DROP TABLE operations;
ALTER TABLE operations_prev RENAME TO operations;
CREATE INDEX operations_open ON operations (state) WHERE state IN ('typing', 'sent');
CREATE INDEX operations_ended ON operations (ended_at) WHERE ended_at IS NOT NULL;
ALTER TABLE agents DROP COLUMN resume_failed;
DROP TABLE hosted;
