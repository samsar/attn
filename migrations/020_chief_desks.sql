-- +goose Up

-- The chief's desks: a row per desk conversation, keyed by the run that
-- began it (its agent, '' until the poll names the run's, follows as the
-- hosted run's does). When and why it began (the first desk, a shift
-- change by attn, daily or context, or you asking); how many of your
-- notes its prompt's view was rendered from, which a reload renders again;
-- the time and id of the last transcript record a handoff read; how its
-- handoff went as the next desk began (done, failed, skipped, off), with
-- attn's words why; when another desk took its place. A conversation begun
-- before attn kept memory hands off its newest packet alone.
CREATE TABLE chief_desks (
    run_id        TEXT    PRIMARY KEY,
    agent_id      TEXT    NOT NULL DEFAULT '',
    began_at      INTEGER NOT NULL,
    began_why     TEXT    NOT NULL CHECK (began_why IN ('first', 'daily', 'context', 'asked')),
    wake_through  INTEGER NOT NULL DEFAULT 0,
    handed_at     INTEGER,
    handed_id     TEXT    NOT NULL DEFAULT '',
    handoff       TEXT    NOT NULL DEFAULT '' CHECK (handoff IN ('', 'done', 'failed', 'skipped', 'off')),
    handoff_why   TEXT    NOT NULL DEFAULT '',
    before_memory INTEGER NOT NULL DEFAULT 0 CHECK (before_memory IN (0, 1)),
    ended_at      INTEGER
) STRICT;

CREATE INDEX chief_desks_agent ON chief_desks (agent_id);

-- Your looks, which the shift change is judged by: the newest (an act of
-- yours through the API, or a prompt you typed to an agent), and when you
-- last went away 6 hours or more, until a shift change or a prompt in the
-- desk takes that absence up. One row.
CREATE TABLE looks (
    id      INTEGER PRIMARY KEY CHECK (id = 1),
    at      INTEGER NOT NULL,
    away_at INTEGER
) STRICT;

-- Errands gain memory's kinds: a compaction of memory's summaries (why
-- due, through the summaries it took) and a handoff of the desk's
-- conversation (why quiet or shift, through the time of the newest record
-- it read), each booked to the desk's agent; made is the summaries or
-- notes it wrote. SQLite can't change a CHECK, so the table is made again,
-- every row kept as a card errand.
CREATE TABLE errands_next (
    id            TEXT    PRIMARY KEY,
    agent_id      TEXT    NOT NULL REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    kind          TEXT    NOT NULL DEFAULT 'card' CHECK (kind IN ('card', 'compact', 'handoff')),
    why           TEXT    NOT NULL CHECK (why IN ('turn', 'opened', 'tripwire', 'due', 'quiet', 'shift')),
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
    made          INTEGER NOT NULL DEFAULT 0,
    verdict       TEXT    NOT NULL DEFAULT '' CHECK (verdict IN ('', 'fine', 'watch', 'stuck')),
    detail        TEXT    NOT NULL DEFAULT '',
    started_at    INTEGER NOT NULL,
    ended_at      INTEGER
) STRICT;
INSERT INTO errands_next (id, agent_id, why, tripwire, card_version, through, model, state, tokens_in, tokens_out, tokens_cached,
                          cost_usd, turns, wrote, yours, scrubbed, verdict, detail, started_at, ended_at)
SELECT id, agent_id, why, tripwire, card_version, through, model, state, tokens_in, tokens_out, tokens_cached,
       cost_usd, turns, wrote, yours, scrubbed, verdict, detail, started_at, ended_at FROM errands;
DROP TABLE errands;
ALTER TABLE errands_next RENAME TO errands;
CREATE INDEX errands_started ON errands (started_at);
CREATE INDEX errands_by_agent ON errands (agent_id, started_at);
CREATE INDEX errands_running ON errands (state) WHERE state = 'running';

-- +goose Down
DELETE FROM errands WHERE kind <> 'card';
CREATE TABLE errands_prev (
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
INSERT INTO errands_prev (id, agent_id, why, tripwire, card_version, through, model, state, tokens_in, tokens_out, tokens_cached,
                          cost_usd, turns, wrote, yours, scrubbed, verdict, detail, started_at, ended_at)
SELECT id, agent_id, why, tripwire, card_version, through, model, state, tokens_in, tokens_out, tokens_cached,
       cost_usd, turns, wrote, yours, scrubbed, verdict, detail, started_at, ended_at FROM errands;
DROP TABLE errands;
ALTER TABLE errands_prev RENAME TO errands;
CREATE INDEX errands_started ON errands (started_at);
CREATE INDEX errands_by_agent ON errands (agent_id, started_at);
CREATE INDEX errands_running ON errands (state) WHERE state = 'running';
DROP TABLE looks;
DROP TABLE chief_desks;
