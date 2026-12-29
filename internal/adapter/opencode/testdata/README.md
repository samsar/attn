# OpenCode adapter fixtures

Every fixture is either recorded from a real OpenCode 2.1.0 as statements
alone, or synthesized from the shapes OpenCode's own code produces at tag
`v2.1.0`, `v2.1.2` or `v2.4.0` (each its source tarball, whose sha256
matches Homebrew's formula). None holds a real name, folder, session id,
title, prompt or credential: every value is a fake.

## `schema-2.1.0.sql`: the session tables

| What | Kind | What it covers |
|---|---|---|
| `session_v2`, `session_message`, `session_pending` and their indexes | recorded, statements only | the tables attn reads (`session_v2` and `session_message`), as an `opencode.db` OpenCode migrated in place has them |

Recorded read-only (`sqlite3 -readonly opencode.db '.schema session_v2'`, and
so for the other two): statements only, no row read, no other table opened.
Checked against `packages/core/src/database/schema.gen.ts`: the same columns;
`session_v2`'s last five sit where OpenCode's migrations added them, not where
a fresh database has them, which no read of attn's depends on. OpenCode 2.1.2
has the same columns in all three (checked 2026-10-21, against an installed
2.1.2's database and `v2.1.2`'s `core/src/session/sql.ts`), so the file
stands for both.

## `forbidden-2.1.0.sql`: the tables attn never reads

OpenCode's `account`, `account_state`, `control_account`, `credential`,
`session_share` and `kv`, and OpenCode 1's `session`, `message` and `part`,
from OpenCode's own statements (`schema.gen.ts`; migration
`20260127222353_familiar_lady_ursula.ts` for `session_share` and OpenCode 1's
tables), never from anyone's database. Each row holds a planted secret,
`PLANTED-<table>`, which a test proves no read of attn's returns. It also
holds OpenCode 2.5.1's `env_secret`, which keeps secret values in plain text
(migration `20261209143635_add_env_secret.ts`), with the columns its
`EnvSecret.resolve` reads.

## `sessions-2.5.1.sql`: a turn taken back

Synthesized: one session, `ses_faketake0017`, as 2.5.1 leaves it when you
stop a prompt with Esc before any answer: the revert rebuilds `time_idle`
and `idle_outcome` from the newest surviving `idle` message, of which there
is none (`core/src/session/projector.ts`). Its prompt stays a message; no
turn claims it.

## `sessions-2.1.0.sql`: sessions and their messages

Synthesized: ids `ses_fake…`, folders `/Users/test/projects/proj-<n>`, titles
`proj-<n> task`, times from a fixed fake in milliseconds, every cost 0.

| Session | What it covers |
|---|---|
| `ses_fakeroot0001` | a root a turn claims, with five subagents its `subagent` tool made (agent `general`): four released, `succeeded`; one claimed |
| `ses_fakedone0002` | a turn ended `succeeded`, with its `idle` message |
| `ses_fakeintr0003` | a turn ended `interrupted` |
| `ses_fakefail0004` | a turn ended `failed`, its `idle` message naming the error's type |
| `ses_fakenew00005` | never prompted: OpenCode's stand-in title (`New session - <time>`), no turn's end |
| `ses_fakecmpt0006` | a session OpenCode 1 left compacting (`time_compacting`, which OpenCode 2 never sets), claimed by a turn |
| `ses_fakearch0007` | archived |
| `ses_fakev1aa0008`, `ses_fakev1bb0009` | migrated from OpenCode 1 (`version` 1.18.30, no `idle`) |
| `ses_fakerun00010` | an `opencode run` session, claimed, which no TUI shows |

Messages of every type 2.1.0 writes (`user`, `assistant`, `system`, `idle`,
`agent-switched`, `model-switched`, `location-switched`, `synthetic`, `skill`,
`shell`, `compaction` running, completed and failed), an assistant's content
holding `text`, `reasoning` and `tool` parts, the tools in each state
(`completed`, `error`, `running`, `streaming`).

## `messages-2.1.2.sql`: what sessions say

Synthesized in 2.1.2's shapes (`schema/src/session-message.ts`,
`core/src/session/message-updater.ts`, `core/src/tool/plugin/*.ts`,
`core/src/codemode/tool.ts`, `core/src/session/subagent-completion.ts`), over
the sessions of `sessions-2.1.0.sql` and four of its own: ids `ses_fake…`,
messages `msg_fake2…`, folders under `/Users/test/projects`. Every text a
record never shows (reasoning, a tool's input but the field its line shows,
an update's text, a compaction's summary, a subagent's output in a
background end) holds a `PLANTED-…` marker, which the tests hold out of what
they must not show.

| Session | What it covers |
|---|---|
| `ses_fakemsgs0011` | a root a turn claims, `seq` from 4 with gaps, messages updated in place: what it switched (agent, model, folder); a prompt; an update with a description; a skill; a response holding reasoning (2.1's `native` and 2.0.32's `state`), a reply and every tool's input keys (`shell` exiting 0 and 1, `edit` and `patch` with `metadata.files`, `write`, `read`, `grep`, `glob`, `webfetch` failed, `websearch`, `skill`, `execute` with nested `toolCalls`, an edit among them, an MCP tool); a 300 KB output; `subagent` calls foreground and background, naming their sessions; commits exiting 0 and 1; `bash` in a 2.1 session, failed; a turn's end; a `!` command; a compaction; background ends with and without a description; and a turn running, a call running and one streaming its input; tokens and a cost above zero |
| `ses_fakekid00012`, `ses_fakekid00013`, `ses_fakegkid0014` | its subagents: a foreground one finished, which made a grandchild whose turn failed; a background one claimed, OpenCode's stand-in its title |
| `ses_fakeintr0003` | a response OpenCode was retrying as its next step began, then one aborted, holding a shell call that outran its timeout and one killed by a signal, then plugins' tools (one holding shell's metadata keys in other types, three taking `shell`'s, `patch`'s and `execute`'s names with their keys in types those never write, and a `shell` whose exit code is past int64), before its interrupted turn's end |
| `ses_fakev1aa0008` | OpenCode 1's migrated session, `seq` dense from 0: `bash`, `read` by `filePath`, an update without a description |

## `schema-2.4.0.sql`: the session tables of OpenCode 2.4

`session_v2`, `session_message` and `session_part` with their indexes, as a
database OpenCode 2.4.0 creates has them: written by hand from
`packages/core/src/database/schema.gen.ts` at `v2.4.0`, statements only, no
database read. `session_part` is also what migration
`20261029002625_session_part` adds to a database migrated in place. 2.4.0
has no `session_pending` (migration `20261025154125_drop_session_pending`).
The rows of `sessions-2.1.0.sql` and `messages-2.1.2.sql` load over it, as
a database 2.4 migrated in place holds them.

## `messages-2.4.0.sql`: responses whose parts are rows

Synthesized in 2.4.0's shapes (`core/src/session/sql.ts` and `projector.ts`,
`schema/src/session-message.ts`): a response's parts are rows of
`session_part`, keyed by `message_id` and ordered by `ordinal`, each row's
times its events' times; its `session_message` row keeps an empty
`content`. Ids `ses_fake…`, messages `msg_fake5…`, folders under
`/Users/test/projects`. Every text a record never shows (reasoning, a
tool's input but the field its line shows, a patch's body, a subagent's
prompt, execute's nested input) holds a `PLANTED-split-…` marker.

| Session | What it covers |
|---|---|
| `ses_fakeprts0015` | a root a turn claims, continued in 2.4 after a turn written before it (its response inline); a response whose parts are rows, inserted out of order with an ordinal missing: reasoning, replies, shell calls exiting 0 and 1, an edit, a patch, `execute` with a nested write, a 300 KB output, `webfetch` failed, a `subagent` call naming its session, a commit; a response holding both shapes (a row, then inline content), as a build before 2.4 leaves one it wrote to after 2.4 split it; a response running, its row untouched since it began, a call running and one streaming its input |
| `ses_fakeprtk0016` | its subagent, finished, its words in a part row |

## `split-2.4.0.sql`: every response moved into rows

Not data but two statements: what 2.4.0 does to a response written before
it when it writes that response again (`core/src/session/projector.ts`,
`prepareAssistantParts`): each inline part becomes a row, from ordinal 0 in
content order, and `content` empties. Applied over `sessions-2.1.0.sql` and
`messages-2.1.2.sql` on `schema-2.4.0.sql`, so the same sessions read from
rows alone; each row takes its message's times.

## `events-2.1.0/`: the events attn's server plugin passes on

One JSON file per kind, in the envelope OpenCode's bus encodes (`id`, `type`,
`created`, `data`, and `durable` for a durable one), synthesized from
`schema/src/{session-event,session-status-event,permission,form}.ts`.

| File | What it covers |
|---|---|
| `session.created.json`, `session.created-child.json` | a root's creation, and a subagent's, naming its parent |
| `session.execution.{started,succeeded,failed}.json` | a turn's start and ends; the failure's message and response planted |
| `session.execution.interrupted-{user,shutdown}.json` | an interrupt you made, and one a shutdown made, which the next server resumes |
| `session.status-{retry,busy}.json` | a retry (its message planted), and a status that says no more than the turn's events |
| `session.compaction.started.json` | a compaction |
| `permission.asked.json`, `permission.asked-child.json` | an ask, and a subagent's; their metadata planted |
| `permission.replied.json` | its reply |
| `form.created.json`, `form.created-global.json` | a question, and an MCP elicitation no session owns (`"global"`) |
| `form.replied.json`, `form.cancelled.json` | its answer (planted) and its cancel |
| `session.inbox.delivered.json` | a turn takes a prompt off the queue, as 2.5.1 says it |

## `tabs-2.1.0.json`, `tabs-2.1.2.json`: what attn's TUI plugin reads

A TUI's `ctx.ui.tabs.list()` (`sessionID`, `title`, `active`, `busy`,
`unread`, `attention`, `promptPulse`, `renaming`; the titles planted),
`ctx.ui.router.current()` on a subagent's session, and `ctx.app`, as
`plugin/src/tui/context.ts` and `tui/src/plugin/api.tsx` give them. 2.1.2's
adds what `ctx.data.session.get` gives of two of the tabs' sessions (one
not loaded) and what `ctx.data.location.model.list` gives of one of their
folders (the other's not loaded), as `client/src/promise/generated/types.ts`
shapes `SessionInfo` and `ModelInfo`: the models a tab's window comes
from.

## `opencode-standin.sh`: a stand-in for `opencode`

Not OpenCode: a shell script the adapter's tests run as `opencode`, so
`service start` and `api POST /api/session/<id>/interrupt` run nothing of
OpenCode's. It writes its arguments and environment to the file
`STANDIN_RECORD` names, and answers as `STANDIN_ANSWER` says (a server's
URL, `{"interrupted":true}` or `false`, an `HTTP 404`, an invalid
`service.json`, or more output than attn reads).
