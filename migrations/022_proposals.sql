-- +goose Up

-- The chief's proposals: a change it may not make itself, which waits on
-- you to accept or decline it. A row per proposal: its agent (none for a
-- kind that makes one), its kind and target (a field's name, or ''), what
-- it would do as JSON, the hash a repeat is known by, the chief's one line
-- why (300 runes at most) and the events it names (5 at most), who made it
-- and from which desk conversation, and what it was made against: the
-- card's version for the record, and attn's token for what moves it on (a
-- field's version, or a status and the agent's conversation). Its state,
-- attn's words for why it ended, the one that superseded it, the
-- operation that carried it out where it types, how many secrets were
-- scrubbed from its words, and when it was made, expires and ended.
-- Every kind attn may make is in the CHECK; attn refuses one it doesn't
-- serve yet, so a later kind needs no new table.
CREATE TABLE proposals (
    id            TEXT    PRIMARY KEY,
    agent_id      TEXT    REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    kind          TEXT    NOT NULL CHECK (kind IN ('field', 'status', 'message', 'link', 'agent', 'server', 'skill', 'instructions')),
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

CREATE INDEX proposals_open ON proposals (agent_id) WHERE state = 'open';
CREATE INDEX proposals_ended ON proposals (ended_at) WHERE ended_at IS NOT NULL;
CREATE INDEX proposals_hash ON proposals (hash, ended_at);
CREATE INDEX proposals_made ON proposals (made_at);

-- +goose Down
DROP TABLE proposals;
