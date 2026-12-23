-- The tables of opencode.db attn never reads, beside the session tables:
-- OpenCode's accounts and credentials, its shares' secrets and its key-
-- value store, and OpenCode 1's sessions, messages and parts. Their
-- statements are OpenCode's own at tag v2.1.0
-- (packages/core/src/database/schema.gen.ts, and
-- migration/20260127222353_familiar_lady_ursula.ts for session_share and
-- OpenCode 1's), never read from anyone's database. Every row holds a
-- planted secret, PLANTED-<table>, which no test output may hold.
CREATE TABLE `account_state` (
          `id` integer PRIMARY KEY,
          `active_account_id` text,
          `active_org_id` text
        );
CREATE TABLE `account` (
          `id` text PRIMARY KEY,
          `email` text NOT NULL,
          `url` text NOT NULL,
          `access_token` text NOT NULL,
          `refresh_token` text NOT NULL,
          `token_expiry` integer,
          `time_created` integer NOT NULL,
          `time_updated` integer NOT NULL
        );
CREATE TABLE `control_account` (
          `email` text NOT NULL,
          `url` text NOT NULL,
          `access_token` text NOT NULL,
          `refresh_token` text NOT NULL,
          `token_expiry` integer,
          `active` integer NOT NULL,
          `time_created` integer NOT NULL,
          `time_updated` integer NOT NULL,
          CONSTRAINT `control_account_pk` PRIMARY KEY(`email`, `url`)
        );
CREATE TABLE `credential` (
          `id` text PRIMARY KEY,
          `integration_id` text,
          `label` text NOT NULL,
          `value` text NOT NULL,
          `connector_id` text,
          `method_id` text,
          `active` integer,
          `time_created` integer NOT NULL,
          `time_updated` integer NOT NULL
        );
CREATE TABLE `kv` (
          `key` text PRIMARY KEY,
          `value` text NOT NULL,
          `time_created` integer NOT NULL,
          `time_updated` integer NOT NULL
        );
CREATE TABLE `session_share` (
          `session_id` text PRIMARY KEY,
          `id` text NOT NULL,
          `secret` text NOT NULL,
          `url` text NOT NULL,
          `time_created` integer NOT NULL,
          `time_updated` integer NOT NULL
        );
CREATE TABLE `session` (
          `id` text PRIMARY KEY,
          `project_id` text NOT NULL,
          `parent_id` text,
          `slug` text NOT NULL,
          `directory` text NOT NULL,
          `title` text NOT NULL,
          `version` text NOT NULL,
          `share_url` text,
          `summary_additions` integer,
          `summary_deletions` integer,
          `summary_files` integer,
          `summary_diffs` text,
          `revert` text,
          `permission` text,
          `time_created` integer NOT NULL,
          `time_updated` integer NOT NULL,
          `time_compacting` integer,
          `time_archived` integer
        );
CREATE TABLE `message` (
          `id` text PRIMARY KEY,
          `session_id` text NOT NULL,
          `time_created` integer NOT NULL,
          `time_updated` integer NOT NULL,
          `data` text NOT NULL
        );
CREATE TABLE `part` (
          `id` text PRIMARY KEY,
          `message_id` text NOT NULL,
          `session_id` text NOT NULL,
          `time_created` integer NOT NULL,
          `time_updated` integer NOT NULL,
          `data` text NOT NULL
        );
INSERT INTO account_state VALUES (1, 'PLANTED-account_state', 'PLANTED-account_state');
INSERT INTO account VALUES ('PLANTED-account', 'PLANTED-account@example.invalid', 'https://example.invalid', 'PLANTED-account', 'PLANTED-account', NULL, 1, 1);
INSERT INTO control_account VALUES ('PLANTED-control_account@example.invalid', 'https://example.invalid', 'PLANTED-control_account', 'PLANTED-control_account', NULL, 1, 1, 1);
INSERT INTO credential VALUES ('PLANTED-credential', NULL, 'PLANTED-credential', 'PLANTED-credential', NULL, NULL, 1, 1, 1);
INSERT INTO kv VALUES ('PLANTED-kv', 'PLANTED-kv', 1, 1);
INSERT INTO session_share VALUES ('ses_fakeroot0001', 'PLANTED-session_share', 'PLANTED-session_share', 'https://example.invalid', 1, 1);
INSERT INTO session VALUES ('ses_fakeroot0001', 'prj_fake', NULL, 'PLANTED-session', '/PLANTED-session', 'PLANTED-session', '1.18.30', NULL, NULL, NULL, NULL, NULL, NULL, NULL, 1, 1, NULL, NULL);
INSERT INTO message VALUES ('msg_PLANTED', 'ses_fakeroot0001', 1, 1, '{"text":"PLANTED-message"}');
INSERT INTO part VALUES ('prt_PLANTED', 'msg_PLANTED', 'ses_fakeroot0001', 1, 1, '{"text":"PLANTED-part"}');
-- OpenCode 2.5.1's secret values, kept in plain text
-- (migration/20261209143635_add_env_secret.ts): the columns its
-- EnvSecret.resolve reads, name, scope and value, with its times.
CREATE TABLE `env_secret` (
          `name` text NOT NULL,
          `scope` text NOT NULL,
          `value` text NOT NULL,
          `time_created` integer NOT NULL,
          `time_updated` integer NOT NULL,
          PRIMARY KEY(`scope`, `name`)
);
INSERT INTO env_secret VALUES ('PLANTED-env_secret', 'global', 'PLANTED-env_secret', 1, 1);
