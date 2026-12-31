-- +goose Up

-- What the chief of staff's desk was last told of a task (turn, approval,
-- done, ...) and when, so that a daemon started again repeats nothing and
-- loses nothing; whether the chief leaves the task alone, being told nothing
-- of it; and when you last prompted its agent yourself. What ended before attn
-- told the desk anything is taken as told.
ALTER TABLE tasks ADD COLUMN told TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN told_at INTEGER;
ALTER TABLE tasks ADD COLUMN quiet INTEGER NOT NULL DEFAULT 0 CHECK (quiet IN (0, 1));
ALTER TABLE tasks ADD COLUMN yours_at INTEGER;
UPDATE tasks SET told = ended, told_at = ended_at WHERE phase = 'ended';

-- The lines attn typed into the desk: the operation that typed it, the line and
-- the hash its prompt is known by, what it told of which tasks (a JSON array), whether a reply of the desk's
-- waited unread as it was typed, when the desk took it, and when the turn it
-- began was over, or the line was given up on.
CREATE TABLE chief_wakes (
    id       TEXT    PRIMARY KEY,
    at       INTEGER NOT NULL,
    text     TEXT    NOT NULL,
    hash     TEXT    NOT NULL,
    news     TEXT    NOT NULL,
    unread   INTEGER NOT NULL CHECK (unread IN (0, 1)),
    taken_at INTEGER,
    over_at  INTEGER
) STRICT;

CREATE INDEX chief_wakes_open ON chief_wakes (at) WHERE over_at IS NULL;

-- When the desk last took a prompt, and in which run, by key: a line typed
-- there before that was sent, which a daemon started again must know too. And
-- when it last took one of yours, in whichever run.
CREATE TABLE desk_prompt (
    one      INTEGER PRIMARY KEY CHECK (one = 1),
    run      TEXT    NOT NULL,
    at       INTEGER NOT NULL,
    yours_at INTEGER
) STRICT;

-- What the chief told the agents of its tasks, by the operation that typed
-- it, and the hash its prompt is known by; failed is why it didn't arrive, '' while it is on its way and once it
-- did.
CREATE TABLE task_messages (
    id      TEXT    PRIMARY KEY,
    task_id TEXT    NOT NULL REFERENCES tasks (id) DEFERRABLE INITIALLY DEFERRED,
    at      INTEGER NOT NULL,
    text    TEXT    NOT NULL,
    hash    TEXT    NOT NULL,
    failed  TEXT    NOT NULL DEFAULT ''
) STRICT;

CREATE INDEX task_messages_task ON task_messages (task_id, at);

-- The lines the chief has for you. One is open at a time: seen_at is when you
-- next went to the desk, or the chief said another.
CREATE TABLE chief_says (
    id      INTEGER PRIMARY KEY,
    at      INTEGER NOT NULL,
    text    TEXT    NOT NULL,
    seen_at INTEGER
) STRICT;

CREATE INDEX chief_says_at ON chief_says (at);

-- An agent the chief started writes lines on its own card, and SQLite can't
-- change a CHECK, so both tables are made again with it among the authors.
CREATE TABLE card_fields_next (
    agent_id TEXT    NOT NULL REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    field    TEXT    NOT NULL
             CHECK (field IN ('title', 'goal', 'done_when', 'stands', 'next_step', 'needs', 'decisions', 'links')),
    value    TEXT    NOT NULL,
    author   TEXT    NOT NULL CHECK (author IN ('you', 'chief', 'agent')),
    at       INTEGER NOT NULL,
    version  INTEGER NOT NULL CHECK (version > 0),
    PRIMARY KEY (agent_id, field)
) STRICT;
INSERT INTO card_fields_next (agent_id, field, value, author, at, version)
SELECT agent_id, field, value, author, at, version FROM card_fields;
DROP TABLE card_fields;
ALTER TABLE card_fields_next RENAME TO card_fields;

CREATE TABLE card_versions_next (
    agent_id TEXT    NOT NULL REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    version  INTEGER NOT NULL CHECK (version > 0),
    author   TEXT    NOT NULL CHECK (author IN ('you', 'chief', 'agent')),
    at       INTEGER NOT NULL,
    fields   TEXT    NOT NULL,
    PRIMARY KEY (agent_id, version)
) STRICT;
INSERT INTO card_versions_next (agent_id, version, author, at, fields)
SELECT agent_id, version, author, at, fields FROM card_versions;
DROP TABLE card_versions;
ALTER TABLE card_versions_next RENAME TO card_versions;
CREATE INDEX card_versions_at ON card_versions (at);

-- The chief ends its own agents, so it sets a status too.
ALTER TABLE agents ADD COLUMN intent_from TEXT NOT NULL DEFAULT ''
    CHECK (intent_from IN ('', 'you', 'poll', 'hook', 'timer', 'chief'));
UPDATE agents SET intent_from = intent_by;
ALTER TABLE agents DROP COLUMN intent_by;
ALTER TABLE agents RENAME COLUMN intent_from TO intent_by;

-- There is no way back down: what the tables held is in the copy attn makes
-- of attn.db before it migrates.
