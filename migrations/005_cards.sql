-- +goose Up

-- An agent's card: what it works on, in your words. Its title, when you
-- gave one, is the agent's on the board in place of Claude's; its goal and
-- done-when say what the agent is for and how you'll know it's done. A row
-- exists only for an agent you wrote something for. Jobs (M1) write cards
-- too, with a version and who wrote each field.
CREATE TABLE cards (
    agent_id  TEXT PRIMARY KEY REFERENCES agents (id) DEFERRABLE INITIALLY DEFERRED,
    title     TEXT NOT NULL,
    goal      TEXT NOT NULL,
    done_when TEXT NOT NULL
) STRICT;

-- +goose Down
DROP TABLE cards;
