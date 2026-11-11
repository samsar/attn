-- +goose Up

-- An agent's slice of the event log, newest first: its view's Events tab
-- pages through it, and how each of its conversations ended is read from
-- it, so neither scans every agent's events.
CREATE INDEX events_agent ON events (agent_id, seq);

-- +goose Down
DROP INDEX events_agent;
