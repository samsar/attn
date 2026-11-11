-- +goose Up

-- Where the control plane stands in each host's log: the last record of
-- the host's node it committed, by the node's id, the
-- log's epoch and the record's seq, and when that record was taken, as
-- attn dated it. A row is written in the transaction of the events its
-- record wrote, so a daemon killed between the two never replays a record
-- or skips one: what it reads after on its next start is exactly what it
-- hasn't committed. The node's log itself stays on the node's disk. A
-- host taken out of config.yaml's hosts: loses its row as its agents
-- end. Numbered 18: 16 and 17 were built beside this one, which merges
-- after both.
CREATE TABLE host_logs (
    host  TEXT    PRIMARY KEY CHECK (host != '' AND host != 'local'),
    node  TEXT    NOT NULL CHECK (node != ''),
    epoch TEXT    NOT NULL CHECK (epoch != ''),
    seq   INTEGER NOT NULL CHECK (seq >= 0),
    at    INTEGER NOT NULL
) STRICT;

-- +goose Down
DROP TABLE host_logs;
