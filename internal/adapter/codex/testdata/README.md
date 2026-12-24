# Codex adapter fixtures

Recorded from a real Codex 0.180.0 on 2026-12-23 and faked, or made up from
its source at tag `rust-v0.180.0` where a table says so. None holds a real
name, folder, account, session id, title, prompt, reply or credential. Ids
are `01b00000-0000-7000-8000-…` and `…_fake…`, folders are under
`/Users/test`, times count from a fake 2026-01-02T13:00:00Z, and every text
is `fake …`. What attn must never show, log or keep (a system prompt, a
developer message, encrypted reasoning, an account's ids) holds a
`PLANTED-…` marker, so a test can prove it is dropped.

## `hooks-0.180.0/`: hook payloads

One file per payload a hook got on stdin, named by event, then by what tells
it apart: the source, the request's kind and status, the tool, `child` for
one from a subagent, `never` for a run with `-a never`. Recorded, except
two, which are rewritten from recorded ones to a shape seen live:
`SessionStart-startup.json` (its `permission_mode`) and
`PostModelRequest-sampling-failed.json` (its `status`, `error` and nulls).

| File | What it covers |
|---|---|
| `SessionStart-{startup,resume}.json` | sent at the first prompt after opening or resuming, not at opening |
| `SessionStart-startup-never.json` | `-a never -s read-only`, which Codex reports as `bypassPermissions` |
| `UserPromptSubmit.json`, `UserPromptSubmit-child.json` | your prompt, and a subagent's, whose `agent_id` is the only sign it isn't yours |
| `PreToolUse-*`, `PostToolUse-*` | a command, a blocking question (`request_user_input`), a subagent's spawn, an MCP tool, a subagent's command |
| `PermissionRequest-bash.json` | an ask; the same payload whether you or the automatic reviewer answers it |
| `PreModelRequest-*`, `PostModelRequest-*` | a request for a turn or a compaction; completed, failed, cancelled |
| `PreCompact-manual.json`, `PostCompact-manual.json` | `/compact`, which sends no `UserPromptSubmit` and no `Stop` |
| `SubagentStart.json`, `SubagentStop.json` | `transcript_path` is the child's in the first and the root's in the second |
| `Stop.json`, `Interrupt.json`, `SessionEnd.json` | a turn's end, an interrupted turn, a thread unloaded |

## `rollouts-0.180.0/`: sessions on disk

Recorded, every line in order. `world_state`, `compacted`, tool lists and
developer messages are cut to stubs. `used_percent` is moved to made-up
values.

| File | Thread (last digits) | What it covers |
|---|---|---|
| `turns.jsonl` | `…01` | turns, each from its `task_started`: a reply; one ending with a background command running and an async question; an ask the automatic reviewer allowed; an ask you allowed, which leaves no line of its own; one that failed (`task_complete` with `error`); one interrupted (`turn_aborted`). Two turns are left out and `ordinal` is renumbered |
| `guardian.jsonl` | `…02` | the automatic reviewer's own thread for that ask (`thread_source` `guardian_review`), with its own tokens |
| `root.jsonl` | `…03` | a thread made with `thread/start` and named before its first prompt; a subagent; a blocking question answered in Plan mode; `/compact`; a plan proposed; a turn steered midway |
| `child.jsonl` | `…04` | its subagent (`parent_thread_id`, and `session_id` the root's) |
| `fork.jsonl` | `…05` | a fork before its first prompt: no history of its own, only `history_base`, and `ordinal` from the parent's |
| `killed.jsonl` | `…06` | a `--no-daemon` run (`source` `cli`), its last turn cut off by SIGTERM: no `task_complete`, no `turn_aborted` |

## `rate-limits-0.180.0/`: usage

Each case in both forms: `token_count-*.jsonl`, the rollout's line, and
`read-*.json`, the app-server's answer to `account/rateLimits/read`.
`recorded` has the recorded shape with made-up values. **The rest were never
seen live.** They are made up from the source at `rust-v0.180.0` (paths under
`codex-rs/`). The rollout form is `RateLimitSnapshot` and `RateLimitWindow`
in `protocol/src/protocol.rs`; the answer is `GetAccountRateLimitsResponse`
in `app-server-protocol/src/protocol/v2/account.rs`.

| Case | Shape comes from |
|---|---|
| `synthetic-null-length` | `window_minutes: Option<i64>`, null when the header is missing (`codex-api/src/rate_limits.rs`, `parse_rate_limit_window`) or the backend sends 0 or less (`backend-client/src/client.rs`, `window_minutes_from_seconds`) |
| `synthetic-null-secondary` | `secondary: Option<RateLimitWindow>`; a weekly window alone, as in `tui/src/chatwidget/tests/status_and_layout.rs` |
| `synthetic-second-limit` | `codex_other`, as in `app-server/tests/suite/v2/rate_limits.rs`; the rollout names one limit per line, the answer maps them by id |
| `synthetic-over-100` | the comment on `used_percent`, "Can exceed 100" (`protocol/src/protocol.rs`), rounded to an integer in the answer (`account.rs`) |

## `osc7501-0.180.0/`: program status

The OSC 7501 records of six probe panes, byte for byte as
`tmux pipe-pane -O` passed them, everything between them cut: `startup` (the
folder and hook prompts, then turns, one with a background command, one with
an ask), `turn-done`, `approval`, `question-compaction`, `error`,
`interrupted`.

## `app-server-0.180.0/`: other answers

Written by hand to recorded shapes, cut to the fields attn may read.

| File | What it covers |
|---|---|
| `hooks-list.json` | `hooks/list`: a trusted, an untrusted and a modified hook. The hashes are fakes and match nothing |
| `thread-read-statuses.json` | `thread/read` in each status seen, keyed by what was happening |

## `session_index-0.180.0.jsonl`, `schema-0.180.0.sql`

Names are appended, so the last line for an id wins; made up in the recorded
shape. The schema is `threads` and `thread_spawn_edges` of `state_5.sqlite`,
statements only, read with `sqlite3 -readonly`; no row was copied.
