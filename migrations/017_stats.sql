-- +goose Up

-- What the stats tools of attn mcp read beyond what attn kept before: the
-- usage windows over time, each conversation's tokens per day with
-- Claude's own totals beside them, where the token reader is in
-- each file, and each day's numbers, rolled up before its events are
-- pruned. None holds text a model or you wrote. Days are local
-- YYYY-MM-DD, times Unix milliseconds. The four daily tables are kept 400
-- days, a month beside the same month last year.

-- A sample of a usage window each time Claude fetched new numbers: its
-- harness and account (config_dir), the window (five_hour, seven_day),
-- when Claude fetched it, how much was used, and when it resets.
CREATE TABLE usage_samples (
    harness      TEXT    NOT NULL,
    config_dir   TEXT    NOT NULL,
    window       TEXT    NOT NULL CHECK (window IN ('five_hour', 'seven_day')),
    reported_at  INTEGER NOT NULL,
    used_percent REAL    NOT NULL,
    resets_at    INTEGER NOT NULL,
    PRIMARY KEY (harness, config_dir, window, reported_at)
) STRICT;

CREATE INDEX usage_samples_at ON usage_samples (reported_at);

-- A conversation's tokens on a local day (each response's record's
-- timestamp), of a model, from its own transcript (subagents 0) or its
-- subagents' and workflow agents' (1): responses counted once each, by
-- the API's message id, as each response's records give them.
CREATE TABLE tokens (
    session_id  TEXT    NOT NULL,
    day         TEXT    NOT NULL,
    model       TEXT    NOT NULL,
    subagents   INTEGER NOT NULL CHECK (subagents IN (0, 1)),
    responses   INTEGER NOT NULL,
    input       INTEGER NOT NULL,
    cache_write INTEGER NOT NULL,
    cache_read  INTEGER NOT NULL,
    output      INTEGER NOT NULL,
    PRIMARY KEY (session_id, day, model, subagents)
) STRICT;

CREATE INDEX tokens_day ON tokens (day);

-- Claude's own running totals of a conversation, per process of it (its
-- startTime, which a resumed process carries on): the newest it wrote,
-- and when attn read it. Claude counts requests its records never show,
-- so these are the complete count, whole conversations rather than days.
CREATE TABLE claude_totals (
    session_id    TEXT    NOT NULL,
    process       INTEGER NOT NULL,
    cost_usd      REAL    NOT NULL,
    input         INTEGER NOT NULL,
    cache_write   INTEGER NOT NULL,
    cache_read    INTEGER NOT NULL,
    output        INTEGER NOT NULL,
    lines_added   INTEGER NOT NULL,
    lines_removed INTEGER NOT NULL,
    api_ms        INTEGER NOT NULL,
    duration_ms   INTEGER NOT NULL,
    read_at       INTEGER NOT NULL,
    PRIMARY KEY (session_id, process)
) STRICT;

CREATE INDEX claude_totals_read ON claude_totals (read_at);

-- Where the token reader is in each file of a conversation: the file,
-- by its path and its device and inode, how far it read, the last
-- response it counted and the output it counted of it (so a response
-- split between two reads counts once), and the lines it skipped as too
-- long. Kept until the file is gone.
CREATE TABLE transcript_reads (
    path          TEXT    PRIMARY KEY,
    session_id    TEXT    NOT NULL,
    subagents     INTEGER NOT NULL CHECK (subagents IN (0, 1)),
    device        INTEGER NOT NULL,
    inode         INTEGER NOT NULL,
    offset        INTEGER NOT NULL,
    last_response TEXT    NOT NULL,
    last_output   INTEGER NOT NULL,
    skipped_lines INTEGER NOT NULL
) STRICT;

CREATE INDEX transcript_reads_session ON transcript_reads (session_id);

-- An agent's numbers for a local day, a row a number, by its name
-- (running_s, waits, begun…; internal/stats lists them), an integer:
-- seconds, a count, or a time in Unix milliseconds. A new number is a
-- new name, with no migration.
CREATE TABLE agent_days (
    day      TEXT    NOT NULL,
    agent_id TEXT    NOT NULL,
    metric   TEXT    NOT NULL,
    value    INTEGER NOT NULL,
    PRIMARY KEY (day, agent_id, metric)
) STRICT;

-- The days rolled up into agent_days, and when.
CREATE TABLE rolled_days (
    day TEXT    PRIMARY KEY,
    at  INTEGER NOT NULL
) STRICT;

-- +goose Down
DROP TABLE rolled_days;
DROP TABLE agent_days;
DROP TABLE transcript_reads;
DROP TABLE claude_totals;
DROP TABLE tokens;
DROP TABLE usage_samples;
