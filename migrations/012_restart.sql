-- +goose Up

-- Operations take a third kind, restart: attn ending the
-- Claude of an agent it hosts and resuming its conversation in the same
-- run, on the Claude installed. It is recorded as it is asked, so that a
-- restart waiting for its agent's safe point outlives a daemon restart.
-- Its states are waiting (for that safe point), saving (its agent asked
-- to save what it would keep, that turn awaited), starting (its Claude
-- ended and resumed), then started, failed or skipped (called off).
-- save: it has its agent save first; version: the Claude it restarts
-- onto, as installed when it was asked. SQLite can't change a CHECK, so
-- the table is made again.
CREATE TABLE operations_next (
    id          TEXT    PRIMARY KEY,
    key         TEXT    NOT NULL UNIQUE,
    kind        TEXT    NOT NULL CHECK (kind IN ('reply', 'resume', 'restart')),
    agent_id    TEXT    NOT NULL REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    run_key     TEXT    NOT NULL,
    run_id      TEXT    NOT NULL,
    hash        TEXT    NOT NULL,
    prompt_hash TEXT    NOT NULL,
    command     INTEGER NOT NULL,
    fresh       INTEGER NOT NULL DEFAULT 0 CHECK (fresh IN (0, 1)),
    save        INTEGER NOT NULL DEFAULT 0 CHECK (save IN (0, 1)),
    version     TEXT    NOT NULL DEFAULT '',
    state       TEXT    NOT NULL
                CHECK (state IN ('typing', 'sent', 'delivered', 'unconfirmed', 'failed', 'starting', 'started', 'skipped',
                                 'waiting', 'saving')),
    detail      TEXT    NOT NULL,
    created_at  INTEGER NOT NULL,
    deadline    INTEGER,
    ended_at    INTEGER
) STRICT;

INSERT INTO operations_next (id, key, kind, agent_id, run_key, run_id, hash, prompt_hash, command, fresh, state, detail,
                             created_at, deadline, ended_at)
SELECT id, key, kind, agent_id, run_key, run_id, hash, prompt_hash, command, fresh, state, detail,
       created_at, deadline, ended_at
FROM operations;
DROP TABLE operations;
ALTER TABLE operations_next RENAME TO operations;

CREATE INDEX operations_open ON operations (state) WHERE state IN ('typing', 'sent', 'starting', 'waiting', 'saving');
CREATE INDEX operations_ended ON operations (ended_at) WHERE ended_at IS NOT NULL;

-- +goose Down
DELETE FROM operations WHERE kind = 'restart';
CREATE TABLE operations_prev (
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
    ended_at    INTEGER,
    fresh       INTEGER NOT NULL DEFAULT 0 CHECK (fresh IN (0, 1))
) STRICT;
INSERT INTO operations_prev (id, key, kind, agent_id, run_key, run_id, hash, prompt_hash, command, state, detail,
                             created_at, deadline, ended_at, fresh)
SELECT id, key, kind, agent_id, run_key, run_id, hash, prompt_hash, command, state, detail,
       created_at, deadline, ended_at, fresh
FROM operations;
DROP TABLE operations;
ALTER TABLE operations_prev RENAME TO operations;
CREATE INDEX operations_open ON operations (state) WHERE state IN ('typing', 'sent', 'starting');
CREATE INDEX operations_ended ON operations (ended_at) WHERE ended_at IS NOT NULL;
