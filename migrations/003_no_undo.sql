-- +goose Up

-- Undo is gone, and with it the need to know an agent's last intent change
-- and who made it. The event log still records every change.
ALTER TABLE agents DROP COLUMN change_seq;
ALTER TABLE agents DROP COLUMN change_source;

-- +goose Down
ALTER TABLE agents ADD COLUMN change_seq INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agents ADD COLUMN change_source TEXT NOT NULL DEFAULT '';
