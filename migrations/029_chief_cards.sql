-- +goose Up

-- A task's steps as its agent keeps them (a JSON array, '' for none) and when it
-- last wrote them; and, once it ended, what the chief checked of it and what
-- nobody did.
ALTER TABLE tasks ADD COLUMN steps TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN steps_at INTEGER;
ALTER TABLE tasks ADD COLUMN checked TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN unchecked TEXT NOT NULL DEFAULT '';

-- What the chief has for you is one line for each task, and one of no task: the
-- task it is about, why it asks, and the answers it offers (a JSON array, '' for
-- none) with the one it suggests, counted from 1, 0 for none. answer is yours,
-- answered_at when you gave it, and heard_at when the desk took it.
ALTER TABLE chief_says ADD COLUMN task_id TEXT NOT NULL DEFAULT '';
ALTER TABLE chief_says ADD COLUMN why TEXT NOT NULL DEFAULT '';
ALTER TABLE chief_says ADD COLUMN choices TEXT NOT NULL DEFAULT '';
ALTER TABLE chief_says ADD COLUMN suggest INTEGER NOT NULL DEFAULT 0;
ALTER TABLE chief_says ADD COLUMN answer TEXT NOT NULL DEFAULT '';
ALTER TABLE chief_says ADD COLUMN answered_at INTEGER;
ALTER TABLE chief_says ADD COLUMN heard_at INTEGER;

CREATE INDEX chief_says_open ON chief_says (id) WHERE seen_at IS NULL OR (answered_at IS NOT NULL AND heard_at IS NULL);

-- There is no way back down: what the tables held is in the copy attn makes
-- of attn.db before it migrates.
