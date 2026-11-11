# Claude adapter fixtures

Every fixture is either recorded from a real Claude Code and sanitized, or
synthesized from the shape Claude Code's own code produces. None holds a real
name, cwd, session id or title.

## `agents/`: `claude agents --json` output

| File | Kind | Claude Code | What it covers |
|---|---|---|---|
| `recorded-2.1.288.json` | recorded | 2.1.288 | 9 live interactive sessions, busy and idle |
| `recorded-2.1.288-all.json` | recorded | 2.1.288 | `--all`: the same kind of list plus a completed background job (`state: done`, no `pid`, no `status`) |
| `waiting-for.json` | synthesized | 2.1.288 | `status: waiting` with each `waitingFor` 2.1.288 emits (`permission prompt`, `sandbox request`, `worker request`, `input needed`, `dialog open`, `goal proposal`) and with none |
| `background.json` | synthesized | 2.1.288 | each background `state` with and without `pid` and `status`; `blocked` with and without `waitingFor`; a `bg` record with neither `id` nor `state`; an unknown state; a job whose pid is gone |
| `unknown.json` | synthesized | 2.1.288 | no `status`, an unknown `status`, an unknown `kind`, a missing `pid`, a `pid` of the wrong type, elements that aren't objects, a duplicate pid, a pid that is gone |
| `not-array.json` | synthesized | — | a top level that isn't an array |
| `malformed.json` | synthesized | — | JSON cut short |
| `empty.json` | synthesized | 2.1.288 | no sessions |

Recorded files were sanitized with jq: every `cwd` became
`/Users/test/projects/proj-<n>`, names `proj-<n>-q<n>`, session ids
`00000000-0000-4000-8000-<n>` and job ids `a1b2c3d4`. Pids, `startedAt`,
`kind`, `status` and `state` are as recorded, and so are the key order and the
2-space indent.

Waiting entries are synthesized because recording one would mean driving a
live session into a dialog. Their shape follows 2.1.288's builder: `waitingFor`
appears only while `status` is `waiting` (or a background job is `blocked`),
and unset fields are omitted, never null.

## `sessions/`: the session registry, `<config>/sessions/<pid>.json`

Synthesized with the field set 2.1.288 writes (`pid`, `sessionId`, `cwd`,
`startedAt`, `procStart`, `version`, `peerProtocol`, `peerFeatures`, `kind`,
`entrypoint`, `pidDomain`, `messagingSocketPath`, `name`, `nameSource`,
`nameSince`, `updatedAt`, `status`, `statusUpdatedAt`).

| File | What it covers |
|---|---|
| `1001.json` | an interactive session waiting on a permission prompt |
| `1002.json` | an SDK session (`entrypoint: sdk-cli`), which attn ignores |
| `1003.json` | a record cut short |

The tests copy this directory into a temporary config directory and add a
`<pid>.<64 hex>.key` file with mode 0000 beside the records, as Claude keeps
one beside each, to show the adapter never opens it.

Transcripts are never copied from real sessions: the tests write synthetic
ones.

## `parked/`: a session Claude parked as a background job

Synthesized with the shapes Claude Code 2.1.292 writes when ← at a session's
prompt parks it as a background job: `agents.json` as `claude agents --json`
lists them then, and
`sessions/` as the registry holds them, every value faked. Each record's
`procStart` is the second the tests' fake kernel gives every pid, but 3103's.

| File | What it covers |
|---|---|
| `agents.json` | an interactive session; the job it parked (`id` 5f3e9a1c, its fork's session id starting with the job's id, `status: idle`, `state: blocked`, no `waitingFor`), named as the session was; an ordinary job |
| `sessions/3105.json` | the parked session: `kind: interactive`, `parkedJobId: 5f3e9a1c`, no longer listed |
| `sessions/2101.json` | the job's own record: `kind: bg`, its `jobId`, `nameSource: auto` |
| `sessions/2103.json` | a spare under Claude's daemon (`spare: true`, an `agent` and a `jobId` of its own), which Claude doesn't list |
| `sessions/3102.json` | a session parked on a job Claude doesn't list |
| `sessions/3103.json` | a record an earlier process of pid 3103 left, parked on the ordinary job: its `procStart` isn't the live process's |
| `sessions/9001.json` | a session parked on the job whose process is gone |
| `sessions/1201.json` | the listed session's record |

The tests put `jobs/state-2.1.304.json` (below) in place as the parked job's
state, `<config>/jobs/5f3e9a1c/state.json`.

## `jobs/`: a background job's state, `<config>/jobs/<id>/state.json`

Synthesized with the keys Claude Code 2.1.304 writes for a session handed over
to its background host (as checked on 2026-10-19, with its 2026-10-20
additions), every value faked.

| File | What it covers |
|---|---|
| `state-2.1.304.json` | a session handed over with ← and not yet sent a prompt: `state: working`, `tempo: blocked`, `needs: send a prompt to start`, `interactiveLineage: true`, a `detail` of conversation text, and a `providerEnv` with a value that must never pass through. The tests derive every other case from it (Claude's question, an API error, a tempo moved on, half-written, too large) |

## `transcripts/`: transcripts, `<config>/projects/<enc(cwd)>/<session>.jsonl`

Synthesized with the record shapes 2.1.289 writes (`type`, `message.model`,
`message.usage` with its `iterations`, `ai-title`, a `system` record of
subtype `compact_boundary` with its `compactMetadata`), every value faked.

| File | What it covers |
|---|---|
| `synthesized-2.1.289.jsonl` | two prompts and two responses, an ai-title, and a prompt and a response that mention the markers attn looks for in their text |
| `compacted-2.1.289.jsonl` | the same, then a compaction and a synthetic API error after it: no context to count until the next response |
| `conversation-2.1.292.jsonl` | a conversation as an agent's Transcript tab reads it, with the field order and shapes 2.1.292 writes (`parentUuid` first for user, assistant, attachment and system records, `type` first for Claude Code's own): every record type live transcripts hold (user, assistant, attachment, system, ai-title, mode, permission-mode, last-prompt, file-history-snapshot, queue-operation, pr-link, atis-latch) and every content block (text, image, thinking, tool_use, tool_result as a string and as blocks, an error); a slash command and its output, a caveat, `isMeta` records, a prompt typed while Claude worked (`queued_command`), a background task's end (`promptSource: system`), an interruption, a parallel Read and Grep whose results come after both calls, an MCP tool, an Agent call with a sidechain record, an API error and a synthetic message, a compaction and its summary, a warning, and wide runes and an emoji |
| `facts-2.1.304.jsonl` | what the facts since you last looked are read from, with the shapes 2.1.304 writes (`pr-link` with `prNumber`, `prRepository`, `prUrl`, `timestamp`; Bash calls with `command` and `description`; `tool_result` with `is_error`), as checked on live transcripts on 2026-10-19 (shapes and counts only): a prompt, an Edit and a `gh pr create` linking PR 7 before 09:30; after it, a prompt, a Write and an Edit, a commit on standard input from a here-document (`git commit -q -F - <<'MSG'`, the most common form) and one that failed (`-m "$(cat <<'EOF' …)"`), a command whose output reads like a commit and a pr-link, a second PR, PR 7 linked again twice, thinking, and Claude's last words |

## `work/`: one conversation's background work

Synthesized with the shapes Claude Code 2.1.295 writes (as checked on
2026-10-08), every value faked. The
tests copy it into a temporary config directory and a temporary task output
directory, filling in `{{SESSIONDIR}}` (the conversation's directory beside its
transcript) and `{{TASKS}}` (its task output directory).

| File | What it covers |
|---|---|
| `transcript.jsonl` | the conversation, with the field order 2.1.295 writes: an Agent call (`run_in_background` the string `"true"`) and its result (`agentId`, `outputFile`); a Workflow call by its script and its result (`taskId`, `runId`, `transcriptDir`); a Bash command run in the background and one sent there (`timedOutAfterMs`), each with its `backgroundTaskId`; a Monitor and its `taskId`; a `claude --bg` command whose output prints the job's id; an ordinary Bash command; a sidechain's own Agent call; queued notifications (`queue-operation`, `enqueue`): a monitor's event (no status), the subagent's end (and its delivery as a user record with `promptSource: system`, later), the sent-away command's failure with its output file, the end of a task a subagent started; a TaskStop of the workflow; the monitor's end as a `queued_command` attachment; the workflow's stopped notification |
| `subagents/agent-a0b1c2d3e4f500001.jsonl`, `.meta.json` | the subagent's transcript, every record `isSidechain: true` with its `agentId`: its prompt, its words, a Grep and its result; and its meta |
| `subagents/workflows/wf_000000000001/` | the workflow's run: `journal.jsonl` (`launched`, two agents `started`, one `result`), and each agent's transcript and meta (`workflowPhase`) |
| `tasks/bsh000001.output`, `tasks/bsh000002.output` | the two commands' output, one with a color escape and a tab |

## `globalconfig/`: Claude's global config, `~/.claude.json`

Synthesized with the keys and shapes 2.1.289 writes (as checked on
2026-10-04), every value faked: the
account's ids, email and names are made up, and must never pass through.

| File | What it covers |
|---|---|
| `cached-2.1.289.json` | a signed-in account and its usage cached by `/usage`: the 5-hour and 7-day windows (a whole and a fractional percent, resets with microseconds), the other windows `null`, the extra-usage, limits and spend blocks; projects, tips and other keys attn skips. The tests derive every other case from it |

## `hooks/`: each hook event's input on stdin

Synthesized with the field set 2.1.289's builders write for each event (as
checked on 2026-10-04, with the fixes after it), every value faked; the
prompt, the transcript path, tool
input and output, task descriptions and commands, and the last message all
hold words attn must never pass on. One file per event, named after it, and:

| File | What it covers |
|---|---|
| `PermissionRequest-question.json`, `PermissionRequest-plan.json` | an AskUserQuestion, and ExitPlanMode's plan |
| `PermissionRequest-subagent.json`, `PostToolUse-subagent.json` | events fired inside a subagent (`agent_id`) |
| `Stop.json` | a turn's end with nothing left running in the background (`background_tasks` and `session_crons` empty) |
| `Stop-background.json` | a turn's end that leaves a subagent, a pending workflow, a shell command and a monitor running |
| `SubagentStop.json` | that subagent's end: its own task still listed as running |
