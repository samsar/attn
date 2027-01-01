-- +goose Up

-- A third kind of proposal about no agent: library, a rule or a workflow for your
-- library. The table is made again for its CHECK, which SQLite can't change in
-- place; everything in it stays.
CREATE TABLE proposals_new (
    id            TEXT    PRIMARY KEY,
    agent_id      TEXT    REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    kind          TEXT    NOT NULL CHECK (kind IN ('field', 'status', 'message', 'link', 'agent', 'server', 'skill', 'instructions', 'lesson', 'library')),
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

-- When the chief last went through what you typed in all your sessions, or was
-- last told that a week of it is there.
CREATE TABLE sessions_review (
    one INTEGER PRIMARY KEY CHECK (one = 1),
    at  INTEGER NOT NULL
) STRICT;

-- There is no way back down: what the tables held is in the copy attn makes
-- of attn.db before it migrates.
