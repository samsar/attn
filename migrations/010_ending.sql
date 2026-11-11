-- +goose Up

-- Done or drop ends the Claude of an agent attn hosts: you archived it and
-- had attn end its run, which attn stops
-- once its runtime hosts it, and at every poll until it has. Kept with
-- the run, so that a daemon that stops between your word and the stop
-- leaves it for the next one to end, rather than a Claude running on
-- under an agent you archived to end it.
ALTER TABLE hosted ADD COLUMN ending INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE hosted DROP COLUMN ending;
