-- +goose Up

-- The transcripts attn keeps a copy of, since Claude Code deletes one that
-- goes unused (cleanupPeriodDays). A row per copy: its conversation and
-- agent, the folder under Claude's projects/ that a restore puts it back in
-- (one path element), the transcript's size and hash, the compressed copy's
-- size, the transcript's mtime as it was copied (in nanoseconds, where the
-- other times are in milliseconds: with the size, it tells whether Claude
-- has written to it since), when it was copied, when attn found Claude had
-- deleted the transcript, and when a resume last put it back.
CREATE TABLE kept_transcripts (
    session_id   TEXT    PRIMARY KEY,
    agent_id     TEXT    NOT NULL REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    dir          TEXT    NOT NULL CHECK (dir <> '' AND instr(dir, '/') = 0),
    bytes        INTEGER NOT NULL,
    stored_bytes INTEGER NOT NULL,
    sha256       TEXT    NOT NULL,
    source_mtime INTEGER NOT NULL,
    kept_at      INTEGER NOT NULL,
    gone_at      INTEGER,
    restored_at  INTEGER
) STRICT;

CREATE INDEX kept_transcripts_agent ON kept_transcripts (agent_id);

-- +goose Down
DROP TABLE kept_transcripts;
