-- +goose Up

-- How an agent's process ended when you didn't end it: its terminal
-- closed ('closed'), or it crashed or was killed ('vanished'), as its
-- hooks tell. Such an agent stays followed, shown as needing you, until
-- you change its status or a live run of it is seen; without this it
-- would leave the board as if you had ended it.
ALTER TABLE agents ADD COLUMN exit TEXT NOT NULL DEFAULT '' CHECK (exit IN ('', 'closed', 'vanished'));

-- +goose Down
ALTER TABLE agents DROP COLUMN exit;
