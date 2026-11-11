-- +goose Up

-- Operations take a fourth kind, move: attn ending the
-- Claude of a session you started, in a tab of yours, at its safe point,
-- and resuming its conversation in attn's tmux, as the same agent. It is
-- recorded as it is asked, so that a move waiting for that safe point
-- outlives a daemon restart. Its states are waiting (for the safe
-- point), ending (your Claude asked to end, attn waiting for it to
-- exit), starting (its conversation resumed in attn's tmux, as a resume
-- starts), then started, failed or skipped (called off). A move records
-- where the agent runs and where it goes, each a host and a runtime, the
-- runs themselves being run_key (where it runs) and run_id (the run it
-- starts), so that a move between machines later is the same operation
-- with two hosts. SQLite can't change a CHECK, so the table is made
-- again.
CREATE TABLE operations_next (
    id           TEXT    PRIMARY KEY,
    key          TEXT    NOT NULL UNIQUE,
    kind         TEXT    NOT NULL CHECK (kind IN ('reply', 'resume', 'restart', 'move')),
    agent_id     TEXT    NOT NULL REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    run_key      TEXT    NOT NULL,
    run_id       TEXT    NOT NULL,
    hash         TEXT    NOT NULL,
    prompt_hash  TEXT    NOT NULL,
    command      INTEGER NOT NULL,
    fresh        INTEGER NOT NULL DEFAULT 0 CHECK (fresh IN (0, 1)),
    save         INTEGER NOT NULL DEFAULT 0 CHECK (save IN (0, 1)),
    version      TEXT    NOT NULL DEFAULT '',
    from_host    TEXT    NOT NULL DEFAULT '',
    from_runtime TEXT    NOT NULL DEFAULT '',
    to_host      TEXT    NOT NULL DEFAULT '',
    to_runtime   TEXT    NOT NULL DEFAULT '',
    state        TEXT    NOT NULL
                 CHECK (state IN ('typing', 'sent', 'delivered', 'unconfirmed', 'failed', 'starting', 'started', 'skipped',
                                  'waiting', 'saving', 'ending')),
    detail       TEXT    NOT NULL,
    created_at   INTEGER NOT NULL,
    deadline     INTEGER,
    ended_at     INTEGER
) STRICT;

INSERT INTO operations_next (id, key, kind, agent_id, run_key, run_id, hash, prompt_hash, command, fresh, save, version, state,
                             detail, created_at, deadline, ended_at)
SELECT id, key, kind, agent_id, run_key, run_id, hash, prompt_hash, command, fresh, save, version, state,
       detail, created_at, deadline, ended_at
FROM operations;
DROP TABLE operations;
ALTER TABLE operations_next RENAME TO operations;

CREATE INDEX operations_open ON operations (state) WHERE state IN ('typing', 'sent', 'starting', 'waiting', 'saving', 'ending');
CREATE INDEX operations_ended ON operations (ended_at) WHERE ended_at IS NOT NULL;

-- What a resume of a run's conversation carries of the arguments its
-- process was started with (a JSON array; a prompt among them left out),
-- as the node read them as it first saw a session you started; NULL
-- where it didn't. A move resumes the conversation with them, and so
-- does u on an agent attn never hosted, once its process has ended.
ALTER TABLE runs ADD COLUMN args TEXT;

-- +goose Down
ALTER TABLE runs DROP COLUMN args;
DELETE FROM operations WHERE kind = 'move';
CREATE TABLE operations_prev (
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
INSERT INTO operations_prev (id, key, kind, agent_id, run_key, run_id, hash, prompt_hash, command, fresh, save, version, state,
                             detail, created_at, deadline, ended_at)
SELECT id, key, kind, agent_id, run_key, run_id, hash, prompt_hash, command, fresh, save, version, state,
       detail, created_at, deadline, ended_at
FROM operations;
DROP TABLE operations;
ALTER TABLE operations_prev RENAME TO operations;
CREATE INDEX operations_open ON operations (state) WHERE state IN ('typing', 'sent', 'starting', 'waiting', 'saving');
CREATE INDEX operations_ended ON operations (ended_at) WHERE ended_at IS NOT NULL;
