-- +goose Up

-- An agent's card, field by field: each field's value, who wrote it (you,
-- or the chief of staff), when, and at which version of the card. Every write raises the card's version, which
-- is its newest field's, and writes only the fields it changes; a field
-- cleared keeps a row, empty, saying who cleared it. A list (decisions,
-- links) is a JSON array. Claude's own title is no field: it stands in
-- the card's title until you write one, as it did.
CREATE TABLE card_fields (
    agent_id TEXT    NOT NULL REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    field    TEXT    NOT NULL
             CHECK (field IN ('title', 'goal', 'done_when', 'stands', 'next_step', 'needs', 'decisions', 'links')),
    value    TEXT    NOT NULL,
    author   TEXT    NOT NULL CHECK (author IN ('you', 'chief')),
    at       INTEGER NOT NULL,
    version  INTEGER NOT NULL CHECK (version > 0),
    PRIMARY KEY (agent_id, field)
) STRICT;

-- Each write of a card: the version it made, who wrote it, when, and the
-- fields it wrote (a JSON array of their names). The last 50 of an agent
-- are kept, and any from the last 30 days.
CREATE TABLE card_versions (
    agent_id TEXT    NOT NULL REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    version  INTEGER NOT NULL CHECK (version > 0),
    author   TEXT    NOT NULL CHECK (author IN ('you', 'chief')),
    at       INTEGER NOT NULL,
    fields   TEXT    NOT NULL,
    PRIMARY KEY (agent_id, version)
) STRICT;

-- The cards you wrote before: each field yours, at version 1, written
-- when the last edit that changed it was, as the event log tells. Cards
-- arrived on 2026-10-05 and events are kept 30 days, so every edit is
-- there until 2026-11-04; one pruned since is dated when its agent
-- began, the earliest it could have been written.
WITH written (agent_id, field, value, place) AS (
    SELECT agent_id, 'title', title, 0 FROM cards WHERE title != ''
    UNION ALL SELECT agent_id, 'goal', goal, 1 FROM cards WHERE goal != ''
    UNION ALL SELECT agent_id, 'done_when', done_when, 2 FROM cards WHERE done_when != ''
)
INSERT INTO card_fields (agent_id, field, value, author, at, version)
SELECT w.agent_id, w.field, w.value, 'you',
       COALESCE((SELECT MAX(e.at) FROM events e
                 WHERE e.agent_id = w.agent_id AND e.type = 'card'
                   AND json_extract(e.payload, '$.from.' || w.field) IS NOT json_extract(e.payload, '$.to.' || w.field)),
                a.created_at),
       1
FROM written w JOIN agents a ON a.id = w.agent_id
ORDER BY w.agent_id, w.place;

INSERT INTO card_versions (agent_id, version, author, at, fields)
SELECT agent_id, 1, 'you', MAX(at), json_group_array(field)
FROM (SELECT agent_id, field, at FROM card_fields ORDER BY agent_id, rowid)
GROUP BY agent_id;

DROP TABLE cards;

-- Where you are with an agent's card and conversation: the version its
-- card was at when you last looked at it (marked it read), and when that
-- was, NULL before you ever did. What was written on its card since, by
-- someone else, is marked changed, and the facts of its transcript are
-- read from then. The agents kept before had their cards read as you
-- wrote them; when you last marked each read is in the event log, for
-- the last 30 days.
ALTER TABLE agents ADD COLUMN card_seen INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agents ADD COLUMN seen_at INTEGER;
UPDATE agents SET card_seen = 1 WHERE id IN (SELECT agent_id FROM card_fields);
UPDATE agents SET seen_at = (SELECT MAX(at) FROM events WHERE events.agent_id = agents.id AND events.type = 'seen');

-- +goose Down
ALTER TABLE agents DROP COLUMN seen_at;
ALTER TABLE agents DROP COLUMN card_seen;
CREATE TABLE cards (
    agent_id  TEXT PRIMARY KEY REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    title     TEXT NOT NULL,
    goal      TEXT NOT NULL,
    done_when TEXT NOT NULL
) STRICT;
INSERT INTO cards (agent_id, title, goal, done_when)
SELECT agent_id,
       COALESCE(MAX(CASE field WHEN 'title' THEN value END), ''),
       COALESCE(MAX(CASE field WHEN 'goal' THEN value END), ''),
       COALESCE(MAX(CASE field WHEN 'done_when' THEN value END), '')
FROM card_fields
WHERE field IN ('title', 'goal', 'done_when') AND value != ''
GROUP BY agent_id;
DROP TABLE card_versions;
DROP TABLE card_fields;
