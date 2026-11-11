-- +goose Up

-- The harness each agent, and each run attn hosts, is of (harnesses step
-- 2): its id, as attn.db, config.yaml, the API and the node contract all
-- name it (claude; opencode and codex with their own steps). Every agent
-- and hosted run kept before is Claude's, the only harness attn ran. An
-- agent keeps its harness for good, since a conversation never moves from
-- one harness to another, so a write never changes it. A run with no
-- process of its own is keyed by its harness's prefix, and runs,
-- conversations, operations and cards belong to an agent: none of them
-- names a harness of its own. The CHECK lists no harnesses: SQLite can't
-- change a CHECK without making the table again, which every harness to
-- come would then have to.
ALTER TABLE agents ADD COLUMN harness TEXT NOT NULL DEFAULT 'claude' CHECK (harness != '');
ALTER TABLE hosted ADD COLUMN harness TEXT NOT NULL DEFAULT 'claude' CHECK (harness != '');

-- +goose Down
ALTER TABLE hosted DROP COLUMN harness;
ALTER TABLE agents DROP COLUMN harness;
