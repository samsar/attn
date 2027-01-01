-- +goose Up

-- Two kinds of proposal that are about no agent: lesson, a line the chief asks
-- to keep for future work, and instructions, a change to its own. The table is
-- made again for its CHECK, which SQLite can't change in place; everything in it
-- stays.
CREATE TABLE proposals_new (
    id            TEXT    PRIMARY KEY,
    agent_id      TEXT    REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    kind          TEXT    NOT NULL CHECK (kind IN ('field', 'status', 'message', 'link', 'agent', 'server', 'skill', 'instructions', 'lesson')),
    target        TEXT    NOT NULL DEFAULT '',
    payload       TEXT    NOT NULL,
    hash          TEXT    NOT NULL,
    why           TEXT    NOT NULL CHECK (length(why) <= 300),
    evidence      TEXT    NOT NULL DEFAULT '[]',
    by            TEXT    NOT NULL CHECK (by IN ('chief')),
    ref           TEXT    NOT NULL DEFAULT '',
    card_version  INTEGER NOT NULL DEFAULT 0,
    against       TEXT    NOT NULL,
    state         TEXT    NOT NULL CHECK (state IN ('open', 'accepted', 'declined', 'expired', 'superseded')),
    detail        TEXT    NOT NULL DEFAULT '',
    superseded_by TEXT    NOT NULL DEFAULT '',
    operation     TEXT    NOT NULL DEFAULT '',
    scrubbed      INTEGER NOT NULL DEFAULT 0,
    made_at       INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL,
    ended_at      INTEGER,
    CHECK ((state = 'open') = (ended_at IS NULL))
) STRICT;

INSERT INTO proposals_new (id, agent_id, kind, target, payload, hash, why, evidence, by, ref, card_version, against, state, detail,
    superseded_by, operation, scrubbed, made_at, expires_at, ended_at)
SELECT id, agent_id, kind, target, payload, hash, why, evidence, by, ref, card_version, against, state, detail,
    superseded_by, operation, scrubbed, made_at, expires_at, ended_at FROM proposals;

DROP TABLE proposals;
ALTER TABLE proposals_new RENAME TO proposals;

CREATE INDEX proposals_open ON proposals (agent_id) WHERE state = 'open';
CREATE INDEX proposals_ended ON proposals (ended_at) WHERE ended_at IS NOT NULL;
CREATE INDEX proposals_hash ON proposals (hash, ended_at);
CREATE INDEX proposals_made ON proposals (made_at);
CREATE INDEX proposals_agent_made ON proposals (agent_id, made_at, id);

-- The chief's own instructions as they were: a row for each version of
-- prompt.local.md attn has known, its whole text, who wrote it (you, by hand
-- or by taking a version back, or the chief, in a change you accepted), and why.
CREATE TABLE chief_instructions (
    version INTEGER PRIMARY KEY,
    at      INTEGER NOT NULL,
    text    TEXT    NOT NULL,
    by      TEXT    NOT NULL CHECK (by IN ('you', 'chief')),
    why     TEXT    NOT NULL DEFAULT ''
) STRICT;

-- There is no way back down: what the tables held is in the copy attn makes
-- of attn.db before it migrates.
