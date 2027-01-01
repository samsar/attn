# Architecture

How attn is built, for anyone who wants to read the code or change it. For what it does on screen, see [ui.md](ui.md). For every setting, file and log line, see [operations.md](operations.md).

attn is one Go binary. With no arguments it opens the board; with a subcommand it is the CLI, the daemon, a node, the hook or the MCP server. It is not a terminal multiplexer and not an agent harness: your terminal keeps its tabs, and Claude Code, OpenCode, Codex or Antigravity does the agent work.

## The pieces

```
 ┌───────────┐ ┌───────────┐ ┌───────────┐ ┌─────────────────────────┐
 │ the board │ │  the CLI  │ │ attn mcp  │ │ attn hook               │
 │  (attn)   │ │           │ │  (stdio)  │ │ Claude's, Codex's hooks,│
 │           │ │           │ │           │ │ OpenCode's plugin       │
 └─────┬─────┘ └─────┬─────┘ └─────┬─────┘ └────────────┬────────────┘
       └─────────────┴──────┬──────┴────────────────────┘
          HTTP+JSON under /v1, SSE watch, ~/.attn/attn.sock (0600)
                            │
 ┌──────────────────────────▼─────────────────────────── attn daemon ─┐
 │ control plane   API · state · attention order · actions            │
 │                 chief of staff · attn.db (SQLite)                  │
 │ fleet           local node: harness adapters · hook intake ·       │
 │                   usage · attn's tmux · process probes             │
 │                 a remote node per host ──exec argv──► attn node    │
 └──────────────────────────┬─────────────────────────────────────────┘
                            │
       attn's own tmux server, outliving the daemon:
       one session per agent attn hosts, running its CLI
```

The board runs the terminal drivers itself (iTerm2, Ghostty, Rex, kitty, WezTerm), since only it knows which terminal it is in, and macOS grants scripting permission to that terminal.

## Concepts

**Agent.** A row on the board: one harness session, followed across everything that happens to it. attn gives it an id (`a-…`) that stays the same across `/clear`, a resume, a restart of its process and a reboot. An agent is either *adopted* (a session you started in a tab of your own, which attn finds) or *hosted* (one attn started in its own tmux, with `attn new`).

**Harness.** The agent CLI a session runs in: Claude Code (`claude`), OpenCode (`opencode`), Codex (`codex`) or Antigravity (`agy`). attn reaches each through an adapter behind one interface. attn starts sessions of each in its own tmux, on this machine and on your hosts.

**Conversation.** One harness session id and its transcript. An agent goes through a sequence of them: `/clear` starts a new one, a resume continues one.

**Run.** One process hosting an agent, keyed by its pid plus the kernel's start time for it, since pids get reused. A run carries its tty, the terminal app its process ancestry leads to, and, for a hosted agent, the run id (`r-…`) of its session in attn's tmux. A run can host several conversations, and a conversation several runs. An OpenCode session has no process of its own: its run is keyed `opencode:<id>` and its pane is the TUI that shows it. A Codex session is either its own process, or a thread of Codex's shared daemon, keyed `codex:<id>`.

**Host.** Where agents run. `local` is this machine. Other hosts are named in `config.yaml`'s `hosts:`: an `ssh:` destination, where `attn host add` put attn and the daemon keeps it at the Mac's build, judged by its hash, or an `exec:` argv whose stdin and stdout reach `attn node dial-stdio` on that machine (a container exec). Each host runs a node.

**Status.** Two parts:

- **intent** is yours: `active` (the default), `waiting` (on CI, review, another agent, quota, a time, or something you name), `paused` (shown as Parked), `done`, `dropped`. You set it, and a few rules set it back to active: a waiting or parked agent that starts running again, and a done or dropped one that starts running, needs you again, or has its conversation resumed. A session you end on purpose (`/exit`, a double ctrl-c) is marked done; a crash or a closed terminal never is.
- **activity** is observed: `running`; `needs_you`, because of an `approval`, a `question`, a `dialog`, a `turn_done`, an `error` or an `exited` process; `ended`; `unknown`.

An active agent shows its activity; any other shows its intent. Signals that go quiet show as `unknown`, never as idle: attn is an attention tool, and its worst failure is a board that looks calm while nothing is reporting.

**Attention order.** The daemon computes it, so every client shows the same order: needs you for an approval, question or dialog; unknown; error or exited; turn done; then running, waiting, parked. In the needs-you tiers the newest comes first; in the others the longest in its status comes first.

**Card.** What an agent is working on: title, goal, done-when, where it stands, next step, what it needs from you, decisions and links. Each field records who wrote it (`you`, `chief`, or `agent`, one the chief started writing its own), when, and at which version. Writes are compare-and-set on the card's version, and a field you wrote is never overwritten by anyone else until you clear it.

**Event.** Every change to the state appends an event to `attn.db`'s event log, in the same transaction. The state tables are the truth; the log is the audit trail, the source of an agent's Events tab, the stats, and "what changed since you looked". State is never rebuilt from it.

**Action.** A named operation on an agent, defined once in a registry (`internal/state/registry.go`): `park`, `wait`, `resume`, `done`, `drop`, `seen`, `unread`, `edit`. Each says which states it applies to, its default key and whether it needs confirming. Clients draw keys and forms from `GET /v1/actions`.

## The daemon

One daemon per attn home (`~/.attn`, or `ATTN_HOME`). Any client that finds none running starts it; setup makes a per-user launchd agent, or a systemd user service, run it at login instead. When a new build appears at its path, the daemon becomes it in the same process, once nothing is under way.

- **Lock.** A running daemon holds an exclusive `flock` on `daemon.pid` for its whole life. Liveness is the lock, never the pid, so a crash leaves nothing that passes for a running daemon. The file is truncated on exit but never replaced.
- **Socket.** It serves the API on `attn.sock`, mode 0600, bound before the first poll so early clients queue instead of starting a second daemon. There is no TCP listener.
- **Upgrades.** A client that finds the daemon running an older build of itself, with a schema it can open, stops it and starts itself. The daemon never restarts itself.
- **Shutdown.** On SIGTERM it closes watch streams with a retry hint and stops; attn's tmux, and every hosted agent, keep running.
- **Maintenance.** Hourly, it rolls closed days up for the stats, prunes events older than 30 days, and copies the transcripts Claude is about to delete (`internal/transcripts`). Daily, it backs `attn.db` up with `VACUUM INTO`.
- **The search index** (`internal/search`). Every 2 seconds it reads what was added to the harnesses' transcripts, and attn's copies of those Claude deleted, into `search.db`, a SQLite FTS5 index apart from `attn.db`. Beside that, every 5 seconds, it asks each connected host's node for what was said there; it connects to none itself. Nothing waits on it: a daemon starts, and Archived answers, without one.

The daemon holds the control plane (the API server and the state) and the node. Everything a client sees comes through the API.

## Clients

- **The board** (`internal/ui/tui`, Bubble Tea v2) draws what the API serves, in the order it serves it. It refetches on each notice from `GET /v1/watch`, and says so and dims what it shows when it loses the daemon.
- **The CLI** (`cmd/`, cobra): `attn agents`, `attn agent <action> <id>`, `attn new`, `attn attach`, `attn reply`, `attn status`, `attn doctor` and the rest, most with `--json`.
- **attn mcp** (`internal/mcpserver`) is an MCP server over stdio for any MCP client. Its tools only read: `board`, `archived`, `agent`, `agent_events`, `agent_work`, `agent_text`, `changes_since`, `usage`, `status`, six `stats_*` tools, and `sql`; and four explain attn: `docs` (the public docs and every command's help, embedded in the build by `internal/docs`, split at their headings and searched in memory), `keys` (`GET /v1/keys`), `doctor` (`GET /v1/doctor`, which runs `attn doctor --json` as the daemon's child, and `GET /v1/hosts`, to leave out each host's ssh destination and what ssh's own errors name of it) and `api` (the build's own `api/openapi.yaml`). They read through an interface holding only the API client's read methods, so no tool can reach a write. The chief's own `attn mcp --as chief` adds its memory's tools, those that write its lines on cards and propose the rest, and those of its tasks (`tasks`, `start_task`, `message_agent`, `end_task`, `leave_alone`, `tell_person`), through interfaces of their own that no other `attn mcp` holds. An agent the chief started gets `attn mcp --as task:<id>` for its session: the reads, and `card`, which the daemon has write that task's agent's card alone. Text from agents arrives cleaned of control characters, as the board draws it.
- **The tools run in the daemon.** It builds an MCP server per actor (you, the chief, an agent of the chief's) with an in-memory client on each, the tools reading through the API's own handler in process, so each read passes its route's checks. `attn mcp` relays them: it fetches its actor's list as it starts, posts each call to the daemon and returns the answer unchanged, and holds a request the daemon answers when its list changes. Then it replaces the tools that changed, and the SDK tells the client with `notifications/tools/list_changed`: a new build's tools reach a running session within seconds. A daemon that doesn't serve the relay gets this attn's own server instead, whose tools change only when the session restarts.

All three share `internal/client`, which speaks HTTP over the socket and sends `X-Attn-Build` so the daemon can name clients of an older build; an `attn mcp` relaying the daemon's tools is never one.

## The store

`attn.db` is SQLite in WAL mode, through the pure-Go `modernc.org/sqlite` driver, so the binary needs no cgo and cross-compiles for Linux nodes. Schema migrations live in `migrations/` and run with goose, after copying the database to `backups/`.

It keeps what attn can't observe again: agents and your intent, conversations, runs, cards and their versions, the event log, idempotency keys, operations (replies, resumes, restarts, moves), the runs attn hosts, the chief's memory, desks and tasks, which transcripts attn keeps a copy of, and the stats tables. What a run is doing right now is held in memory and observed afresh after every start.

Your library isn't in it. `internal/library` reads and writes its markdown files in the home at each request, with no cache or index, so a file changed by hand is what the API serves. Every path goes through an `os.Root` on the folder, so no name or link leads out of it; a write is a temporary file and a rename, and names the version it read, a hash of the text, as `If-Match`.

`internal/store` is the interface the state keeps its records through. `depguard` keeps every package but the daemon off `internal/store/sqlite`, so the state never depends on SQL.

## The node

The node is what runs on a host: it observes the harnesses' sessions, takes in their hooks, and starts, stops and types into the runs it hosts. The control plane only talks to it through the node contract (`internal/node`), a Go interface: `Snapshot` (every run and what it is doing, plus the node's health), `Ingest` (a hook event), `Transcript`, `Work`, `Facts`, `Process`, `Start`, `Restart`, `End`, `Stop`, `Send`, `Hosting` and a few more.

- **The local node** (`internal/node/local`) implements it for this machine. It observes each harness on its own cadence and with its own health, so one failing makes only its own agents unknown. It polls every 2 s while a client watches and every 15 s otherwise, and at once when a session's hook says it exited.
- **The wire** (`internal/node/wire`) carries the same contract over a byte stream: HTTP/2 without TLS, JSON under `/node/v0/`, many calls and a watch on one stream. The handshake checks the node is of the Mac's own build; v0 promises nothing between builds. The stream has no encryption or authentication of its own: the `hosts:` command is what protects it, so use `ssh` or another encrypted transport.
- **The fleet** (`internal/node/fleet`) presents the local node and one remote node per host as a single node. Each host's run keys are prefixed with its name (`box/pid:…`), and a call goes to the node of the run it names.
- **SSH hosts** (`internal/node/sshconn`, `internal/node/hostinstall`). The Mac reaches an ssh host by `/usr/bin/ssh` in batch mode through a ControlMaster of attn's, nothing forwarded. `attn host add` pushes the Mac's Linux build there and runs `attn node install` from it; fixed sh scripts do the probe, the push and the removal, their answers read as untrusted. Where a login needs you, `attn host login` runs ssh once in your terminal, which asks you itself, attn reading none of it, and every later call shares that connection. Where a host's key changed, `attn host key` shows both keys and edits your known hosts file only once you type the host's name; the daemon never does. The daemon upgrades a host whose node is of another build, by its hash. Agents attn starts on a host run in attn's tmux there (each server in a systemd scope of its own where systemd keeps the node, so an upgrade never ends one, and a process an agent left in an ended server's scope never blocks the next), in that host's login shell's environment, never an environment the Mac sends; the board enters them by `ssh -t` to `attn attach` there, built from ids the Mac checked, and the host's hooks reach its node by its socket.
- **Providers' machines** (`internal/provider`). A host may be a provider's machine; exe.dev is built in (`internal/provider/exe`, driving `ssh exe.dev <verb> --json`). Every call goes through `provider.Calls`, checked against the provider's capabilities, bounded, typed and logged, with at most four provider processes at once. A watcher lists each provider in a goroutine of its own, backing off and opening a breaker when it fails, and calls a machine `missing` only after ten minutes of lists that lack it. The daemon dials a provider host through a gate that declines every dial but a running machine's until what the watcher heard changes, so attn never wakes a machine by itself. While a provider host's machine sleeps, the control plane shows its agents as they were last seen, marked with the machine's state, and records nothing; runs its tmux lost by the machine's next start are recorded lost, saying why.
- **The node log** (`internal/node/nodelog`). A served node writes every change it observes to a log on its disk, numbered `(node, epoch, seq)`. After a dropped connection the Mac reads it from where it last committed, so nothing a remote session did while offline is lost. A host that doesn't answer shows its agents as offline, never ended or done.

`attn node serve` runs a node on a machine's own socket, `attn node dial-stdio` connects stdin and stdout to it (starting it if needed), and a home serves either a daemon or a node, never both. Linux nodes read the process table from `/proc`; `make build` also writes static `attn-linux-amd64` and `attn-linux-arm64`.

## Harnesses

`internal/harness` defines what a node needs of an agent CLI. Every adapter implements a core: `ID`, `Name`, `Observe` (its sessions, as runs), `Launch` (the command line for a run) and `Matches`. Optional parts are found by type assertion and listed as the harness's capabilities: `Hooked` (reads its hook events into a shared vocabulary), `Transcripts`, `Ending`, `Quits` (it ends on ctrl+c, with what it began), `Replies` (attn types them) or `Queues` (attn puts them on a queue the harness keeps), `Restarts`, `Moves`, `Arguments`, `Metered` (account usage), `Versioned`, `Desk` (the chief of staff), `Tokens`, `Deletes` (how long it keeps an unused transcript, and putting one back), and for starting a harness's runs `Begins` (it names a session it begins), `Interrupts` (it stops a turn apart from its client) and `Readies` (what must run before a start). The control plane offers an agent what its harness's capabilities say, never by the harness's name. The node never reads a harness's own formats; those stay inside its adapter.

**Claude Code** (`internal/adapter/claude`):

- polls `claude agents --json`, Claude's documented list of live sessions, and reads its session registry (`~/.claude/sessions/<pid>.json`) for each process's start time and parked background jobs;
- maps `busy` to running, `waiting` on a permission prompt to an approval, `input needed` to a question, any other wait to a dialog, `idle` to turn done, a gone process to ended, and anything it can't read to unknown;
- reads transcripts for titles, model, context use, the agent's view, its background work (subagents, workflows, shell commands, `claude --bg` jobs) and the facts since you last looked;
- reads usage windows from Claude's own cache in `~/.claude.json`, and while a board is open refreshes a stale one with `claude -p "/usage"`, which makes no model call;
- ignores print and SDK sessions, and every session attn starts for itself (`ATTN_INTERNAL=1`).

**OpenCode** (`internal/adapter/opencode`). Its sessions live in a shared server, not in the TUIs that show them. attn installs a plugin in OpenCode: its server half reports turn, permission and question events, and its TUI half reports each TUI's tabs. attn reads `opencode.db` read-only for what a session is doing between events, its messages and its tokens. attn starts OpenCode's TUI in its tmux on a session it names (`opencode --session <id>`, OpenCode's tabs off), after `opencode service start` from an environment without attn's tmux, so OpenCode's shared server never carries it; it stops a working agent's turn you end with `opencode api POST /api/session/<id>/interrupt`. A reply goes on the queue OpenCode keeps for the session, through the TUI half of the plugin, whose client is signed in: attn leaves it in a file only you can read, and the plugin removes the file before it acts, so no reply is sent twice and none is on a command line. A session you opened yourself is moved by opening it in attn's tmux too: several TUIs can show one, so nothing ends. A host's node runs this adapter too, where OpenCode is on the login PATH there: attn puts the plugin in as you first start OpenCode on the host, and asks OpenCode itself how many accounts are connected, and to what, never reading a credential.

**Codex** (`internal/adapter/codex`). attn shows the Codex sessions you start, and starts Codex in its own tmux, on this machine and on your hosts, or moves one of yours on this machine there, each session in its own process. Which there are comes from Codex's processes and the lock files they hold open, a TUI's own session or a thread of Codex's shared daemon; what each is doing comes from the end of its transcript, and from attn's hooks in Codex's `hooks.json` once you trust them there. A subagent's or a reviewer's transcript names the conversation it works for in its first line, and a command left running counts while Codex has a process for it. Each look is bounded, and none ends an agent by itself. Codex doesn't say which terminal shows a thread of its daemon, so attn names one only where it can be no other. attn asks Codex whether it runs the hooks with a one-shot `codex app-server`, which starts no daemon, and another puts a reply on the queue Codex keeps for a thread, or takes it back. Your account's limits come from what Codex writes in its transcripts as models answer, and, while a board is open, from OpenAI through another such `codex app-server`, every 10 minutes at most; the newer holds, limit by limit. Neither says which account it is of, and attn doesn't open Codex's sign-in, so once that file changes, what was read before counts for nothing.

**Antigravity** (`internal/adapter/antigravity`). attn shows the `agy` sessions you start, and starts its own, `agy --no-server` in its tmux, so that a session ends with its pane. agy names a conversation itself, most often at your first prompt, and until then an agent goes by its process, and one lost before attn saw a conversation goes on with the one agy left, or starts afresh, never with its first prompt a second time. That needs attn's daemon to have run on, or to start after the lost process has gone: one that starts while that still exits brings nothing back by itself. As agy opens a conversation that is open elsewhere without a word, attn looks at every `agy` of yours just before it resumes, moves or restarts one, refuses where another has it or attn can't tell, and never brings two agents back on one. Which sessions there are comes from the processes and the lock files they hold open; what each is doing comes from the databases agy keeps, opened read-only, one short transaction a file, and never from its transcript, which gives the agent's view, its background work, its model and its tokens. Two agys can have one conversation open, and its records don't say whose a step is, so attn then calls both `unknown` rather than guess, and the one that stays until its own next reply; agy's logs say when another was there. attn puts nothing in agy, whose sessions show at attn's next look. Each look is bounded, and none ends an agent by itself. On a Mac your account's limits come from Google through `agy usage --json`, every 10 minutes at most while a board is open, counted anew once the daemon starts. That agy runs in a home of attn's own, `~/.attn/agy`, since an agy that starts tidies the list of conversations in its home. A question that takes long or fails may have had macOS ask you about the Keychain, so attn then asks nothing more by itself for 6 hours; not after one that failed since Google couldn't be reached.

## How attn observes sessions

Two sources, merged per run:

- **Polling** is authoritative for which runs are alive, and works without anything installed.
- **Hooks** give exact transitions as they happen, exit reasons, and what a permission request wants. `attn install hooks` adds command hooks to Claude's `settings.json` that run this attn by its absolute path with `hook <event>` (and a plugin to OpenCode and to Antigravity, and hooks to Codex's `hooks.json`). A hook posts its trimmed event to `POST /v1/hooks` within 100 ms. If that fails it appends it to `~/.attn/spool/hooks.jsonl`, which the node reads at its next poll. It always exits 0 and gives up within 500 ms, so attn can never break a session.

A hook names its parent and grandparent processes, one of which is the Claude or Codex that ran it, which is how an event finds its run. A hook's word stands until the poll shows something newer by the harness's own record. While hooks are installed, a session the poll sees start a turn that no hook reported shows as unknown after 30 s. Hooks carry no prompts, transcripts or tool output: a reply is confirmed by a hash of the prompt's words.

Fixtures recorded from real `claude agents --json` output, hook streams and transcripts live in each adapter's `testdata/`, and the mappings are tested against them.

## Hosting agents

`attn new` (`POST /v1/runs`) starts Claude, OpenCode or Codex in attn's own tmux (`internal/runtime/tmux`):

- **A private server.** `tmux -S ~/.attn/tmux/sock -f ~/.attn/tmux/tmux.conf`, Homebrew's tmux 3.5 or later on macOS. Its configuration has no prefix, no status bar, mouse off, extended keys as CSI-u, and one key bound: `ctrl+\` to detach. attn records which tmux binary started the server and runs its clients with that one, so `brew upgrade tmux` can't strand it.
- **One session per run,** named by run id and tagged `@attn_run`. The daemon writes the run's folder, command and environment to a 0600 file, and the pane runs `attn exec-run <file>`, which reads it and execs the agent's CLI. That is the pane's own process, and no value from the run reaches a shell command line.
- **It outlives everything.** tmux daemonizes the server, so quitting the board, stopping the daemon or closing the terminal leaves agents running. The server keeps running with no sessions (`exit-empty off`); attn ends it once it hosts nothing, so a server that has gone was lost, not emptied.
- **Recovery.** attn judges its hosted runs against what tmux hosts as the daemon starts and after polls. A run whose server is gone (a reboot, the server killed) is resumed with its harness's own resume (`claude --resume`, `codex resume`), in its folder, with its arguments and your login shell's environment, at most three at a time. Starts, resumes, restarts and moves are durable operations under idempotency keys, so a daemon that stops halfway resumes or settles them without starting a second process on one conversation.
- **Replies.** `attn reply` types into a hosted agent only while it waits at its prompt, with no dialog open, no terminal showing it and hooks installed. The text goes as one bracketed paste and Enter, bound to the turn the client saw, and is confirmed by the next prompt the hooks report. One that isn't confirmed within 15 s says so and is never retried. Where a program takes a paste while it asks for your approval too, as Antigravity does, the node looks at the harness's records before the paste and again before Enter, and tmux presses Enter only if the pane's cursor still shows where the text left it; the harness's own transcript confirms the reply, by the same hash. A harness that keeps a queue of messages, as Codex does, gets it there instead, whether or not a terminal shows the agent. The node that queued it waits 30 s for the hooks to report the prompt, then takes it off the queue. It notes each in `replies.json` before it queues it, without the text, so the next node goes on after a restart, and none is queued twice. For an agent on a host that is the host's own node, so a lost connection leaves nothing on the queue, and the Mac reads how the reply ended once the host answers.
- **Restart and move.** `attn agent restart` ends a hosted agent's Claude or Codex at a safe point, looked at once more right before, and resumes its conversation in the same tmux session on the version now installed (`respawn-pane`). `attn agent move` ends a session you started in your own tab and resumes it in attn's tmux as the same agent.
- **Done ends it.** Done or drop on a hosted agent ends its Claude, at once if it is idle, and only if you say so if it is working. Claude gets a hangup. A harness that a hangup would leave commands of running, as Codex, is had to quit first: the node presses ctrl+c in its pane every half second, for 5 s at most, each run on its own, and then hangs it up and ends what it had begun (its descendants, read before the hangup, each checked by pid and start time before its signal, but for a server that sessions of any harness share, known by its command line), and a restart's new process waits in a second window until the old one has gone. For an agent on a host that is the host's own node, which finishes an ending also with the connection lost. attn never ends a process it didn't start.

## Entering an agent

`internal/terminal` holds the drivers' contract; the board runs them. Every tab or split a driver opens runs attn itself (`attn attach <id>`, `attn shell <id>`) by its absolute path, so no title, folder or other untrusted string reaches AppleScript or a shell.

- **Adopted agents.** Enter focuses the agent's own tab. The node places each run by its tty and the terminal app in its process ancestry (`internal/terminal/locate`). The hooks report the tab's id where the app gives one (iTerm2's session, Rex's pane), and the driver finds the tab by that id first, or else searches every tab in one request.
- **Hosted agents.** Enter hands the board's own terminal to `attn attach --board <id>`, and `ctrl+\` brings the board back as it was. A hosted agent is open in one place at most. `b` shows it in a split beside the board, and `o` in a tab.
- **iTerm2** and **Ghostty** are driven through `osascript`, with a timeout, a process-group kill and the values passed as `argv`. Ghostty finds a terminal by its tty where the build exposes it, else by folder and title. On Linux, attn runs `ghostty +new-tab` and `+new-window`, switches tabs over the session bus, and on Hyprland brings the window forward with `hyprctl` (`internal/desktop`). **Rex** is driven through its own CLI (`rex`), with no AppleScript.
- Every Enter is bounded to 5 s. A failure becomes a toast saying where the agent is and, for a hosted one, the `attn attach` command that opens it by hand.

## The chief of staff

`internal/chief`. A Claude Code session attn hosts in its own home (`~/.attn/chief`), opened with `~` or `attn chief`. It runs with `--restricted`, file tools confined to its home, web search, no Bash and no fetching of pages, and `attn mcp --as chief` as its only MCP server, so it reads the board, writes its own lines on cards, proposes the rest, and starts, answers and ends agents through attn's tasks. Its configuration lives in `~/.attn/chief-config/`, outside the folder its file tools can reach, and is rewritten at each start. A new build's tools reach it through attn mcp without a restart; attn restarts the desk when its prompt or recipe (the instructions of its tools among them) or the installed Claude changes, once the desk is idle and you aren't typing in it.

**Memory** (`internal/memory` and `internal/chief`; kept in `attn.db`) is a log of one-line notes per scope (you, or a project's folder) with an FTS5 index over their words. A desk begins from a view of it in its prompt: your newest notes, 96 lines at most, the newest first, how many older ones there are, and the projects with notes. No model makes it. The view stays as it was when the desk began, so a reload changes nothing in the prompt but what was forgotten. The chief reads and writes memory through its own `attn mcp --as chief` (`memory_wake`, `memory_recall`, `memory_note`, `memory_forget`, Claude asking you before each forget). A forget empties the note, optimizes the index and empties the write-ahead log, with `secure_delete` on, so its words stay in no row, index segment or free page; the desk's prompt file is written again without it, whichever harness wrote it (memory taken out of it where that harness can't write it now), and a running desk reloads.

**Tasks** (`internal/state`; kept in `attn.db`): each is one outcome, its agent, and the words of yours it answers. `POST /v1/tasks` records one, and a loop in the daemon starts every task that is due: at once, when there is a place, when the one it comes after is done, or after a restart. Its run's id comes from the task's, and attn's tmux hosts an id once, so a daemon stopped at any point leaves one agent. A task's own state is queued, starting, started or ended; how it stands while started is its agent's status.

**Hearing from them** (`internal/state/hearing.go`, `internal/api/news.go`): `attn.db` keeps what the desk was last told of each task and when, so what an agent is at now is news where it is something else, or began later. After each look at the agents a loop types the news into the desk as one line, through the reply path, once it has gathered for 30 s, a minute after the line before at least, and starts the desk first where none runs. The line is recorded before it is typed, and what it told is kept once Claude's hook says the desk took it. It is typed only at rest: attn's tmux notes, on the desk's session, when a key other than Enter last reached it and when Enter last did, and the daemon knows when the desk last took a prompt, so text left at the prompt is never sent or mixed with; where the two can't tell, attn waits.

**A new desk** begins only when you ask (`n` in the desk's details, `New chief desk`, `attn chief --new`), once the running one's turn ends; the old one ends and is listed as an earlier desk, which you can resume.

## The API

HTTP+JSON under `/v1` on the socket. [`api/openapi.yaml`](../api/openapi.yaml) is the contract, and a test checks the routes against it. Errors are `application/problem+json` with a request id. Actions, starts and replies take an `Idempotency-Key`.

| Routes | What they do |
|---|---|
| `GET /v1/views/board`, `/v1/views/archived` | the board's columns in attention order; agents off the board |
| `GET /v1/agents`, `/v1/agents/{id}` and its `/process`, `/transcript`, `/transcript/matches`, `/conversations`, `/events`, `/work`, `/facts` | every agent; one agent and what its view shows; where its transcript holds the words searched for |
| `GET`, `PATCH /v1/agents/{id}/card` | the card, compare-and-set (`If-Match`) |
| `POST /v1/agents/{id}/actions/{action}`, `GET /v1/actions` | status and read actions; the registry |
| `POST /v1/runs`, `/v1/agents/{id}/replies`, `/restart`, `/move`, `/v1/restarts`; `GET /v1/operations/{id}` | starting, typing, restarting and moving, as operations |
| `GET`, `POST /v1/chief` | the chief's desk and its earlier desks |
| `GET`, `POST /v1/tasks`, `GET /v1/tasks/{id}`, `POST /v1/tasks/{id}/cancel` | the chief's tasks, by what you asked; giving one, which only the chief does; calling off one that hasn't started |
| `POST /v1/tasks/{id}/messages`, `/v1/tasks/{id}/end`, `PATCH /v1/tasks/{id}`, `POST /v1/chief/say` | what the chief alone does about its tasks: writes to an agent, ends one, leaves one alone, and tells you a line |
| `PATCH /v1/card` | the card of the chief's agent that asks, its own lines |
| `GET /v1/memory`, `/v1/memory/wake`, `/v1/memory/notes`; `POST /v1/memory/notes`, `/v1/memory/forget` | the chief's memory |
| `GET /v1/library`; `GET`, `PUT`, `DELETE /v1/library/{kind}/{name}` | your rules, workflows and notes; one of them, compare-and-set (`If-Match`) |
| `GET /v1/conversations/{session}/transcript` and its `/matches` | the same of a conversation no agent had, which the search index knows (`host=` for one on a host) |
| `GET /v1/watch` | server-sent change notices; clients refetch, and an old `since` gets `reset` |
| `GET /v1/changes` | what changed on every agent since an event or a time |
| `GET /v1/status`, `/v1/healthz`, `/v1/usage`, `/v1/hosts` | whether attn can trust what it shows; usage windows; hosts |
| `POST /v1/usage/refresh` | has the harnesses fetch your usage limits now, and says what came of each |
| `POST /v1/hosts/{name}/hold` | add or reconnect one host from config.yaml |
| `POST /v1/hosts/{name}/unhold` | release one host after removing it from config.yaml |
| `POST /v1/hosts/{name}/dial` | the daemon dials a host now, where it waits to |
| `GET`, `PATCH /v1/keys` | key bindings and settings from `config.yaml` |
| `POST /v1/asks/star` | records that attn asked once for a star, which the board's `ask_star` says when to do |
| `GET /v1/stats/{name}`, `/v1/sql` | stats, and one read-only query over a copy of attn.db's views |
| `GET /v1/mcp/tools`, `POST /v1/mcp/tools/{name}` | attn mcp's tools for an actor, held until they change; a call of one |
| `POST /v1/hooks` | hook intake |

The API is meant to be built on: anyone who can reach the socket can write a client. Anyone who can reach it can also type into your agents, which is why it listens only on a 0600 Unix socket.

## Ground rules in the code

- **Untrusted strings stay data.** Titles, transcript text and commands reach a subprocess only as argv or environment. Control characters are stripped before anything is drawn (`internal/textutil`).
- **Every subprocess is bounded.** `claude`, `tmux`, `osascript` and `rex` run through `internal/procutil`: a timeout, a process-group kill and capped output.
- **Other people's files are edited safely.** `settings.json` and `config.yaml` are edited as text, atomically, keeping mode and symlinks, re-read before replacing, and backed up (`internal/safefile`). `attn uninstall hooks` restores `settings.json` byte for byte and removes attn's settings backups. A transcript put back for a resume is hard-linked into place, which never replaces a file.
- **attn never watches its own work.** Sessions it starts for itself carry `ATTN_INTERNAL=1`, and their hooks report nothing.
- **No credentials.** attn reads no login tokens; each agent CLI makes its own calls.

## Source tree

```
main.go                          the one binary
cmd/                             cobra commands: the board, the CLI, daemon, node, hook, mcp, exec-run
api/openapi.yaml                 the API contract
api/spec.go                      the contract embedded, for attn mcp's api
migrations/                      attn.db's schema, goose migrations
test/e2e                         end-to-end tests (build tag e2e): the real binary against fake agent CLIs
test/linux                       the image make test-linux runs the tests in
internal/adapter/claude          Claude Code behind the harness interface: poll, mapping, hooks, transcripts, usage, desk, tokens
internal/adapter/opencode        OpenCode: its plugin, its events, opencode.db read-only, transcripts; starting, readying and interrupting it
internal/adapter/codex           Codex, observed and hosted: its processes and the threads they hold, its transcripts read-only, its hooks and whether you trust them, its account's limits
internal/adapter/antigravity     Antigravity's agy: its command, the look before a resume, its processes and the conversations they hold, its databases and transcripts read-only
internal/agenttext               a conversation cut to prompts, replies and a line per tool call, within a budget
internal/api                     the HTTP handlers, the watch stream, recovery, restarts, moves, the chief's desk
internal/api/apitest             test support: the real API served on a temporary socket
internal/chief                   the chief of staff: its home, its start, its memory, and the scrubber of what it writes
internal/client                  the API client the board, CLI and attn mcp share
internal/config                  config.yaml: strict reading, line-preserving edits, harnesses, hosts, the chief
internal/daemon                  the daemon's life: lock, socket, auto-start, upgrade, shutdown; attn node serve and dial-stdio
internal/docs                    the public docs and every command's help, embedded (make docs copies them): sections by heading, searched by words
internal/executable              which file a binary runs, so clients tell builds apart
internal/gitcommit               the commits a shell command line makes, from the line alone
internal/harness                 the harness interface: its core, its optional parts, the shared hook vocabulary
internal/harness/harnesstest     test support: what every harness promises, checked in each adapter's tests
internal/home                    ATTN_HOME's layout and marker
internal/hook                    the hook spool, written by attn hook and read by the node
internal/hookfile                editing Claude's settings.json, or another harness's file of its shape, as text: attn's hooks in and out
internal/keys                    the keys attn takes, the default bindings, yours over them, and conflicts
internal/launchd                 the daemon's per-user launchd agent
internal/library                 your library: rules, workflows and notes as files in the home, their versions, removal and daily backup
internal/loginitem               starting the daemon at login: a launchd agent or a systemd user service
internal/mcpserver               attn mcp: its read-only tools over the API client's reads, the chief's memory, card and task tools, the daemon's catalog of them, and the relay
internal/memory                  the chief's memory in pure Go: its scopes, a note's line, recall's quoting
internal/model                   the wire types the API serves and clients read
internal/news                    what each release brought, said once after an upgrade
internal/node                    the node contract between the control plane and a host
internal/node/fleet              the local node and every host's remote node, as one node
internal/node/hostinstall        attn on an ssh host: the probe, the push, the install and the removal
internal/node/local              the node for this machine: observing harnesses, hook intake, usage, hosting
internal/node/nodelog            a served node's on-disk log of what it observed, read after a drop
internal/node/nodetest           test support: one suite over the node contract, in process and over the wire
internal/node/sshconn            a host reached by the system's ssh, through attn's ControlMaster
internal/node/wire               the node contract over a byte stream: handshake, Server, Remote
internal/platform                OS specifics behind build tags: the process table, process starts, signals, socket limits
internal/procutil                subprocesses with a timeout, capped output and a process-group kill
internal/runtime/tmux            attn's own tmux server: its config, starting, listing, attaching, typing, respawning
internal/safefile                replacing a file someone else edits too, atomically
internal/search                  the index of what was said in conversations: built, kept up to date, searched
internal/search/searchtest       test support: an index over made-up conversations
internal/shellenv                your login shell's environment, for agents attn resumes
internal/state                   the control plane's state: agents, intent and activity, attention order, operations, cards
internal/statement               the check that sql runs one SELECT or WITH
internal/stats                   the stats tools' answers, from a replay of the event log, and the daily roll-up
internal/store                   the records the state keeps and the interface it keeps them through
internal/store/sqlite            the store on SQLite: migrations, backups, pruning, the stats copy
internal/store/sqlite/sqlitetest test support: a throwaway, migrated attn.db
internal/terminal                the terminal drivers' contract, tabs and splits that run attn, the board's handover to an agent or your editor
internal/terminal/ghostty        the Ghostty driver, through AppleScript, or on Linux its command and the session bus
internal/terminal/iterm2         the iTerm2 driver, through AppleScript
internal/terminal/kitty          the kitty driver, through kitten @
internal/terminal/locate         where a process runs: its tty, and the terminal app above it
internal/terminal/rex            the Rex driver, through Rex's CLI
internal/terminal/tty            which process group a terminal's keys signal: how the board lends its terminal
internal/terminal/wezterm        the WezTerm driver, through wezterm cli
internal/termtest                test support: what a terminal could have shown as programs wrote to it
internal/texteditor              the command that opens a file in your editor: $VISUAL, $EDITOR, else vi
internal/textutil                making outside strings safe to store, log and draw
internal/tokens                  the daemon's token reader, for the stats
internal/transcripts             attn's copies of the transcripts Claude deletes: made, capped, read, put back
internal/ui/tui                  the board
internal/version                 the build's identity, set by the Makefile
internal/words                   what a search matches, one rule for the index, a transcript's search and the words marked
```

## Not built yet

- A git and `gh` probe: branch, dirty files, PRs and CI per agent.
- Accounts beyond the default Claude config directory, read from `claude auth status`.
- The chief's desk on Codex or OpenCode.
- Antigravity's limits on Linux.
- Entering an adopted agent on a remote host.
- systemd units for Linux nodes.
- Rollover: a handoff written to the card, then a fresh conversation in the same agent.
- Forking an agent from another.
- Rules that propose or apply actions on their own.
- Unattended overnight work with budgets and a morning report.
- A web client.
