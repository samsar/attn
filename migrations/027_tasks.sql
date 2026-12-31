-- +goose Up

-- What you asked the chief of staff for: a row per turn of its desk that
-- gave a task, with the desk's conversation and the prompt of yours it was
-- answering (ref), your words cut to fit ('' where attn couldn't read them),
-- and when you asked.
CREATE TABLE task_requests (
    id   TEXT    PRIMARY KEY,
    ref  TEXT    NOT NULL DEFAULT '',
    text TEXT    NOT NULL DEFAULT '',
    at   INTEGER NOT NULL
) STRICT;

CREATE INDEX task_requests_at ON task_requests (at, id);

-- The chief's tasks: what each is for as the chief gave it, its place among
-- them all, the hash a repeat is known by, the whole first message its agent
-- gets, and the run and conversation attn starts for it, both made from the
-- task's id, so that a start tried again is the same one. Its agent is none
-- until attn sees that run. What the agent does is the agent's: a task says
-- only how far it came (phase), how it ended and why, and what came of it, a
-- line of the chief's.
CREATE TABLE tasks (
    id         TEXT    PRIMARY KEY,
    request_id TEXT    NOT NULL REFERENCES task_requests (id) DEFERRABLE INITIALLY DEFERRED,
    position   INTEGER NOT NULL,
    title      TEXT    NOT NULL,
    goal       TEXT    NOT NULL DEFAULT '',
    done_when  TEXT    NOT NULL,
    folder     TEXT    NOT NULL,
    harness    TEXT    NOT NULL,
    model      TEXT    NOT NULL DEFAULT '',
    after_id   TEXT    NOT NULL DEFAULT '',
    brief      TEXT    NOT NULL,
    prompt     TEXT    NOT NULL,
    hash       TEXT    NOT NULL,
    run_id     TEXT    NOT NULL UNIQUE,
    session_id TEXT    NOT NULL,
    agent_id   TEXT    REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    phase      TEXT    NOT NULL CHECK (phase IN ('queued', 'starting', 'started', 'ended')),
    ended      TEXT    NOT NULL DEFAULT '' CHECK (ended IN ('', 'done', 'dropped', 'canceled', 'failed')),
    why        TEXT    NOT NULL DEFAULT '',
    outcome    TEXT    NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    started_at INTEGER,
    ended_at   INTEGER,
    CHECK ((phase = 'ended') = (ended <> '')),
    CHECK ((phase = 'ended') = (ended_at IS NOT NULL))
) STRICT;

CREATE INDEX tasks_open ON tasks (position) WHERE phase <> 'ended';
CREATE INDEX tasks_request ON tasks (request_id, position);
CREATE INDEX tasks_agent ON tasks (agent_id, position) WHERE agent_id IS NOT NULL;
CREATE INDEX tasks_created ON tasks (created_at);

-- +goose Down
DROP TABLE tasks;
DROP TABLE task_requests;
