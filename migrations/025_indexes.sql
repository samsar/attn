-- +goose Up

-- Drop unused partial index on agents(id): id is already the primary key and
-- no query filters solely by intent IN ('waiting', 'paused').
DROP INDEX IF EXISTS agents_held;

-- Conversations by agent, covering session_id and started_at order.
CREATE INDEX conversations_agent ON conversations (agent_id, started_at, session_id);

-- Partial index for pruning run arguments on old ended runs.
CREATE INDEX runs_args_ended ON runs (ended_at) WHERE args IS NOT NULL;

-- Hosted runs by folder (HostedIn) and by end time (Prune).
CREATE INDEX hosted_dir ON hosted (dir, created_at, run_id);
CREATE INDEX hosted_ended ON hosted (ended_at) WHERE ended_at IS NOT NULL;

-- Card lookups by field name (CardFieldsNamed) and version pruning by age.
CREATE INDEX card_fields_field ON card_fields (field);
CREATE INDEX card_versions_at ON card_versions (at);

-- Proposals by agent in newest-first page order (ProposalList for ended/all).
CREATE INDEX proposals_agent_made ON proposals (agent_id, made_at, id);

-- Memory note lookups, stats, and handoff counts.
CREATE INDEX memory_notes_scope_id ON memory_notes (scope, id);
CREATE INDEX memory_notes_scope_forgotten ON memory_notes (scope, forgotten_at);
CREATE INDEX memory_notes_at_source ON memory_notes (at, source);
CREATE INDEX memory_notes_handoff ON memory_notes (ref) WHERE source = 'handoff';

-- Memory summary node due ordering (DueNodes) and last merged lookup (MemoryStats).
CREATE INDEX memory_nodes_due_order ON memory_nodes (level, due_at, scope, idx) WHERE stale = 1;
CREATE INDEX memory_nodes_made ON memory_nodes (made_at) WHERE model <> '';

-- +goose Down
DROP INDEX IF EXISTS memory_nodes_made;
DROP INDEX IF EXISTS memory_nodes_due_order;
DROP INDEX IF EXISTS memory_notes_handoff;
DROP INDEX IF EXISTS memory_notes_at_source;
DROP INDEX IF EXISTS memory_notes_scope_forgotten;
DROP INDEX IF EXISTS memory_notes_scope_id;
DROP INDEX IF EXISTS proposals_agent_made;
DROP INDEX IF EXISTS card_versions_at;
DROP INDEX IF EXISTS card_fields_field;
DROP INDEX IF EXISTS hosted_ended;
DROP INDEX IF EXISTS hosted_dir;
DROP INDEX IF EXISTS runs_args_ended;
DROP INDEX IF EXISTS conversations_agent;
CREATE INDEX agents_held ON agents (id) WHERE intent IN ('waiting', 'paused');
