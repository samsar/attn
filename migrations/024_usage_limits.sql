-- +goose Up

-- Usage samples of any harness: which of an account's limits a window is of
-- (limit_id), the window's own name within it (window, as the harness has
-- it: five_hour, primary), and its length in minutes, null where the harness
-- doesn't say, as resets_at is. host is the host the account is on, local
-- for this Mac: the same config_dir on two machines is two accounts. Claude's
-- one limit is called claude, so its samples so far are of that.
CREATE TABLE usage_samples_new (
    host         TEXT    NOT NULL DEFAULT 'local',
    harness      TEXT    NOT NULL,
    config_dir   TEXT    NOT NULL,
    limit_id     TEXT    NOT NULL,
    window       TEXT    NOT NULL,
    minutes      INTEGER CHECK (minutes > 0),
    reported_at  INTEGER NOT NULL,
    used_percent REAL    NOT NULL,
    resets_at    INTEGER,
    PRIMARY KEY (host, harness, config_dir, limit_id, window, reported_at)
) STRICT;

INSERT INTO usage_samples_new
    SELECT 'local', harness, config_dir, harness, window,
           CASE window WHEN 'five_hour' THEN 300 ELSE 10080 END,
           reported_at, used_percent, resets_at FROM usage_samples;

DROP TABLE usage_samples;
ALTER TABLE usage_samples_new RENAME TO usage_samples;
CREATE INDEX usage_samples_at ON usage_samples (reported_at);

-- +goose Down

-- Only Claude's own samples on this Mac go back: the old table has no place
-- for a window without a reset time, and its readers join every row of a
-- window, whoever it is of.
CREATE TABLE usage_samples_old (
    harness      TEXT    NOT NULL,
    config_dir   TEXT    NOT NULL,
    window       TEXT    NOT NULL CHECK (window IN ('five_hour', 'seven_day')),
    reported_at  INTEGER NOT NULL,
    used_percent REAL    NOT NULL,
    resets_at    INTEGER NOT NULL,
    PRIMARY KEY (harness, config_dir, window, reported_at)
) STRICT;

INSERT INTO usage_samples_old
    SELECT harness, config_dir, window, reported_at, used_percent, resets_at FROM usage_samples
    WHERE host = 'local' AND harness = 'claude' AND limit_id = 'claude'
      AND window IN ('five_hour', 'seven_day') AND resets_at IS NOT NULL;

DROP TABLE usage_samples;
ALTER TABLE usage_samples_old RENAME TO usage_samples;
CREATE INDEX usage_samples_at ON usage_samples (reported_at);
