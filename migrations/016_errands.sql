-- +goose Up

-- The chief of staff's errands: short headless runs attn
-- starts after an agent's turn, or during one when a tripwire fires,
-- each handed a packet of what is new and answering in JSON that attn
-- writes onto the agent's card as the chief. attn's fifth kind of
-- operation, after reply, resume, restart and move, kept in a table of
-- its own, since operations' columns are a reply's. Each is recorded
-- before it starts: its agent; why it ran (after its turn, you opening
-- it, or a tripwire, which tripwire names); the card's version its
-- packet read, and the newest event of the agent's it read up to; its
-- model; its state (running, then done, failed, stale where you wrote
-- the card since, or skipped where errands were turned off); its tokens in,
-- out and read from the cache, Claude's estimate of its cost, its turns;
-- the fields it wrote, and those it left as yours (JSON arrays of their
-- names); how many secrets the scrubber took from its packet, never what
-- they were; the verdict it gave on how the agent is going; and why it
-- failed, in attn's words. Kept 30 days, as events are.
CREATE TABLE errands (
    id            TEXT    PRIMARY KEY,
    agent_id      TEXT    NOT NULL REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    why           TEXT    NOT NULL CHECK (why IN ('turn', 'opened', 'tripwire')),
    tripwire      TEXT    NOT NULL DEFAULT '',
    card_version  INTEGER NOT NULL,
    through       INTEGER NOT NULL,
    model         TEXT    NOT NULL,
    state         TEXT    NOT NULL CHECK (state IN ('running', 'done', 'failed', 'stale', 'skipped')),
    tokens_in     INTEGER NOT NULL DEFAULT 0,
    tokens_out    INTEGER NOT NULL DEFAULT 0,
    tokens_cached INTEGER NOT NULL DEFAULT 0,
    cost_usd      REAL    NOT NULL DEFAULT 0,
    turns         INTEGER NOT NULL DEFAULT 0,
    wrote         TEXT    NOT NULL DEFAULT '[]',
    yours         TEXT    NOT NULL DEFAULT '[]',
    scrubbed      INTEGER NOT NULL DEFAULT 0,
    verdict       TEXT    NOT NULL DEFAULT '' CHECK (verdict IN ('', 'fine', 'watch', 'stuck')),
    detail        TEXT    NOT NULL DEFAULT '',
    started_at    INTEGER NOT NULL,
    ended_at      INTEGER
) STRICT;

CREATE INDEX errands_started ON errands (started_at);
CREATE INDEX errands_by_agent ON errands (agent_id, started_at);
CREATE INDEX errands_running ON errands (state) WHERE state = 'running';

-- A card gains a field of the chief's alone, health: how the agent is
-- going, a verdict (fine, watch or stuck) and why, as a JSON object; you
-- can clear it, not write it. SQLite can't change a CHECK, so the table
-- is made again, every row kept.
CREATE TABLE card_fields_next (
    agent_id TEXT    NOT NULL REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    field    TEXT    NOT NULL
             CHECK (field IN ('title', 'goal', 'done_when', 'stands', 'next_step', 'needs', 'decisions', 'links', 'health')),
    value    TEXT    NOT NULL,
    author   TEXT    NOT NULL CHECK (author IN ('you', 'chief')),
    at       INTEGER NOT NULL,
    version  INTEGER NOT NULL CHECK (version > 0),
    PRIMARY KEY (agent_id, field)
) STRICT;
INSERT INTO card_fields_next (agent_id, field, value, author, at, version)
SELECT agent_id, field, value, author, at, version FROM card_fields;
DROP TABLE card_fields;
ALTER TABLE card_fields_next RENAME TO card_fields;

-- +goose Down
DROP TABLE errands;
DELETE FROM card_fields WHERE field = 'health';
-- A card's version is its newest field's: the writes past it that only
-- the health line made go, so that the next write's version is free.
DELETE FROM card_versions WHERE version > (SELECT COALESCE(MAX(f.version), 0) FROM card_fields f
                                           WHERE f.agent_id = card_versions.agent_id);
CREATE TABLE card_fields_prev (
    agent_id TEXT    NOT NULL REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    field    TEXT    NOT NULL
             CHECK (field IN ('title', 'goal', 'done_when', 'stands', 'next_step', 'needs', 'decisions', 'links')),
    value    TEXT    NOT NULL,
    author   TEXT    NOT NULL CHECK (author IN ('you', 'chief')),
    at       INTEGER NOT NULL,
    version  INTEGER NOT NULL CHECK (version > 0),
    PRIMARY KEY (agent_id, field)
) STRICT;
INSERT INTO card_fields_prev (agent_id, field, value, author, at, version)
SELECT agent_id, field, value, author, at, version FROM card_fields;
DROP TABLE card_fields;
ALTER TABLE card_fields_prev RENAME TO card_fields;
