-- What OpenCode 2.4.0 does to a response written before it when it writes that response again
-- (packages/core/src/session/projector.ts, prepareAssistantParts, at tag v2.4.0): each part of its inline content
-- becomes a row of session_part, from ordinal 0 in content order, and its content empties. Applied to every response
-- of sessions-2.1.0.sql and messages-2.1.2.sql, loaded over schema-2.4.0.sql, so their every part is a row. Each row
-- takes its message's times, so their reads' times and cursors are those of their inline reads.
INSERT INTO session_part (message_id, session_id, ordinal, type, call_id, time_created, time_updated, data)
	SELECT m.id, m.session_id, c.key, json_extract(c.value, '$.type'),
		CASE json_extract(c.value, '$.type') WHEN 'tool' THEN json_extract(c.value, '$.id') END,
		m.time_created, m.time_updated, c.value
	FROM session_message m, json_each(m.data, '$.content') c WHERE m.type = 'assistant';
UPDATE session_message SET data = json_set(data, '$.content', json('[]')) WHERE type = 'assistant';
