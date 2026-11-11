-- +goose Up

-- An agent keeps its attn id for good, across its conversations (/clear,
-- resume) and its processes. It also keeps what its card shows, so an
-- agent you hold (waiting or paused) still shows after its process has
-- ended and the daemon has restarted. Times are Unix milliseconds.
CREATE TABLE agents (
    id            TEXT    PRIMARY KEY,
    host          TEXT    NOT NULL,
    created_at    INTEGER NOT NULL,
    kind          TEXT    NOT NULL,
    cwd           TEXT    NOT NULL,
    title         TEXT    NOT NULL,
    title_source  TEXT    NOT NULL,
    session_id    TEXT    NOT NULL,
    intent        TEXT    NOT NULL
                  CHECK (intent IN ('active', 'waiting', 'paused', 'done', 'dropped')),
    waiting_on    TEXT    NOT NULL,
    note          TEXT    NOT NULL,
    until_at      INTEGER,
    intent_at     INTEGER NOT NULL,
    -- The event of the last intent change, and who made it: undo applies
    -- only to the last one, and only when it was yours.
    change_seq    INTEGER NOT NULL,
    change_source TEXT    NOT NULL,
    seen_through  INTEGER NOT NULL,
    -- The last event you didn't cause: unread while past seen_through.
    attention_seq INTEGER NOT NULL
) STRICT;

CREATE INDEX agents_held ON agents (id) WHERE intent IN ('waiting', 'paused');

-- A run is one process: pid plus kernel start time, or a background job's
-- id. A run that comes back after it ended is the same run.
CREATE TABLE runs (
    key        TEXT    PRIMARY KEY,
    agent_id   TEXT    NOT NULL REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    pid        INTEGER NOT NULL,
    started_at INTEGER NOT NULL,
    ended_at   INTEGER
) STRICT;

CREATE INDEX runs_open ON runs (agent_id) WHERE ended_at IS NULL;

-- A conversation is one Claude session id. Resuming it in a new process
-- brings back the agent it belongs to.
CREATE TABLE conversations (
    session_id TEXT    PRIMARY KEY,
    agent_id   TEXT    NOT NULL REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    started_at INTEGER NOT NULL
) STRICT;

-- The event log: every change, appended in the transaction that makes it.
-- It is the audit trail and what unread is judged by; state is never
-- rebuilt from it. Events older than 30 days are pruned. The references
-- to agents are checked at commit, so a transaction can append an event
-- before it writes the row that points at it.
CREATE TABLE events (
    seq        INTEGER PRIMARY KEY AUTOINCREMENT,
    at         INTEGER NOT NULL,
    source     TEXT    NOT NULL,
    type       TEXT    NOT NULL,
    v          INTEGER NOT NULL,
    agent_id   TEXT    NOT NULL REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    session_id TEXT    NOT NULL,
    payload    TEXT    NOT NULL
) STRICT;

CREATE INDEX events_at ON events (at);

-- Idempotency keys of the actions taken, with what each answered, so a
-- retried request is answered again rather than applied again. Kept a day.
CREATE TABLE action_requests (
    key      TEXT    PRIMARY KEY,
    agent_id TEXT    NOT NULL,
    action   TEXT    NOT NULL,
    hash     TEXT    NOT NULL,
    response TEXT    NOT NULL,
    at       INTEGER NOT NULL
) STRICT;

CREATE INDEX action_requests_at ON action_requests (at);

-- +goose Down
DROP TABLE action_requests;
DROP TABLE events;
DROP TABLE conversations;
DROP TABLE runs;
DROP TABLE agents;
