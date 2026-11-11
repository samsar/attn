-- +goose Up

-- Who set an agent's intent: you (an action), a hook (your /exit marks an
-- active agent done), the poll (a rule brought it back) or a timer. The
-- put-away view says how an agent left the board by it: you marked it
-- done, or you ended its session. Agents take it from their last intent
-- event; one whose event was pruned, or that never changed its intent,
-- has none.
ALTER TABLE agents ADD COLUMN intent_by TEXT NOT NULL DEFAULT ''
    CHECK (intent_by IN ('', 'you', 'poll', 'hook', 'timer'));

UPDATE agents SET intent_by = latest.source
FROM (SELECT agent_id, source, MAX(seq) FROM events WHERE type = 'intent' GROUP BY agent_id) AS latest
WHERE latest.agent_id = agents.id;

-- When each agent's last run ended, which is when one whose process ended
-- left the board: the put-away view reads it for every agent off it.
CREATE INDEX runs_agent ON runs (agent_id, ended_at);

-- +goose Down
DROP INDEX runs_agent;
ALTER TABLE agents DROP COLUMN intent_by;
