CREATE TABLE `conversation_summaries` (`conversation_id` text,`title` text NOT NULL DEFAULT "",`preview` text NOT NULL DEFAULT "",`step_count` integer NOT NULL DEFAULT 0,`last_modified_time` datetime NOT NULL,`workspace_uris` text NOT NULL,`status` text NOT NULL DEFAULT "",`source` text NOT NULL DEFAULT "",`project_id` text NOT NULL DEFAULT "",`agent_name` text NOT NULL DEFAULT "",`parent_conversation_id` text NOT NULL DEFAULT "",`nesting_depth` integer NOT NULL DEFAULT 0,`battle_id` text NOT NULL DEFAULT "",`winning_conversation_id` text NOT NULL DEFAULT "",`not_fully_idle` numeric NOT NULL DEFAULT false,`killed` numeric NOT NULL DEFAULT false,`last_user_input_time` datetime NOT NULL,`last_user_input_step_index` integer NOT NULL DEFAULT -1,`app_data_dir` text NOT NULL DEFAULT "",`raw_summary` blob,`group_id` text NOT NULL DEFAULT "", non_top_level NUMERIC NOT NULL DEFAULT 0, pinned NUMERIC NOT NULL DEFAULT 0, coordinator NUMERIC NOT NULL DEFAULT 0, has_waiting_steps NUMERIC NOT NULL DEFAULT 0, spawner_conversation_id TEXT NOT NULL DEFAULT '',PRIMARY KEY (`conversation_id`));
CREATE INDEX `idx_conversation_summaries_last_user_input_time` ON `conversation_summaries`(`last_user_input_time`);
CREATE TABLE search_schema_version (
			version INTEGER PRIMARY KEY
		);
CREATE TABLE conversation_parents (conversation_id TEXT PRIMARY KEY, parent_id TEXT NOT NULL) WITHOUT ROWID;
CREATE TABLE summarystore_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE INDEX idx_conversation_summaries_recency
			ON conversation_summaries (last_modified_time DESC, conversation_id ASC);
CREATE INDEX idx_conversation_summaries_top_level_recency
			ON conversation_summaries (last_modified_time DESC, conversation_id ASC)
			WHERE non_top_level = 0;
CREATE INDEX idx_conversation_summaries_spawner_recency
			ON conversation_summaries (spawner_conversation_id, last_modified_time DESC, conversation_id ASC)
			WHERE spawner_conversation_id != '';
CREATE INDEX idx_conversation_summaries_exempt_recency
			ON conversation_summaries (last_modified_time DESC, conversation_id ASC, non_top_level)
			WHERE (pinned = 1 OR coordinator = 1 OR (has_waiting_steps = 1 OR (killed = 0 AND (not_fully_idle = 1 OR status IN ('CASCADE_RUN_STATUS_RUNNING', 'CASCADE_RUN_STATUS_BUSY', 'CASCADE_RUN_STATUS_CANCELING')))));
PRAGMA user_version=3;
