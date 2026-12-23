-- A session OpenCode 2.5.1 left as a taken-back turn leaves it: its prompt
-- stopped with Esc before any answer, so the revert rebuilt time_idle and
-- idle_outcome from the newest surviving idle message, of which there is
-- none (core/src/session/projector.ts at v2.5.1). Its prompt is still a
-- message; no turn claims it.
INSERT INTO session_v2 (id, project_id, parent_id, slug, directory, title, version, agent, model, cost, tokens_input, tokens_output, time_created, time_updated, time_compacting, time_archived, time_suspended, time_idle, idle_outcome) VALUES ('ses_faketake0017', 'prj_fake0017', NULL, 'fake-slug-0017', '/Users/test/projects/proj-17', 'New session - 2026-10-20T08:03:20.000Z', '2.5.1', 'build', '{"id":"fake-model-1","providerID":"opencode","variant":"default"}', 0, 0, 0, 1792500200000, 1792500205000, NULL, NULL, NULL, NULL, NULL);
INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data) VALUES ('msg_fake70001', 'ses_faketake0017', 'user', 0, 1792500201000, 1792500201005, '{"text":"fake prompt taken back","files":[],"agents":[],"skills":[],"time":{"created":1792500201000}}');
