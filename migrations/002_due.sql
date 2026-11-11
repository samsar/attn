-- +goose Up

-- An agent you held until a time (a pause, or a wait on a time) whose
-- time came while no live run of it was seen: its process had ended, or
-- attn couldn't see it. It stays followed, shown as needing you once its
-- process is gone, until you change its status or a live run of it is
-- seen; without this it would leave the board just when you asked to be
-- reminded of it.
ALTER TABLE agents ADD COLUMN due INTEGER NOT NULL DEFAULT 0 CHECK (due IN (0, 1));

-- +goose Down
ALTER TABLE agents DROP COLUMN due;
