-- +goose Up

-- The asks attn makes of you once, ever, by name (star: a star for attn's
-- repository), and when each was first made. A row is never removed: an
-- ask made stays made.
CREATE TABLE asks (
    name     TEXT    PRIMARY KEY,
    asked_at INTEGER NOT NULL
) STRICT;

-- +goose Down
DROP TABLE asks;
