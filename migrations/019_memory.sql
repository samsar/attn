-- +goose Up

-- The chief of staff's memory: a log of one-line notes per scope, an FTS5
-- index over their words, and a tree of summaries over each log that the
-- compactor merges. A scope is you, project:<folder> (a Claude Code
-- worktree counted as its repository's) or agent:<id>. Notes are the
-- truth: never pruned by age, kept until you forget them.

-- A note: its id (the index's rowid, which a VACUUM never renumbers, as
-- an integer primary key's isn't), its scope, its place in the scope's log
-- (from 0 and dense: the next note's is the scope's count), when, its one
-- line (280 bytes at most, cleaned and scrubbed before it lands), who wrote
-- it, where it came from (the desk's conversation and record), and when it
-- was forgotten. A forgotten note's text is empty, its place kept.
CREATE TABLE memory_notes (
    id           INTEGER PRIMARY KEY,
    scope        TEXT    NOT NULL CHECK (scope = 'you' OR scope LIKE 'project:/%' OR scope LIKE 'agent:_%'),
    pos          INTEGER NOT NULL CHECK (pos >= 0),
    at           INTEGER NOT NULL,
    text         TEXT    NOT NULL CHECK (length(CAST(text AS BLOB)) <= 280),
    source       TEXT    NOT NULL CHECK (source IN ('you', 'chief', 'handoff', 'card', 'extraction')),
    ref          TEXT    NOT NULL DEFAULT '',
    forgotten_at INTEGER,
    UNIQUE (scope, pos)
) STRICT;

CREATE INDEX memory_notes_at ON memory_notes (at);

-- The notes' words, external content kept by the triggers below: a
-- forgotten note's row deleted with its words, an empty line never
-- indexed.
CREATE VIRTUAL TABLE memory_fts USING fts5 (
    text,
    content = 'memory_notes',
    content_rowid = 'id',
    tokenize = 'unicode61 remove_diacritics 2'
);

-- +goose StatementBegin
CREATE TRIGGER memory_notes_insert AFTER INSERT ON memory_notes WHEN new.text <> '' BEGIN
    INSERT INTO memory_fts (rowid, text) VALUES (new.id, new.text);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER memory_notes_delete AFTER DELETE ON memory_notes WHEN old.text <> '' BEGIN
    INSERT INTO memory_fts (memory_fts, rowid, text) VALUES ('delete', old.id, old.text);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER memory_notes_update AFTER UPDATE OF text ON memory_notes BEGIN
    INSERT INTO memory_fts (memory_fts, rowid, text) SELECT 'delete', old.id, old.text WHERE old.text <> '';
    INSERT INTO memory_fts (rowid, text) SELECT new.id, new.text WHERE new.text <> '';
END;
-- +goose StatementEnd

-- A summary: its scope, level (1 and up) and index, covering the notes
-- [idx·2^level, (idx+1)·2^level); its line (280 bytes at most), when and
-- by which model it was merged; whether it is due (stale), since when, and
-- its generation, raised each time it comes due again, so a merge read
-- before a forget never lands; and how many answers in a row the
-- compactor refused for it, past which attn merges it alone.
CREATE TABLE memory_nodes (
    scope   TEXT    NOT NULL,
    level   INTEGER NOT NULL CHECK (level >= 1),
    idx     INTEGER NOT NULL CHECK (idx >= 0),
    text    TEXT    NOT NULL DEFAULT '' CHECK (length(CAST(text AS BLOB)) <= 280),
    made_at INTEGER,
    model   TEXT    NOT NULL DEFAULT '',
    stale   INTEGER NOT NULL DEFAULT 1 CHECK (stale IN (0, 1)),
    due_at  INTEGER NOT NULL,
    gen     INTEGER NOT NULL DEFAULT 1,
    refused INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (scope, level, idx)
) STRICT;

CREATE INDEX memory_nodes_due ON memory_nodes (due_at) WHERE stale = 1;

-- +goose Down
DROP TABLE memory_nodes;
DROP TRIGGER memory_notes_update;
DROP TRIGGER memory_notes_delete;
DROP TRIGGER memory_notes_insert;
DROP TABLE memory_fts;
DROP TABLE memory_notes;
