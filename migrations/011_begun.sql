-- +goose Up

-- Whether an agent's conversation (session_id) has begun, as attn saw it:
-- a turn of it ran, its hooks asked for a tool's permission, or the poll
-- read what only its transcript holds (Claude's
-- AI title, a response's model). Claude writes a conversation's
-- transcript from its first message, so one that never began has none,
-- and attn starts its agent again afresh, under the same id; one that had
-- begun and whose transcript is gone can't come back. A new conversation
-- in the agent (/clear) hasn't begun.
ALTER TABLE agents ADD COLUMN begun INTEGER NOT NULL DEFAULT 0 CHECK (begun IN (0, 1));

-- The agents attn kept before this, as the event log tells: begun when
-- its events show a turn of the conversation's (a run of it working, as
-- attn found it or later), a reply Claude took, a process that resumed
-- it, or a resume attn started, which each need its transcript; or when
-- its title is Claude's AI title, from its transcript. Waiting on you
-- isn't a turn: Claude names dialogs that come before any message a
-- permission prompt or input needed, as it does an approval or a
-- question, and the events keep no tool to tell them apart. Events are
-- kept 30 days: a conversation attn first saw before then, or has no
-- record of seeing, may have had turns whose events are gone, so it is
-- taken to have begun.
UPDATE agents SET begun = 1
WHERE session_id != '' AND (
    title_source = 'ai_title'
    OR NOT EXISTS (
        SELECT 1 FROM conversations
        WHERE conversations.session_id = agents.session_id
          AND conversations.started_at >= (CAST(strftime('%s', 'now') AS INTEGER) - 30 * 86400) * 1000)
    OR EXISTS (
        SELECT 1 FROM events
        WHERE events.agent_id = agents.id AND events.session_id = agents.session_id
          AND (events.type IN ('run.started', 'reply.delivered', 'resume.started')
               OR (events.type IN ('agent.adopted', 'activity')
                   AND json_extract(events.payload, '$.activity') = 'running'))));

-- A resume that started its agent afresh, its conversation never having
-- begun: what its agent's events and the board say of it.
ALTER TABLE operations ADD COLUMN fresh INTEGER NOT NULL DEFAULT 0 CHECK (fresh IN (0, 1));

-- +goose Down
ALTER TABLE operations DROP COLUMN fresh;
ALTER TABLE agents DROP COLUMN begun;
