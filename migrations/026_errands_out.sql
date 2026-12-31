-- +goose Up

-- attn starts no model run of its own, so what those runs kept goes: the
-- errands, when you last looked, which said when the desk changed shift, and
-- memory's summaries. The notes under the summaries stay, every one, those a
-- handoff wrote among them.
DROP TABLE errands;
DROP TABLE looks;
DROP TABLE memory_nodes;
DROP INDEX memory_notes_handoff;

-- A desk's row keeps what it needs to be resumed and to begin again: the
-- run that began it, its agent, when it began, how many of your notes its
-- prompt was rendered from, and when another took its place.
CREATE TABLE chief_desks_next (
    run_id       TEXT    PRIMARY KEY,
    agent_id     TEXT    NOT NULL DEFAULT '',
    began_at     INTEGER NOT NULL,
    wake_through INTEGER NOT NULL DEFAULT 0,
    ended_at     INTEGER
) STRICT;
INSERT INTO chief_desks_next (run_id, agent_id, began_at, wake_through, ended_at)
SELECT run_id, agent_id, began_at, wake_through, ended_at FROM chief_desks;
DROP TABLE chief_desks;
ALTER TABLE chief_desks_next RENAME TO chief_desks;
CREATE INDEX chief_desks_agent ON chief_desks (agent_id);

-- A card loses its health line, and SQLite can't change a CHECK, so the
-- table is made again without it.
CREATE TABLE card_fields_next (
    agent_id TEXT    NOT NULL REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    field    TEXT    NOT NULL
             CHECK (field IN ('title', 'goal', 'done_when', 'stands', 'next_step', 'needs', 'decisions', 'links')),
    value    TEXT    NOT NULL,
    author   TEXT    NOT NULL CHECK (author IN ('you', 'chief')),
    at       INTEGER NOT NULL,
    version  INTEGER NOT NULL CHECK (version > 0),
    PRIMARY KEY (agent_id, field)
) STRICT;
INSERT INTO card_fields_next (agent_id, field, value, author, at, version)
SELECT agent_id, field, value, author, at, version FROM card_fields WHERE field <> 'health';
DROP TABLE card_fields;
ALTER TABLE card_fields_next RENAME TO card_fields;

-- The lines an errand wrote that nothing keeps true now are emptied: where
-- it stands, the next step and what it needs from you. One the desk wrote
-- stays, which the event of its write says; a write whose event is gone is
-- over 30 days old, and goes too. A field emptied keeps its row, as one
-- cleared does, so the card's version stands.
UPDATE card_fields SET value = ''
WHERE author = 'chief' AND field IN ('stands', 'next_step', 'needs') AND value <> ''
  AND NOT EXISTS (
      SELECT 1 FROM events e
      WHERE e.agent_id = card_fields.agent_id AND e.type = 'card'
        AND json_extract(e.payload, '$.version') = card_fields.version
        AND json_extract(e.payload, '$.desk') = 1);

-- A card's version is its newest field's. So the writes that made only a
-- health line go, which leaves the next write's version free, and what you
-- saw of a card is no newer than the card.
UPDATE card_versions
SET fields = (SELECT json_group_array(value) FROM json_each(card_versions.fields) WHERE value <> 'health')
WHERE fields LIKE '%"health"%';
DELETE FROM card_versions WHERE fields = '[]';
UPDATE agents SET card_seen = (SELECT COALESCE(MAX(version), 0) FROM card_fields WHERE card_fields.agent_id = agents.id)
WHERE card_seen > (SELECT COALESCE(MAX(version), 0) FROM card_fields WHERE card_fields.agent_id = agents.id);

-- There is no way back down: what the tables held is in the copy attn makes
-- of attn.db before it migrates.
