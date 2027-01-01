# Operations

How to install, run, configure and troubleshoot attn. For the screens and keys, see [ui.md](ui.md); for how the pieces fit together, [architecture.md](architecture.md).

attn is a daemon and its clients: the board (`attn`), the CLI, and the hooks it installs in Claude Code, OpenCode, Codex and Antigravity. The daemon watches your agents' sessions, keeps what you set about them in `~/.attn/attn.db`, and serves the board over a unix socket.

## Install and first run

You need macOS or Linux, one coding agent (Claude Code, OpenCode 2, Codex or Antigravity), and tmux 3.5 or later for the agents attn starts. Homebrew installs tmux with attn; on Linux attn brings its own where yours is missing or older.

```sh
# On a Mac with Homebrew:
brew install samsar/tap/attn
# On Linux, or a Mac without it:
curl -fsSL https://github.com/samsar/attn/releases/latest/download/install.sh | sh
# Then open the board:
attn
```

- **The install script** needs no sudo and edits no shell file. It checks what it downloads against the release's checksums, keeps versions in `~/.local/share/attn/versions` (the newest and the one before), and links `~/.local/bin/attn`. Where that folder isn't on your PATH, it prints the line to add. `sh -s -- --dry-run` says what it would do, `ATTN_VERSION=v0.5.0` picks a version. On a machine that is a host of another attn's, it does nothing and says so.
- **Homebrew** links `attn` into its own `bin`, so the hooks and the login service name a path that `brew upgrade attn` keeps.
- **From source,** you need Go 1.21 or later:

```sh
git clone https://github.com/samsar/attn
cd attn
make build                                  # writes bin/attn
ln -s "$PWD/bin/attn" ~/.local/bin/attn     # anywhere on your PATH
attn
```

- **Put attn on your PATH first.** Setup records the absolute path `attn` has on your PATH, and your agents run that file directly, so no session's PATH can choose another attn. If you move attn later, run `attn setup` again. Avoid directories another tool regenerates, such as asdf's shims.
- **Which coding agents:** attn finds Claude Code, OpenCode, Codex and Antigravity by itself, at every look, so one you install later shows without a restart. None is required. `harnesses: codex: enabled: false` in `config.yaml` has it leave Codex alone, from the next `attn daemon restart`; `attn status` lists those not found.

### Setup

The first `attn` opens the board on its setup. It is a panel you can leave with `esc`; `S` on the board opens it again, as does `attn setup` in a terminal. It lists what attn found and what each line would do, with the files it changes, and writes nothing until you press Enter:

- **Each coding agent:** attn's hooks go in it, so attn knows the moment it needs you.
- **Start at login:** see Starting at login.
- **Look for new versions once a day:** unticked, and not offered where a package manager upgrades attn.

| Command | What it does |
|---|---|
| `attn setup --plan` | Says what it found and each file it would change, and changes nothing. `--json` for a program |
| `attn setup --yes` | Does it without asking. Safe to run again: what is in place stays as it is, and a hook you took out stays out |
| `--only claude,codex` | Puts hooks in these alone |
| `--no-login` | Leaves out starting at login |
| `--mcp claude` | Gives Claude Code (or `codex`) attn's tools too, by its own `mcp add` |
| `--daily` | Looks for new versions once a day |
| `attn uninstall` | Takes all of it out: hooks, start at login, attn's tools where setup gave them, and the daemon. Your history and `config.yaml` stay |

- **What setup leaves to you,** it says at the end: trusting attn's hooks in Codex (`codex`, then `/hooks`), signing in to a coding agent, and on a Linux server the `sudo` line for lingering where attn may not turn it on.
- **Later,** the board's status bar says when a coding agent you installed isn't connected yet, or when attn's hooks have left one that had them. `S` puts that right.
- **Without hooks** attn still works: it looks at Claude every few seconds instead of hearing from it as things happen. OpenCode needs attn's plugin, and Codex its hooks to say when it waits for your approval.
- **Your limits:** attn has a coding agent ask its provider what is used of your limits only once attn's hooks are in it, or `config.yaml` names it, or as you run `attn usage --refresh`.
- **`attn doctor`** checks that attn on your PATH is this one, that every hook is installed and not turned off, that your coding agents and tmux are found and signed in, whether the daemon runs, and how hook events reach it; with the daemon running, also the chief of staff and each host. It changes nothing (on Linux it may unpack attn's own tmux into attn's home), never starts the daemon, and exits 1 when something is broken. "What `attn doctor` says", under Troubleshooting, says what each line means. `attn doctor --json` answers the same in JSON, each finding with the command that fixes it where there is one, within 9 s (a check still waiting by then says so), and exits 0 once it has.
- **`attn docs`** reads these docs in the terminal: `attn docs` lists the sections, `attn docs operations#hooks` reads one, `attn docs start at login` finds one.

An agent can install attn for you: [agents.md](agents.md) is written for it.

## The daemon

### How it starts

- **Any client starts it.** `attn`, `attn agents`, `attn agent`, `attn new` and `attn mcp` start a daemon in the background when none answers. It runs detached, in the home, logging to `logs/daemon.log`. `attn status` and `attn doctor` never start one.
- **One per home.** The daemon holds an exclusive lock on `daemon.pid`. A client that finds a daemon holding the lock but not answering waits up to 10 s for it.
- **In the foreground:** `attn daemon` runs it in the terminal, logging JSON to stderr. ctrl-c stops it.
- **At login:** setup, or `attn daemon install` (below).
- **Not from the board.** An open board that loses the daemon says so and keeps retrying, but never starts one. Reopen the board, or run any command, to start it.
- **Database first.** The daemon opens `attn.db`, migrating it when this attn's schema is newer (after a backup), binds the socket, finishes its first poll (6 s at most) and serves. A database from a newer attn is refused untouched.
- **A clean environment.** The daemon drops Claude's session variables (`CLAUDECODE`, `CLAUDE_PID`, `CLAUDE_EFFORT`, `CLAUDE_CODE_*`) from its own environment and from every `claude` it runs, except `CLAUDE_CODE_CUSTOM_OAUTH_URL` and `CLAUDE_CODE_OAUTH_CLIENT_ID`. It drops the variables that tie a process to a session of OpenCode or Codex too.

### Stop and restart

| Command | What it does |
|---|---|
| `attn daemon stop` | Stops the daemon and waits for it to exit. The next command starts one again |
| `attn daemon restart` | Stops the daemon, whatever build it is, and starts this attn's. Under launchd, has launchd start it |
| `kill <pid>` | SIGTERM, SIGINT or SIGHUP stop it gracefully. `attn status` shows the pid. A second signal kills it at once |

On a signal the daemon ends every watch stream, waits up to 5 s for requests in flight (an `attn mcp` tool call still running then is cut, an error to its client), stops polling, removes the socket, releases `daemon.pid`, closes `attn.db`, and exits 0. Every change is written before any client sees it, so nothing you set is lost.

Agents attn hosts run on in attn's tmux through a stop or restart. The next daemon finds them again.

### Starting at login

Setup, or `attn daemon install`, hands the daemon to your system, which starts it at every login and again if it crashes: launchd on a Mac (at most every 10 s), a systemd user service on Linux.

- **What it writes:** `~/Library/LaunchAgents/com.github.samsar.attn.daemon.plist`, or `~/.config/systemd/user/attn-daemon.service` (another home gets a name of its own). It runs this `attn daemon` and sets `ATTN_HOME`, `CLAUDE_CONFIG_DIR` when you set it, OpenCode's own variables you set (`OPENCODE_DB`, `OPENCODE_CONFIG_DIR`, the XDG folders) and Codex's `CODEX_HOME` unless `config.yaml` turns them off, and `ATTN_CLAUDE_BIN` to the `claude` your shell finds, if any, unless `config.yaml` names one. Its PATH starts with the folders your shell finds your coding agents in, and has `~/.local/bin` and `~/.opencode/bin`.
- **On a Linux server you ssh into,** systemd ends your services as you sign out unless lingering is on for you (`loginctl enable-linger`). attn turns it on; where it may not, it says the `sudo` line to run.
- **The handover.** A daemon already running is stopped first, so the system's is the only one. Agents attn hosts run on.
- **What it refuses:** running as root, an `attn` in a temporary place (a `go run` build), a Linux without systemd for users, and an ssh session on a Mac with no desktop login. Without it, any `attn` command starts the daemon.
- **Run it again** after moving the `attn` binary or a coding agent, or when `attn doctor` says the daemon's PATH lacks one, or changing `CLAUDE_CONFIG_DIR`, `CODEX_HOME` or OpenCode's variables.
- **A daemon that exits 0** (stopped, or refusing to start for a cause only you can fix) stays down until the next login or the next attn command.
- **Undo it:** `attn daemon uninstall`, which stops its daemon too.

### Upgrading

`attn upgrade` brings the newest attn the way this one was installed: by the install script, which checks what it downloads, or by `brew upgrade`. Where another package manager installed attn, it says that one's command. A build of your own is yours to rebuild.

- **The daemon moves by itself.** It looks at its own file every 3 s. Once a new build is there, holds still, and nothing is under way (a reply, a move, a restart, a host being upgraded), it checks that the new build can serve this home, then becomes it, in the same process, so launchd or systemd sees no restart. Agents attn hosts run on.
- **An open board moves too,** once you haven't pressed a key for 5 s: it opens again on the same view, with the same agent selected. It never does so while you type or are in an agent. Until then it says `attn was upgraded · the board opens again by itself`.
- **What is new** is said once, in a toast. The palette's **What's new in attn** has the rest.
- **attn's hooks are brought up to date** where setup put them in: a hook that is new in this attn is added, one you took out stays out. Where that means Codex wants its hooks trusted again, the board says so.
- **A new build that can't start** changes nothing: the daemon goes on as it is, the board says so, and `attn doctor` says why.
- **To hear of new versions:** `attn upgrade --check` says whether there is one. With Homebrew it reads Homebrew's own copy of the formula, as of the last `brew update`; elsewhere it asks GitHub. `attn upgrade --daily on` has attn ask once a day while a board is open, and say so on the board. attn never upgrades by itself.
- **Any attn command** also replaces a daemon that runs an older build at the same path, saying so on stderr. Builds are told apart by file (path, device and inode), not by version. A build from another path (`go run`, another checkout) leaves the daemon running, and says so; `attn daemon restart` starts that build instead.
- **Never a downgrade.** An attn older than `attn.db`'s schema restarts nothing, and `attn daemon restart` and `attn daemon install` refuse.
- **`config.yaml`** written for a newer attn is refused whole by an older one. `attn keys check`, run with the older build, names the lines it doesn't know.

### Logs

- **Where:** `logs/daemon.log`, JSON lines (`slog`). A client rotates it to `daemon.log.1` past 10 MiB as it next starts a daemon; under launchd it isn't rotated.
- **Level:** `ATTN_LOG_LEVEL`: `debug`, `info` (the default), `warn` or `error`. Debug adds a line per poll and per API request, several MB a day; turn it off when you're done.
- **At info:** `daemon ready`, a daily backup line, one line when something starts failing and one when it recovers (the poll, `attn.db` writes, the hook spool, the usage refresh, attn's tmux), the agents attn hosts by run id, resumes, restarts, moves, the transcripts attn copied or dropped (counts and bytes), the search index built or deleted (counts and bytes), and `daemon stopping` and `daemon stopped`. Nothing per poll or per action.
- **Never in them:** titles, prompts, transcript text, what a permission request asks, anything of Claude's global config, your cards and notes, your searches, environment values, or command arguments. Lines name agents, runs and operations by attn's ids, and a failure by its cause; a failure's own words can name a folder or path.

```sh
tail -f ~/.attn/logs/daemon.log | jq -c '{time, level, msg, err}'
```

`logs/node.log` is the same for a node (see Hosts and Linux nodes).

## What lives in `ATTN_HOME`

The home is `~/.attn`, or the directory `ATTN_HOME` names. The home and its folders are mode 0700, its files 0600. attn refuses a non-empty directory without its marker.

| Path | What it is |
|---|---|
| `.attn-home` | The marker that makes the directory attn's |
| `config.yaml` | Your settings (see config.yaml). Optional; a symlink is followed |
| `setup.json` | What you chose in setup, which hooks attn put where, and the last look for a new version |
| `attn.db` | SQLite, in WAL mode: agents, their cards and every write to them, runs, conversations, the event log, replies, restarts and moves (never their text), the chief's memory, desks and tasks (with what you asked, what each agent was told, and what attn and the chief said to each other of it), daily stats, which transcripts attn keeps a copy of, and whether attn asked for a star |
| `attn.sock` | The API socket, while the daemon serves |
| `daemon.pid`, `daemon.start.lock` | The daemon's lock, and the lock clients hold while they start or replace it |
| `search.db` | The index of what was said in your conversations (see Searching conversations). Safe to delete while the daemon is stopped: it is built again, without what only it still had |
| `library/` | Your library: `rules/`, `workflows/` and `notes/`, a markdown file each, and `.removed/`, those you removed (see Your library) |
| `backups/` | Copies of `attn.db` and of your library, and of Claude's `settings.json` and Codex's `hooks.json` before each hook install or uninstall |
| `spool/hooks.jsonl` | Hook events the daemon didn't take at once (it was down or busy), up to 4 MiB. Read and removed at every poll |
| `opencode/` | A reply on its way to attn's plugin in OpenCode, for a second or so: the one file that holds a reply's words (see Replies) |
| `replies.json` | The replies attn put on Codex's queue, or OpenCode's, and waits on, never their text (see Replies) |
| `hangups.json` | The Codexes attn is closing the terminal of, and the processes each had begun, for the next daemon to end should this one die in between, or for attn to end later where its tmux was slow to close it |
| `logs/` | `daemon.log`, `node.log`, and their previous files (`.1`) |
| `tmux/` | attn's own tmux server: its socket (`sock`), its config (`tmux.conf`, rewritten at each start), the tmux binary it runs (`binary`), and `runs/`, each starting run's command and environment, removed as its pane starts and swept at the next start if a pane never does |
| `chief/` | The chief of staff's home: `prompt.md` (attn's, rewritten at each start) and `prompt.local.md` (yours; attn writes it only when you accept a change the chief proposes) |
| `chief-config/` | The chief's Claude configuration, outside its home: system prompt (with its open tasks and memory's view), `mcp.json` and `settings.json`. Rewritten at each start |
| `chief-tasks/` | A file for each agent the chief started, `<task>.json`: the `attn mcp` its Claude is given, with the one tool that writes its own card. Kept, since `u` can bring an ended agent back |
| `agy/` | With Antigravity, on a Mac: a home for `agy` of attn's own, which attn asks for your limits in, about 1 MB. Safe to delete while the daemon is stopped |
| `transcripts/` | attn's copies of transcripts Claude is about to delete, or has: `<session>.jsonl.gz` each (see Transcripts Claude deletes), and `open/`, those being read, expanded |
| `stats/stats.db` | The copy of `attn.db` that `attn mcp`'s `sql` reads. Rebuilt at most once a minute; removed when the daemon stops cleanly (a query in flight finishes first); a killed daemon leaves it for the next start; safe to delete |
| `id` | This attn's id, which a host's node follows |
| `ssh/` | ssh's control sockets for attn's connections to ssh hosts, and each host's lock |
| `made/` | An empty file per provider attn made a machine with, so one no host holds is found again |
| `antigravity-keyring-asked` | On a host only: an empty file whose time says when attn last had `agy` look in a keyring that hasn't answered since (see Antigravity on a host). Safe to delete |
| `node.sock`, `node.pid`, `node.start.lock`, `node/` | On a host only: the node's socket, lock, id and event log, and `node/install.json`, what `attn host add` did there |
| `builds/`, `bin/attn` | On an ssh host only: the builds attn pushed, each in a folder named by its hash, and a link to the current one |

To look inside the database while the daemon runs, open it read-only: `sqlite3 -readonly ~/.attn/attn.db`. A write from elsewhere holds up the daemon for up to 5 s a request.

## config.yaml

`~/.attn/config.yaml` is optional; without it attn takes its defaults. You write it, and so do the board's keys (`?`), its command palette (`:`) and its zen key (`z`), which change only the lines they change.

```yaml
keys:
  archived: A          # a key
  done: [D, ctrl+d]    # or a list: the first is the one hints show
  drop: []             # no key
  next_needs_you: "!"  # a symbol goes in quotes
mouse: wheel
theme: auto
status_line: on
view: zen
harnesses:
  default: claude
  claude:
    path: ~/.local/bin/claude
  opencode:
    path: /opt/homebrew/bin/opencode
  codex:
    enabled: true          # say so if it isn't found
  antigravity:
    enabled: false         # leave it alone
chief:                   # or on, or off
  agents: 5              # its agents at work at once
  starts_a_day: 30       # tasks it may give in a day
  review: on             # or off: a look each week at what you typed
transcripts:
  keep: all              # or board, off
  max: 1GiB
search: on               # or off
ask_star: false          # true by default
hosts:
  vm:
    ssh: dev@vm.example.com
  box:
    exec: [/usr/local/bin/docker, exec, -i, attn-box, /opt/attn/attn, node, dial-stdio]
```

| Setting | Values | Default | What it does |
|---|---|---|---|
| `keys:` | binding name: a key, a list of keys, or `[]` | attn's keys | Rebinds the board's keys. `attn keys` lists every binding by view |
| `mouse:` | `wheel`, `on`, `off` | `wheel` | `wheel`: the terminal keeps the mouse, and the wheel scrolls as the arrows do. `on`: clicks select and open. `off`: attn asks the terminal for nothing. Under 60 columns every view and popup takes clicks and taps with `wheel` too |
| `theme:` | `auto`, `dark`, `light` | `auto` | `auto` derives colors from the terminal's background and follows its light and dark switches. `dark` and `light` set the terminal's background while the board runs, and put it back on quit |
| `status_line:` | `on`, `board`, `off` | `on` | Where tmux's status line shows for agents attn hosts: in every terminal, in the board's own terminal only, or nowhere |
| `view:` | `zen`, `full` | `zen` | `zen`: two-line cards, one hint, the usage line only past 80%. `full`: every hint, three-line cards, the usage line always |
| `harnesses: default:` | `claude`, `opencode`, `codex`, `antigravity` | the first installed, Claude before others | The harness `attn new` and `N` start |
| `harnesses: claude: path:` | an absolute path (`~/` allowed) | `claude` on PATH | The `claude` attn polls and starts. `ATTN_CLAUDE_BIN` wins over it |
| `harnesses: opencode: enabled:` | `true`, `false` | wherever it is found | `false`: attn leaves OpenCode alone. `true`: `attn doctor` warns while it isn't found (see OpenCode) |
| `harnesses: opencode: path:` | an absolute path | `opencode` on PATH | The OpenCode attn reads the version of and starts. `ATTN_OPENCODE_BIN` wins |
| `harnesses: codex: enabled:` | `true`, `false` | wherever it is found | `false`: attn leaves Codex alone. `true`: `attn doctor` warns while it isn't found (see Codex) |
| `harnesses: codex: path:` | an absolute path | `codex` on PATH | The Codex attn reads the version of, starts, and asks whether it runs attn's hooks and what is used of your limits. `ATTN_CODEX_BIN` wins |
| `harnesses: antigravity: enabled:` | `true`, `false` | wherever it is found | `false`: attn leaves Antigravity alone. `true`: `attn doctor` warns while it isn't found (see Antigravity) |
| `harnesses: antigravity: path:` | an absolute path | `agy` on PATH | The `agy` attn starts, and asks for its version and, on a Mac, for what is used of your limits. `ATTN_AGY_BIN` wins |
| `chief:` | `on`, `off`, or the settings below | `on` | `off` stops attn starting the chief of staff, and any agent for it |
| `chief: harness:` | `claude` | `harnesses: default:` | Where its desk runs; `claude` alone can host it yet |
| `chief: agents:` | a whole number, 1 or more | `5` | The most agents the chief may have at work at once. A task past that waits for a place. A change counts from the next task that starts |
| `chief: starts_a_day:` | a whole number, 1 or more | `30` | The most tasks the chief may give in a day of yours. One past that is refused, and the chief says so |
| `chief: review:` | `on`, `off` | `on` | `off` stops attn telling the chief, once a week, to go through what you typed in all your sessions |
| `hosts: <name>: ssh:` | an ssh destination | none | A Linux machine attn puts itself on and reaches by ssh. `attn host add` writes it (see Hosts and Linux nodes) |
| `hosts: <name>: exec:` | a command, as a list | none | A machine whose agents join the board, reached by your command (see Hosts and Linux nodes) |
| `transcripts: keep:` | `all`, `board`, `off` | `all` | Whose transcripts attn copies before Claude deletes them: every agent's, those of agents on the board, or nobody's, which deletes the copies there are within the hour (see Transcripts Claude deletes) |
| `transcripts: max:` | a size: `500MB`, `2GiB` | `1GiB` | The most the copies take, compressed. Past it, attn drops the ones you are least likely to need |
| `search:` | `on`, `off` | `on` | Whether attn indexes what was said in your conversations, to search it. `off` deletes the index within seconds (see Searching conversations) |
| `ask_star:` | `true`, `false` | `true` | Once attn keeps five agents, it asks you once, ever, for a star, in the board's status bar (or after `attn new`, at a terminal). `false` turns the ask off before it shows, for those who script or package attn |

- **Keys** are a character (`a`, `A`, `?`), a named key (`enter`, `tab`, `shift+tab`, `backspace`, `space`, `delete`, `insert`, `up`, `down`, `left`, `right`, `home`, `end`, `pgup`, `pgdown`, `f1`…`f12`), or ctrl with a letter. alt, ctrl with anything else, shift with anything but tab, and sequences are refused, since terminals don't send them alike. ctrl+c always quits and esc always goes back. A key bound twice in one view is refused. `attn keys --free` lists the keys still free.
- **Binding names** are the middle column of `attn keys`, view by view (`move_down`, `go_to_tab`, `page_down`, `chief`, `palette`, …).
- **When it takes effect:** the daemon checks the file every half second and reloads it once a save holds still, within a second or so, without a restart. `harnesses:` and `hosts:` are read as the daemon starts: run `attn daemon restart` after editing them by hand. When you use attn to add, move, remove or destroy a host, the daemon updates just that connection. Other hosts stay connected. An older daemon without live host updates restarts once to pick up the change.
- **A host's command** inherits the daemon's environment, less `ATTN_HOME` and the variables that tie a process to one agent session. It can read any other secret there, so configure a command you trust.
- **A file with a problem changes nothing:** attn keeps the settings it last read well (the defaults, at first; only a `transcripts:` or `search:` with no problem of its own still applies), and the board shows the first problem with its line. `attn keys check [file]` prints every problem as `file:line:column: problem` and exits 1 on any. `attn keys`, `attn status` and `attn doctor` say so too.

## Hooks

Setup puts attn's hooks in the coding agents you tick; `attn install hooks` does that alone, in each one installed. It refuses unless the `attn` on your PATH is the one you run it with. In Claude it adds eleven hooks to Claude's user settings (`~/.claude/settings.json`, or `$CLAUDE_CONFIG_DIR/settings.json`): SessionStart, UserPromptSubmit, PermissionRequest, Notification, PreCompact, Stop, SubagentStop, StopFailure and SessionEnd, which Claude runs in step with itself, and PostToolUse and PostToolUseFailure, which run async so no tool call waits on them. Each runs this attn, by the absolute path install found, with `hook <event> 2>/dev/null || true`, and a 5 s timeout (none for SessionEnd, so your own SessionEnd hooks aren't held up). Running sessions pick them up by themselves.

- **How the file is changed:** only attn's entries, each its own group at the end of its event's list. The file is backed up into `backups/` first, then replaced in one rename, only if Claude hasn't rewritten it meanwhile (three tries). Its mode and a symlink are kept. A file attn can't parse as a JSON object is left alone, with an error.
- **What a hook sends:** the session id, the event, the tool's name, what a permission request asks, whether a subagent fired it, how much background work a Stop lists, a hash of a UserPromptSubmit's prompt (which confirms a reply attn sent), and its parent processes. Never your prompt's text, the transcript, tool output or Claude's messages.
- **How it behaves:** it always exits 0 and prints nothing, so it never changes what Claude does, and gives up within half a second. If the daemon doesn't take the event at once, the hook appends it to `spool/hooks.jsonl` (without what a permission asks). A full spool loses events rather than hold up a session. Hooks never start the daemon. In print and SDK sessions (`claude -p`), which attn doesn't show, a hook does nothing.
- **Cost:** about 10–13 ms a hook. The first hook after a fresh build takes about half a second more while macOS checks the binary.
- **Which home:** a hook reports to the `ATTN_HOME` of its session's environment, else `~/.attn`.
- **Quiet hooks:** a session that begins a turn with no hook heard for 30 s shows `? unknown: no hook events since …` until a hook reports again. Usually attn isn't on that session's PATH, a link dangles, or the project sets `disableAllHooks`.
- **In OpenCode, Codex and Antigravity,** where they are installed, it puts attn's plugin in OpenCode and in Antigravity, and twelve hooks in Codex's `hooks.json`, which Codex runs once you trust them (see each).
- **Uninstall:** `attn uninstall hooks` removes every attn hook and nothing else: the file is back byte for byte as before, with whatever else changed since. On success it also removes the `backups/settings-*.json` and `backups/hooks-*.json` copies attn kept, since they can hold secrets from the file's `env` block.

## Hosted agents

`attn new` starts Claude (or, with `--harness opencode`, `codex` or `antigravity`, OpenCode, Codex or Antigravity: see each) in attn's own tmux server, out of sight. The agent runs on when you quit the board, close the terminal you watched it in, or restart the daemon.

```sh
attn new                          # Claude in this folder
attn new ~/code/app -- --model opus
attn attach a-1234567890ab        # open it here; ctrl+\ gives the terminal back
```

- **tmux:** attn takes the first tmux 3.5 or later on the daemon's PATH, then `/opt/homebrew/bin/tmux` and `/usr/local/bin/tmux`. Its server is attn's alone: its socket is `$ATTN_HOME/tmux/sock`, and it reads only attn's `tmux.conf`, never yours. Its one key is `ctrl+\`, detach. It keeps 10,000 lines of scrollback per agent.
- **`attn new`** runs the `claude` the daemon polls, with your shell's environment, less the variables that name your terminal (`TERM`, `TERM_PROGRAM`, `TMUX`, `ITERM_*`, `GHOSTTY_*` and the like). The environment reaches Claude through a file in `tmux/runs/`, never tmux's command line, which any user can see. It prints the agent once Claude lists the session, or the run id (`r-…`) if Claude hasn't after 8 s; `attn attach` opens either. `--json` prints them as the API does.
- **Scrolling in new hosted sessions.** Codex gets mouse events when it requests them and page keys for the wheel otherwise. In Antigravity, Page Up opens tmux history. Page Down moves toward the prompt and `q` leaves history. The wheel uses history when Antigravity has not requested mouse events.
- **`attn attach <id>`** shows the agent in this terminal; `ctrl+\` gives the terminal back. An agent is open in one place at a time: opening it somewhere closes it where it was. Inside your own tmux it nests (set `extended-keys on` there for shift+enter).
- **`N` on the board** starts one from a picker of the folders your agents ran in. It opens on the host and agent you last started one on.
- **Done or drop** (`D`, `X`) on a hosted agent ends its Claude with a hangup, which saves its conversation. While it works, attn asks first: `e` ends it anyway, `l` archives it and leaves it running. `u` resumes it later.
- **When a hosted Antigravity session closes** and its tmux server survives, attn treats an orderly shutdown as a quit. Antigravity gives the same signal for a graceful stop. A crash or loss of the server still follows recovery rules.
- **When Claude exits** (`/exit`, a crash), the agent ends. attn ends its tmux server once it hosts nothing.

### Recovery after a restart

When attn's tmux server is gone (your Mac restarted, or the server was killed), attn resumes every agent it hosted: `claude --resume <session>`, `opencode --session <id>` or `codex resume <id>` in its folder, with the arguments it was started with, as the same agent, detached. It does this as the daemon starts, once its poll of Claude works, or within a poll when the server dies under a running daemon.

- **Arguments:** a Claude's resume (for the others, see each) carries the arguments `attn new` gave, but never a positional prompt or anything after `--`, nor `--continue`, `--resume`, `--session-id`, `--fork-session`, `--worktree`, `--prefill` or `--bg`. Options such as `--system-prompt`, `--settings` and `--mcp-config` are kept, since a resume needs them to reproduce the session.
- **Environment:** your login shell's (`$SHELL -l -i -c`, 5 s at most), not the shell's you ran `attn new` from. Put what agents need in your profile.
- **A conversation that never began** (no message sent) is started again afresh under the same id.
- **The card** says `resuming it in attn's tmux`, then `resumed after a restart`, or `its turn was cut short` for one that was mid-turn (say `go on` to it).
- **When it can't:** `couldn't resume: <why>`: its folder is gone, its transcript is gone (Claude deletes one after 30 days unused, and attn has no copy), attn couldn't put its copy back, Claude exited as it started, or your login shell gave no environment. Fix the cause and press `u`, or archive it.
- **Not by itself in three cases:**
  - attn's daemon also started again while a session that had just lost its tmux was still exiting. The agent's card then says that it ended, or it is in Archived (`a`): `u` brings it back from either. An `agy` with no conversation yet can't be brought back: start another.
  - attn finds that you went on with it in a terminal of your own. It leaves it alone then, also after you close that one, and `u` brings it back once your own session has ended. Codex's daemon can keep a thread for about a minute after its last terminal closes. When attn saw which tab showed it and no other tab could be showing it, a finished turn with no work left leaves the board after a second confirming look. An OpenCode session is different: attn opens it again beside yours.
  - its harness was off in `config.yaml` when attn's tmux went. It comes back once that is on again, and `u` does nothing until then.
- **`u` on any ended agent** resumes it in attn's tmux the same way, and opens it beside the board.

### Transcripts Claude deletes

Claude Code deletes a conversation's transcript once its file goes unused for `cleanupPeriodDays` days, 30 unless you set it, and the conversation can't be resumed after that. attn copies the transcripts of the conversations your Claude agents on this machine had, as that day nears.

- **When:** as the daemon starts, then hourly, and within a minute of your Mac waking from a longer sleep. attn copies a transcript 3 days before Claude may delete it (half the period, where that is shorter). A running Claude keeps its own transcript in use, so in practice these are agents whose process has ended.
- **The period:** `cleanupPeriodDays` in Claude's managed settings, if they set it; else yours, or 30 if you set none, or a smaller one of a folder your agents on the board run in. A folder's larger one doesn't count, since a Claude running anywhere else deletes by yours. attn never changes it. To have Claude keep every session's transcript longer, add `"cleanupPeriodDays": 365` to `~/.claude/settings.json`.
- **Where:** `transcripts/<session>.jsonl.gz`, gzip, mode 0600. `gunzip -c` reads one without attn.
- **Reading one:** once Claude has deleted a transcript, the Transcript and Conversations tabs, `attn agent log` and the chief read attn's copy, and say so.
- **`u` puts it back.** Resuming an agent whose transcript Claude deleted first writes attn's copy where Claude looks for it, checked against the original's hash, dated now, and never over a file that is there. Recovery, a restart and the panel with a `claude --resume` to run do the same. An agent's earlier conversations are kept to read, never put back.
- **A copy goes** once its agent is used again, since Claude's own transcript is then good for another period; when `keep:` leaves its agent out; or when `max:` has no room. Then the earlier conversations of archived agents go first, then archived agents' current ones, then the earlier ones of agents on the board, then their current ones; within each, the longest unused.
- **What a card says:** nothing while attn keeps the transcript. `transcript goes in 3d` when Claude is about to delete one attn won't keep (`u` before then keeps it in use), and `transcript gone` when it is deleted and attn has no copy. The agent's view has a `transcript` row either way, and `attn doctor` says why attn isn't keeping one.
- **A copy that is damaged** (`couldn't resume: attn's copy of its transcript is damaged`) is never put back. attn leaves it where it is: `gunzip -c` shows what is left of it.
- **While `config.yaml` can't be read:** if the daemon starts on a `config.yaml` whose `transcripts:` it can't read, attn copies nothing and drops nothing for `keep:` or `max:` until you fix it. `attn doctor` says so.
- **Not kept:** OpenCode's, Codex's and Antigravity's sessions, agents on hosts, the chief's desks, and what Claude stores beside a transcript (its subagents' transcripts, long tool outputs, `/rewind`'s file snapshots).
- **Disk:** attn copies nothing while its volume would be left with under 2 GiB free.

### Searching conversations

attn indexes what was said in every conversation Claude Code, Codex, OpenCode and Antigravity keep, on this machine and on your hosts, whether or not attn ran it: `6` then `/` on the board, `attn search <words>` and `/` in Archived search it. `/` inside a transcript doesn't use the index: the daemon reads that transcript for the words, tool calls and their output too, whenever you search it.

- **What is in it:** your prompts, the agent's replies, and the report each subagent ended on. Not tool calls or their output, thinking or attachments; not `claude -p` and `codex exec` runs, nor the chief's desk; not what you took back with a rewind or a revert. `opencode run` and `agy -p` runs are in it, as attn can't tell them from yours.
- **On hosts:** the attn on each host reads its transcripts there and sends their words alone, every few seconds while attn is connected to it. attn never connects to a host for this, so a machine that is asleep stays asleep, and what attn read of it before is still found. One not read whole yet, or whose attn is too old for it, is named under what a search finds. Take a host out of `config.yaml` and what was said on it leaves the index.
- **A harness you turn off** is no longer read, and what the index had of it is deleted as the daemon starts again.
- **When:** the daemon reads every transcript once, in the background, resting between them, then every 2 seconds what was added since. While the first read goes on, a search finds what it has read, and says that isn't all.
- **What matches:** a conversation where one message holds every word, each by its start, in any case and with or without accents. The 50 last spoken in show, the latest first.
- **What Claude has deleted** is still found. Where attn kept a copy of the transcript, that opens; where it didn't, the prompts and replies in the index do, and attn says it can't be resumed.
- **What you delete in Codex or OpenCode** leaves the index within seconds: neither deletes a conversation by itself. Where its folder or its database is missing or can't be read, nothing is taken to be deleted.
- **A conversation attn never knew** opens too, with the two commands that go on with it where attn knows them (`cd`, then `claude --resume`). attn never runs them.
- **One on a host** opens there. While attn can't reach the host, it opens as the prompts and replies the index has, saying so.
- **A transcript attn can't read** is counted by `attn doctor` and tried again, ever later; the others are searched meanwhile.
- **Where:** `search.db`, mode 0600, about 2% of your transcripts' size. It is a cache: never backed up. An upgrade carries it over. One that is damaged, or that a newer attn made, is deleted and built again, even when a search is what finds the damage.
- **Turning it off:** `search: off` in `config.yaml` stops it, asks your hosts for nothing, and deletes the index within seconds. While attn can't read that setting, it neither indexes nor deletes.
- **`attn search --rebuild`** deletes the index and builds it again. What was said in conversations with no transcript or copy left is lost with it, so it says how many those are and asks first. So are the reports of subagents in a conversation attn has only a copy of, as a copy lacks them. What was said on a host is read again once attn is connected to it.

### Your library

Your rules, workflows and notes are markdown files in `~/.attn/library`, one an item, in `rules/`, `workflows/` and `notes/`. `7` on the board and `attn library` (`list`, `show`, `add`, `edit`, `remove`) manage them, and so does any editor: attn keeps no copy and no index, and reads the files each time.

- **A name** is letters, digits, `-` and `_`, 64 at most, then `.md`. The title is the file's first heading, else the name.
- **Bounds:** 64 KiB a file, 500 files a kind, plain files only: attn doesn't follow a link. A file it doesn't read is listed with the reason, and past 500 a line says how many are left out. Hidden files, and what an editor leaves beside the file it has open (`name~`, `#name#`), aren't listed.
- **Two editors:** attn names the version it read as it writes or removes an item, and is refused if the file changed since. A file you save in your own editor is written by that editor, which has its own rules.
- **Removing** one moves its file to `library/.removed/`, its name with the time added, never over another. attn deletes nothing there.
- **Your editor** is `$VISUAL`, else `$EDITOR`, else `vi`. The variable can hold arguments and quotes, split as a shell would; attn runs no shell on it, so `~` and `$HOME` in it stay as they are.
- **No secrets:** the files are plain text, and copied into the daily backup. Keep passwords, keys and tokens out of them.
- **attn gives it to no agent,** and writes none of it outside its own home.

### Replies

`attn reply <id> <text>` (or `-` for stdin, 8 KiB at most) types a reply at a hosted agent's prompt and waits for Claude to take it.

- **Only when** attn started the agent, it waits at its prompt with no dialog open, no terminal shows it, and attn's hooks are installed. attn never types into a terminal of yours.
- **Bound to its turn:** the reply answers the turn the agent was on as you ran it (or `--turn`). If the agent moved on, it is refused.
- **Typed** as one bracketed paste, then Enter. Text starting with `!` or `/` needs `--command`.
- **It joins a draft you left there.** attn can't see text you typed at the prompt before you detached: the reply goes after it, and both are sent as one. A draft that starts with `!` could run as a command. Clear the prompt before you detach.
- **Confirmed** by the UserPromptSubmit hook's hash of the prompt. It prints `✓ delivered` and exits 0, or `✖ not confirmed` (no matching prompt in 15 s) or a refusal, and exits 1. attn never types a reply twice.

**To a Codex agent,** attn puts the reply on the queue Codex keeps for the session, rather than type it, so a terminal may show the agent, and a draft there stays as it is.

- Codex looks at its queue every 10 s. What it hasn't taken in 30 s attn takes back: `✖ not delivered`. If you prompt the session yourself first, attn takes the reply back at once.
- `✖ not confirmed` means Codex may have taken it, or may still: look in its session before you send it again. attn never puts a reply there twice, also when it restarts meanwhile.
- **Refused:** after a turn you interrupted, until you prompt the session yourself; before its first prompt; text that starts with `!` or `/`, since the queue takes words, not commands; and while attn's hooks wait for your trust.
- With `Implement this plan?` open, a reply begins a turn of its own, and the plan isn't implemented.
- **To a Codex on a host,** the attn there queues the reply and takes it back, also while the host is out of reach. `attn reply` then says that the host stopped answering, and `attn agent events <id>` how the reply ended, once it answers again.

**To an OpenCode agent,** attn puts the reply on the queue OpenCode keeps for the session, so a terminal may show it, and a draft there stays as it is.

- attn's plugin in the TUI does that, so the text is on no command line. attn leaves it for the plugin in a file only you can read (`opencode/` in attn's home), gone within a second or so, and after 6 s at most. OpenCode takes the reply as soon as no turn runs, usually within a second.
- **It answers no approval or question.** One that is open refuses the reply. If a turn began just before the reply, attn takes it back: `✖ not delivered`.
- **Refused** too: before its first prompt; text that starts with `!` or `/`; and in a TUI that hasn't loaded this attn's plugin (`began before attn's plugin there took replies`): quit it, and `u` resumes the session.
- **To an OpenCode on a host,** the attn there does this, as for Codex.

**To an Antigravity agent,** attn types the reply too, but `agy` takes a paste while it asks for your approval as well, and Enter would then approve. So attn makes sure that no reply answers for you:

- **It looks twice,** before the paste and again before Enter, at `agy`'s own records (its steps and its subagents') and at whether its cursor shows and has moved with the text. It reads nothing of the screen. If anything changed, it doesn't press Enter: `✖ not typed`, and the text may be at the prompt. The next reply is refused until you have opened the session, as after `✖ not confirmed`.
- **Refused:** while it asks you anything, or attn can't tell; while a subagent or a command it left still runs, since `agy` goes on by itself as that ends; before its first prompt; text that starts with `!` or `/`, with `--command` too; and a single character, which could answer a question.
- **Confirmed** by the prompt in `agy`'s own transcript, so it needs no hooks.

### Restarting onto a new Claude

A Claude Code release takes effect once a session restarts. attn reads the installed version from where the `claude` path leads (the native installer's link, Homebrew's cask, a version manager's folder, npm's `package.json`), never by running it. A wrapper script names no version, and then attn restarts nothing.

- **Restart:** the palette's `Restart on Claude <version>` or `Restart all on Claude <version>`, or `attn agent restart <id>|all [--no-save]`. `--cancel` calls one off until attn begins to end Claude.
- **It waits for a safe point:** the turn done, nothing running behind it, nothing asked of you. It never cuts a turn short.
- **Saving first** (the default): attn types a prompt asking the agent to save what it would keep, waits for that turn, then restarts. This needs the hooks and no terminal showing the agent.
- **Codex agents** restart the same way, onto the Codex installed. The save prompt goes through Codex's queue, so a terminal may show the agent. An npm install's `codex` names no version, and then attn restarts none.
- **Antigravity agents** restart the same way, onto the `agy` installed. attn types the save prompt as it types a reply (see Replies): it needs no hooks, but no terminal showing the agent. If attn can't see that `agy` waits at its prompt, it doesn't press Enter, and the agent goes on as it is, not restarted.
- **OpenCode agents** restart the same way, onto the OpenCode installed, the save prompt through OpenCode's queue. A newer OpenCode replaces the server that every OpenCode session shares, yours too: turns there are cut short and pick up again by themselves in a moment. attn says so before (on the palette's row, the card, and in the command's answer), and `--cancel` calls it off.
- **The restart** hangs up Claude and resumes the conversation in the same tmux session, once the old Claude has exited (75 s at most, longer if your login shell sets `CLAUDE_CODE_SESSIONEND_HOOKS_TIMEOUT_MS`). A terminal showing it stays on it; text you were typing there, not yet sent, is lost.
- Agents in terminals of yours show as behind too; restart them yourself, or move them in.

### Moving a session in

A Claude you started in a tab of your own can move into attn's tmux (and a Codex or an `agy`, with some differences: see Codex, Antigravity; and an OpenCode, below): the palette's `Move into attn`, or `attn agent move <id>` (`--cancel` to call it off).

- At its safe point, attn sends your Claude SIGTERM (its pid and start checked first), waits for it to exit (75 s at most), and resumes its conversation in attn's tmux with the arguments it was started with. It stays the same agent, card and history included.
- **What it leaves behind:** the confirmation names the variables your Claude had that your login shell lacks or sets differently, which the resumed Claude goes without. Names only, never values.
- **Arguments** are read from the process as attn first saw it. A session whose arguments attn couldn't read (npm's install of Claude writes its title over them) is refused.
- **Your tab:** in iTerm2 and Rex, the board types `attn attach <id>` there once your shell is back at its prompt, so you stay where you were. Elsewhere, run it yourself.

**An OpenCode session** opens in attn's tmux beside your TUI, since OpenCode lets several show one session. Nothing ends, not even a turn, so it goes at once, and your TUI shows the session until you close it there. The board has one agent for the two. If you quit attn's, the session is yours again. OpenCode runs a session's commands in the environment of the TUI that opened it last, so from then on without the variables the confirmation names. A TUI started with `--standalone` or `--server` is refused, as its sessions run in another server.

## Terminals

Enter on a card brings the agent's tab to the front and marks it read. For agents attn hosts, the board opens tabs and splits in the terminal it runs in.

| Key | iTerm2, Ghostty, Rex, kitty, WezTerm | Anywhere else |
|---|---|---|
| Enter, a session of yours | Goes to its tab. In a window under 60 columns, opens its transcript, and `o` goes to its tab | A toast says where it runs. Under 60 columns, the same as in iTerm2 |
| Enter, a hosted agent | Shows it in the board's own terminal, in place of the board (`ctrl+\` brings the board back); goes to it instead where a terminal shows it already, or, under 60 columns, opens its transcript | Same |
| `o` | Brings the terminal showing a hosted agent to the front, or opens a tab running `attn attach <id>` | A toast gives the command |
| `b` | Opens the hosted agent in one split to the board's right, or switches that split to it | A toast gives the command |
| `s` | Opens your login shell in a split, in any agent's folder | A toast gives the command |

| Terminal | How attn finds a session's tab | What to know |
|---|---|---|
| iTerm2 | The `ITERM_SESSION_ID` its hooks report, else its tty | macOS asks once whether attn may control it |
| Ghostty | Its tty. Ghostty 1.3.x, which reports no tty, matches folder and Claude's title | The same. For Linux, see below |
| Rex | `REX_SESSION`/`REX_BLOCK` from its hooks, else its tty | Switching to another tab or session needs Rex's Remote Control (Settings › Rex Server) |
| kitty | `KITTY_PID` and `KITTY_WINDOW_ID` from its hooks, else its tty, in every kitty running | For a board in kitty, and only once `kitty.conf` has the two lines below |
| WezTerm | `WEZTERM_PANE` from its hooks, else its tty | It brings a tab forward in its own window only: where that isn't the board's, the toast says to switch to it |

**Ghostty on Linux** needs Ghostty 1.4 or later. `b` and `s` open a window there, since Ghostty can't be told what to run in a split; your desktop places it, so a tiling one puts it beside the board. attn opens tabs and windows only in the Ghostty that answers on your session bus: from one started as `ghostty -e …`, or with a `class` of its own, a toast gives the command. On Hyprland, attn also brings an agent's window forward, on any workspace. On other desktops, that window may stay behind.

kitty takes no commands until you say so. Add these to `kitty.conf` and restart kitty; attn then has the socket of each kitty from the board's own:

```
allow_remote_control socket-only
listen_on unix:/tmp/kitty
```

- **Permission:** the first time, macOS asks whether the board's terminal may control iTerm2 or Ghostty. If you said no, allow it in System Settings › Privacy & Security › Automation. Rex, kitty and WezTerm need none: attn uses their own commands (`rex`, `kitten @`, `wezterm cli`).
- **How:** each key runs `/usr/bin/osascript`, or the terminal's own command, with the tab's id, tty or folder passed as arguments, never as script. It only selects and activates; it types nothing, except `attn attach` after a move. Each key has 5 s.
- **What a new tab runs:** attn's absolute path, `attach` or `shell --hold`, and the agent's id. In iTerm2 and Ghostty, attn refuses to open tabs from a path with a space or quote.
- **Coming back:** keep the board in a tab of its own (`⌘1`), or run it in iTerm2's hotkey window or Ghostty's quick terminal.
- **The board's tab** is titled with what needs you (`attn · 3 need you`), then the agents attn can't tell of (`attn · 3 need you · 1 unknown`): most count once their card has said `unknown` for 40 s. In iTerm2 3.7.5 or later it also reports what needs you as the tab's status (OSC 7501).
- **After the terminal restarts** (an update, a crash, a reboot), a terminal that supports the program resume protocol (OSC 7577, as Rex does) can bring the board back in its tab: the board tells it to run attn's path again. Quitting the board (`q`, `ctrl+c`) clears that, and a board run with `ATTN_HOME` set isn't brought back. Nothing the board starts inherits the terminal's resume token.
- **Background sessions** Claude runs (`claude --bg`, or ← at a prompt): Enter goes to the pane that shows it; where none does, the toast gives `claude attach <id>`.

## Hosts and Linux nodes

A host is a machine, container or sandbox whose agents join the Mac's board. A Linux machine your ssh reaches is added by `attn host add`, which puts attn there and keeps it at the Mac's build. Anything else is reached through a command whose stdin and stdout get to `attn node dial-stdio` there (`docker exec -i`, `gh codespace ssh`), written in `config.yaml` by hand.

```yaml
hosts:
  vm:
    ssh: dev@vm.example.com
  box:
    exec: [/usr/local/bin/docker, exec, -i, attn-box, env, ATTN_HOME=/srv/attn, /opt/attn/attn, node, dial-stdio]
```

### SSH hosts

```
$ attn host add vm ssh dev@vm.example.com
vm: Linux x86_64 (bash); nothing of attn's there yet
vm: pushing attn 0.4.0 (55cfe8f) for linux/amd64: 9.8 MB … 3.1 s
vm: checked (sha256 6abdffedcd664c1b…), in place at ~/.attn/builds/6abdffedcd664c1b
vm: kept by systemd (attn-node.service); lingering is on
vm: added to config.yaml; restarted the daemon; vm connected
```

On the board, `A` in Hosts does the same: pick `one you reach by ssh`, type the destination, and the board runs `attn host add`, the host's row saying each step and, should it fail, why and what to do first. Where ssh doesn't know the host's key yet, the row shows it (`needs you: dev@vm.example's host key is new to ssh: ED25519 SHA256:…`), and `A` on that row trusts it and tries again. Where the key changed, `A` shows both keys and asks you to type the host's name. Where ssh needs a password, a passphrase or a code, `A` on the row lets you log in, and the add goes on.

- **The destination** is as ssh takes it: an alias of your `~/.ssh/config`, `user@host`, or `ssh://user@host:port`. Your ssh config's ProxyJump, keys and Tailscale names apply. A `+` in the user is fine as `user@host` (`vm+box@vm.exe.xyz`, as exe.dev gives it); in the `ssh://` form ssh reads a `+` as a space. The host is Linux on x86_64 or aarch64.
- **attn's ssh** is `/usr/bin/ssh` in batch mode, through a ControlMaster of attn's (`~/.attn/ssh/`). It never asks for a password, a passphrase or a code: `attn host login` has ssh ask you, once (below). It never accepts a host key by itself; the one exception is a provider's VM attn made itself, below.
- **A host key ssh doesn't know yet** you check and trust in attn, as ssh's own `yes` would have you do. attn fetches it with ssh, logging in nowhere, and shows its type and fingerprint as `ssh-keygen -l` does (`vm: dev@vm.example's host key is new to ssh: ED25519 SHA256:…`). In a terminal, `attn host add` asks whether to trust it and go on; `--host-key SHA256:…` trusts that key alone, and `attn host take`'s `--yes` trusts none. Trusted, ssh's own line for it goes in the first of your `UserKnownHostsFile` (`~/.ssh/known_hosts`, unless your config says otherwise), and the add goes on (`vm: dev@vm.example's ED25519 key trusted: its line added to ~/.ssh/known_hosts`). attn fetches it again as it trusts it, and refuses a key other than the one you were shown. Check the fingerprint against the host's own first (`ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` there, or what your provider shows). A host key that changed is refused: find out why, then run `ssh <destination>` by hand. It forwards nothing (no agent, X11, ports or environment) and asks for no tty.
- **A host key that changed** has ssh refuse the host, which says `needs you: dev@vm.example's host key has changed since ssh last saw it: attn host key vm shows both, and asks`. A machine rebuilt under the same name has a new key; so does someone in between, so check the new one against the host's own. `attn host key vm` shows the key you trust and the one the host has now, and replaces it only once you type the host's name; `attn host add` asks the same. On the board, `N` in Hosts does it. Without a terminal, `--replace-host-key SHA256:…` names the new key, and nothing else answers. attn takes the old key's lines for that host out of the first of your known hosts files and adds the new key's; every other line stays as it was, and the file as it was is kept beside it (`known_hosts.attn-<time>`, the newest three). It leaves to you, saying where to look, a revoked key, a host a certificate authority vouches for, and an old key in another file or on a line with a pattern. Where the key you trust is the host's still, and `HostKeyAlgorithms` in your ssh config is what has ssh ask for another, it says so and changes nothing. It never replaces a key by itself. After several tries in a row, a host may answer `Connection reset by peer`: newer sshds hold off an address that connects without logging in, so wait a minute.
- **A host that asks for a login** (a password, your key's passphrase, a one-time code) says `needs you: ssh can't log in to dev@vm.example by itself (…): attn host login vm asks you`. `attn host login vm` runs ssh there in your terminal, where ssh asks you itself; `attn host login vm --ssh <destination>` does it for a host you are about to add. attn never reads, keeps or logs what you type. Its later calls share that login for as long as the connection holds, the daemon's too, which connects at once. A key whose passphrase you type goes to that terminal's ssh agent, unless your ssh config says otherwise (`AddKeysToAgent`), and attn logs in by itself from then on where its daemon uses the same agent: the one `SSH_AUTH_SOCK` named as the daemon started. `IdentityAgent` in your ssh config, naming an agent's socket, has both use it. A host that takes a password or a code needs you again once the connection drops. On the board, `N` in Hosts does it. Not for an exec host, or an exe.dev VM that isn't running.
- **A host ssh offers too many keys** (`Too many authentication failures`: your agent holds more than it allows) says so. Set `IdentitiesOnly yes`, and `IdentityFile` for the key it takes, for it in your ssh config; or, where it takes a password, `attn host login vm --no-keys` offers none, so it asks you. `N` in Hosts does the latter by itself.
- **What it puts there:** `~/.attn` (0700): the build, pushed gzipped and checked by its SHA-256 there, in `builds/<16 hex>/`, `bin/attn` linking to it, the node's own state, and `node/install.json`. Nothing outside `~/.attn` but lingering, if you say yes. It refuses a `~/.attn` that isn't attn's, another OS or architecture, too little room, a node another host already reaches, and a node another attn put there (`attn host take` makes it this machine's). Run again, it puts right what it finds wrong.
- **Keeping the node:** where your systemd user manager lingers, the node runs as the transient unit `attn-node.service` (another home than `~/.attn` gets `attn-node-<8 hex>.service`), restarted if it fails (no unit file); elsewhere detached. Either way it starts in your login shell's PATH, `CLAUDE_CONFIG_DIR`, `CODEX_HOME` and OpenCode's variables, as a terminal there gets them, not the ssh session's, which misses what `~/.bashrc` sets after it returns early for a command ssh runs. It takes the first tmux 3.5 or later on that PATH, else attn's own (below). With lingering off, `add` asks to turn it on (`--linger` says yes). Over ssh that usually needs `sudo loginctl enable-linger <user>` there, which attn names and never runs.
- **Upgrades are automatic:** after a `brew upgrade attn` or a `make build`, the next attn command's daemon finds the host's node of another build, by its hash, and puts the new one there: the host shows `upgrading`, its agents offline, then `connected`. Two builds are kept there. One that fails is said in `attn host list` and tried again 10 minutes later. The daemon pushes the Linux build it found as it started: where only the Linux builds changed, `attn daemon restart`. A host with no `~/.attn` stays offline, asked again every 15 minutes: attn installs only where `attn host add` put it.
- **A login it can't make** (a password, a passphrase or a code wanted, an unknown or changed host key) says `needs you` and is asked again every 15 minutes, or as soon as `attn host login` logs in. For a host key ssh doesn't know, `attn host add <name>` in a terminal shows it and asks; for one that changed, `attn host key <name>`.
- **`attn host remove vm`** asks first (`--yes` answers): it stops the node, turns lingering off if attn turned it on, removes `~/.attn` there, then takes the host out of `config.yaml`. Your other files there are untouched. It refuses while attn's tmux there holds a session, but waits, 15 s at most, for one of an agent that attn is just ending. `--forget` takes the host off this machine alone.
- **`attn host take vm`** follows a node another attn follows, or put there, from this machine. It asks first: the other attn loses what it hadn't read, and is refused from then on.
- **One change at a time:** `add`, `take`, `remove` and the daemon's upgrades of a host wait for each other; a command that waits says so, and ctrl+c stops it.
- **Not yet:** a host's agents resumed by attn by itself after its tmux was lost (`u` resumes each); a pasted sign-in token.

- **The name:** lower-case letters, digits and `-`, at most 32, never `local`. It is part of the host's agents' ids, so renaming a host makes new agents.
- **An exec host's command** runs as given, its first word an absolute path or a command on the daemon's PATH. It runs without the daemon's `ATTN_HOME`: give the node's in the command.
- **The stream is not encrypted by attn.** It carries session data, transcripts and whatever you type there. Use `ssh` (or another encrypted transport) for a remote host; a plain TCP connection or a shared pipe is readable on the way.
- **The same build:** a host must run this machine's build of attn. The Homebrew formula installs `attn-linux-amd64` and `attn-linux-arm64` beside attn, and `make build` writes them to `bin/`, static. An ssh host is upgraded to it; an exec host of another build is refused.
- **`attn host list`** shows each host's state (`connecting`, `connected`, `offline since …`, `refused`, `upgrading`), its machine, system, build and clock offset, how an ssh host's node is kept and its tmux, and the last gap in its log.
- **Offline,** a host ends nothing: its agents show as unknown until it is back. The daemon redials after 1 s, backing off to a minute.
- **Nothing is lost:** the node logs each change on its own disk (`node/log`, up to 16 MiB not yet read by the Mac) and the Mac replays it once the stream is back. What the Mac couldn't read shows as a gap.
- **One attn per node:** a node follows the first attn that reads its log; until one does, it is the attn's that put it there. `attn host take` releases an ssh host's; on another, on the host: `kill $(cat ~/.attn/node.pid)`, then `rm -r ~/.attn/node/log`.
- **On another host:** agents attn started there are entered, replied to and resumed as this machine's (see Agents on a host). Moves into attn and restarts onto a new version work on this machine's agents alone, and an exec host's agents can't be entered: run `attn attach <run id>` in its home.
- **Hooks on an exec host:** run `attn install hooks` there, with the node's home.

On the host, `attn node dial-stdio` writes one line, `attn dial-stdio`, starts `attn node serve` when none runs, then carries the stream. `attn node serve` serves `node.sock` (no TCP port) until SIGTERM; its tmux and agents run on after it. A node and a daemon never share a home.

### Agents on a host

An ssh host runs agents as this machine does: attn starts them in its own tmux there, in your login shell's environment there, and the board enters, replies to and resumes them.

```
$ attn host add vm ssh dev@vm.example.com
…
vm: put attn's hooks in Claude's settings there, so each agent's turn reaches the board at once? attn host remove takes them out [y/N] y
vm: attn's hooks put in /home/dev/.claude/settings.json, which attn backed up first
vm: added to config.yaml; restarted the daemon; vm connected
on vm:
✓ system   linux/amd64
✓ machine  4 CPUs and 15.6 GB of memory
✓ shell    bash (/bin/bash), its environment read in 0.2 s, which agents here start in
✓ tmux     /usr/local/bin/tmux, tmux 3.8: attn starts agents with it, replies included
✓ tmux     /usr/bin/tmux, not used: /usr/bin/tmux is tmux 3.4
✗ claude   claude 2.1.322 at /home/dev/.local/bin/claude (on the login PATH alone), not signed in: attn host signin vm signs it in
✓ hooks    installed in /home/dev/.claude/settings.json (11 events)
✓ git      git 2.43.0
✓ disk     41.2 GB free in /home/dev
✓ node     kept by systemd (attn-node.service), lingering on; attn's tmux runs in a scope of its own (attn-tmux-*.scope)
```

- **The doctor** (`attn doctor --host vm`, and the end of `attn host add`) is attn's own on the host: its system and memory, your login shell there, every tmux on its login PATH and the one attn uses (3.5 or later, else attn's own; replies need 3.7), Claude and whether it is signed in, attn's hooks, git, free space, and how the node is kept. Of `claude auth status` it reads only whether Claude is signed in and how, never the account's email or organization.
- **Hooks:** `attn host add` asks before it puts attn's hooks in Claude's settings there (`--hooks` answers yes), backing the file up into `~/.attn/backups` there first and keeping every other setting. They tell the board as each turn ends, within a second. `attn host remove` takes them out exactly. A reply to an agent there needs them. With OpenCode, Codex or Antigravity enabled, and installed there, the same yes puts attn's plugin or hooks in it (see OpenCode on a host, Codex on a host, Antigravity on a host).
- **Signing in:** `attn host signin vm` runs Claude's own sign-in there, over `ssh -t` in this terminal: open the link it prints, and paste the code back. On the board, `N` in Hosts does it for a host whose Claude isn't signed in, then goes on to pick a folder there, and `A` for the host it just added. `attn host list` says under its table whether Claude is signed in on each host. attn never copies your login.
- **Starting one:** `N` on the board, `tab` to `where` and `→` to the host, then a folder there; or `attn new --host vm --dir ~/project`. Nothing of this machine's environment goes along: Claude starts in your login shell's environment there, and is the claude that shell finds. It is refused, saying why, while the host is offline or no tmux there runs agents; where Claude there isn't signed in, the board signs it in first, and `attn new` names the command.
- **Entering one:** Enter, `o` and `b` open it by `ssh -t` through attn's connection to the host, and `ctrl+\` brings the board back. ssh's escape character is off, so `~.` reaches Claude. A terminal type the host doesn't know is taken there as `xterm-256color`.
- **Replies and `u`** work as on this machine; `u` resumes it on its host, in its folder and conversation.
- **Upgrades and restarts never end an agent:** where systemd keeps the node, each attn tmux server there runs in a scope of its own (`attn-tmux-*.scope`). A process an agent leaves running keeps its server's scope after the server ends; the next server starts in another.
- **`attn host remove`** is refused while an agent runs there that attn isn't ending, saying how to end it, and stops every scope of attn's tmux there, with what its agents left running.

**On Linux,** attn runs as a node: the daemon's poll, attn's tmux and the hook spool, as on macOS; the board stays on the Mac. It takes the system's tmux where that is 3.5 or later (Debian 13 has 3.5a), else its own. Replies, and restarts that save first, need tmux 3.7. `attn daemon install` refuses there. Setting the clock by more than a second while a node runs can lose hook events; `attn daemon restart` puts it back in step.

**attn's own tmux:** attn's Linux builds carry tmux 3.8a, for a host whose own is missing or older than 3.5, as Ubuntu 24.04's 3.4 is, so there is nothing to install there. attn unpacks it into `~/.attn/tmux/own/`, checks it by its SHA-256 each time it chooses a tmux, and starts agents in it: `attn host list`, Hosts' details and `attn doctor --host` say `tmux 3.8a, attn's own: the system's 3.4 is too old`, and so does `logs/node.log` there, once. It is on nobody's PATH, the system's tmux stays as it is, and `attn host remove` takes it away. A running agent keeps the tmux it started in through upgrades of either. Where an agent runs `tmux` itself there, the system's older one can't talk to attn's server: `env -u TMUX tmux …` uses a server of its own. Its fixes come with attn's releases, and the licences of what it is built from are in `LICENSES-tmux.txt`. In a home mounted `noexec`, neither attn nor its tmux can run.

### exe.dev hosts

attn reaches [exe.dev](https://exe.dev) VMs as hosts, through exe.dev's own CLI over your ssh (`ssh exe.dev`): run `ssh exe.dev` once by hand first, so ssh knows its key and yours.

```yaml
hosts:
  box:                    # moved onto exe, its ssh: kept
    provider: exe
    machine: box
    ssh: dev@box.exe.xyz
  sb1:                    # made by attn host new
    provider: exe
    machine: sb1-3fa9c2
```

- **attn only reads by itself:** it runs `ssh exe.dev ls --json`, every minute while a host is connecting or offline and every five otherwise, and within seconds of a host dropping (a minute at most, while exe.dev answers). It never pauses, resumes, makes or removes a VM unless you run the command, or press its key in Hosts (`p`, `u`, `A`, `X`). It asks exe.dev nothing while no host is an exe.dev VM and attn made none there.
- **A sleeping VM is never woken:** attn dials an exe host only while exe.dev says its VM is running. Asleep, stopped, starting, missing, in error, or with exe.dev not answering, the host shows why (`sb1 is asleep since 10:42: attn host start sb1 wakes it`) and is dialed again once that changes. A host that drops waits for a list asked since to say its VM still runs, as a stream that dies may be its VM pausing (`sb1 stopped answering: waiting for exe to say how its machine is`). Where that list fails, it waits for the next one that answers, 1, 2, 4 or 8 minutes on, and says so (`…; attn asks exe again by 10:44, as the last list failed: …`). Enter, `attn host signin`, `attn shell` and `attn doctor --host` refuse such a host the same way.
- **Agents on a paused VM** show as they were when its host last answered, marked `asleep`: one waiting on you still needs you; one that was working shows `frozen mid-turn on sb1 since 10:42:00`, never running. After a daemon restart, or where the VM may have run unseen first, each says `with sb1, asleep since 10:42:00`; since is when attn first heard it asleep, so after a restart, the restart, and after a pause within a minute of the host's last drop, up to a minute after the pause. Nothing is recorded meanwhile, and `attn host start sb1` brings them back as they were. A VM that stops (a lapsed plan) ends attn's tmux there: at its next start each agent attn started there shows `lost with attn's tmux on sb1 when its machine stopped on Dec 9 10:42: u resumes it there`, and `u` does. A Codex still at its opening question has no conversation to resume, and says so instead: start another with `N`.
- **Moving an ssh host onto exe:** `attn host add box exe <vm>` checks that exe.dev lists the VM running and that `box`'s `ssh:` reaches it (`--force` skips that), keeps `config.yaml` as it was in `config.yaml.before-provider` (once), and moves `box`, its node, log and agents unchanged. `attn host add box ssh <its ssh:>` puts it back.
- **`attn host new sb1 exe`** makes a VM named `sb1-<6 hex>`, tagged as this attn's, and puts attn there. `--option standalone=true` makes a standalone VM (billed by the second while it runs, not for CPU and memory while paused), as your plan allows; `image`, `cpu`, `memory`, `disk` and `egress` pass through. It refuses past 3 VMs attn made, kept ones included. It says each step as it starts, and ctrl+c says where it leaves the VM. `A` in Hosts does the same from the board. ssh takes the new VM's host key the first time it sees it, into your `known_hosts`, and refuses one that changed (`exe's sb1-3fa9c2's host key has changed since ssh last saw it: find out why; ssh-keygen -R <its host> removes the old one, and attn takes the new one`; `ssh exe.dev ls --json` gives its host, `ssh_host`). attn takes no host key for a VM it didn't make: ssh to it once by hand. If it fails after making the VM, the VM is kept, and `attn host new sb1 exe` again goes on with it, making no other (`--machine sb1-3fa9c2` names the one to go on with, and makes none if it is gone); a host by that name that is connected is refused.
- **VMs attn made that no host holds,** as a failed or cut-off `attn host new` leaves one, show in Hosts as `kept` and under `attn host list`, since each may bill: `exe keeps sb1-3fa9c2 (lon), which attn made and no host holds: attn host new sb1 exe goes on with it, or ssh exe.dev rm sb1-3fa9c2 removes it`.
- **`attn host start sb1`** resumes it and **`attn host pause sb1`** pauses it, keeping its memory, so its agents go on where they were. exe.dev has no stop. `u` and `p` in Hosts do the same.
- **`attn host destroy sb1`** asks, refuses while agents attn started run there (`--end`) and for a VM attn didn't make (`--force`), removes the VM and the host. `X` in Hosts does the same after a question of its own, ending those agents too; it has no `--force`. `--machine sb1-3fa9c2` destroys that VM or none. If it is cut off, run it again: it goes on from where it stopped, and takes the host out where exe.dev no longer lists the VM, saying so. exe.dev lists only the VMs of your ssh key's account: if you changed keys, check the VM is gone. `attn holds no host sb1` means it had finished. A host you took out of `config.yaml` by hand keeps its VM: the command then destroys nothing, and names the `ssh exe.dev rm` that does.
- **Missing:** a VM exe.dev stops listing shows `missing` only after ten minutes of lists that are surely of your account: each names a VM of your hosts, one attn made, or one such a list named. Lists through another account's key count for nothing. Nothing ends until you run `attn host forget <name>`. A VM no list names at all (a wrong `machine:`, or another account's key) is `unknown`, listed every five minutes, saying so: `exe lists no sb1-3fa9c2, sb1's machine: check its name in config.yaml, or attn host remove sb1 --forget once it's gone`. Where the lists name another of your hosts' VMs or one attn made, it turns `missing` after ten minutes, as above.
- **Hosts (`3`)** shows the VM's state while it isn't running (`asleep 1h`), where it is (`exe sb1-3fa9c2 (lon)`), `exe lists no sb1-3fa9c2` for a VM no list names, and `provider failing` while exe.dev doesn't answer.
- **Going back to a build without exe.dev:** `attn host add box ssh <dest>` for each moved host, or `cp ~/.attn/config.yaml.before-provider ~/.attn/config.yaml && attn daemon restart`. VMs attn made keep running and billing: `ssh exe.dev rm <vm>` removes one.

## OpenCode

attn shows OpenCode 2 sessions (2.0.30 or later) on the board beside Claude's: what each is doing and what it waits on you for. It also starts OpenCode in its own tmux, resumes it and ends it, replies to it, restarts it onto a new version, and opens a session of yours there, as it does Claude (below).

1. `attn install hooks`, which writes attn's plugin.
2. Restart the OpenCode TUIs that were open. `attn doctor` names those that don't report. A later change of the plugin, as an upgrade of attn brings, OpenCode loads by itself.

- **The plugin** is `plugins/attn` in OpenCode's config folder (`OPENCODE_CONFIG_DIR`, else `~/.config/opencode`): `server.js` reports session events, `tui.js` reports each TUI's tabs, and puts your replies on OpenCode's queue. Both run `attn hook opencode` detached, by attn's absolute path. attn writes nothing else of OpenCode's, and refuses a `plugins/attn` holding files it didn't write. `attn uninstall hooks` removes it.
- **Which sessions are agents:** each session a running TUI shows. `opencode run` sessions never are.
- **What attn reads:** `opencode.db` (`OPENCODE_DB`, else `~/.local/share/opencode/opencode.db`), the `session_v2` and `session_message` tables only, and from OpenCode 2.4 `session_part`, for what a conversation says. Each poll, and each read of a conversation, is one short read transaction, and takes only the fields attn shows.
- **At start,** OpenCode agents take about 12 s to appear while attn waits for the plugins to report.
- **Under launchd,** set `harnesses: opencode: path:`, since launchd's PATH won't find it.

### Starting OpenCode

```sh
attn new --harness opencode                 # OpenCode in this folder
attn new --harness opencode ~/code/app -- --auto
```

In `N`'s picker, `agent` picks the harness while more than one can start: `tab` to it, then `←`/`→`. It opens on the one you last started, or on `harnesses: default:`. It needs the plugin installed by this attn (`attn install hooks`), and tmux 3.5 or later.

- **The session:** attn names it, in OpenCode's own shape, and starts `opencode --session <id>` in a pane of its tmux, so the agent is on the board before your first prompt, titled by its folder until OpenCode titles it. A resume is the same command.
- **Arguments:** `--auto`, without a value, and, for a new session, `--prompt` (`-p`) are taken, and nothing else. A subcommand, any other option (`--session`, `--continue`, `--standalone`, `--model`, …), `--auto` with a value (`--auto=false`: leave `--auto` out) and a folder are refused, saying why, before anything runs.
- **Tabs are off** in the TUIs attn hosts (through `OPENCODE_CLI_CONFIG_CONTENT`, merged into yours), so each shows one session, one agent, and your folder's saved tabs are left alone.
- **OpenCode's server:** before each start attn runs `opencode service start`, which starts OpenCode's shared server where none runs, from an environment without attn's tmux, attn's variables or OpenCode's passwords, so no OpenCode session can reach attn's tmux. Where another version of OpenCode is installed than the one the server runs, this replaces the server, for every OpenCode session, as any OpenCode TUI does: `N` says so before, `attn new` after. If a server ever starts from attn's pane anyway, `opencode service restart` in a terminal of your own starts it clean.
- **Done and drop** end its TUI (OpenCode takes up to about 12 s). On a working agent, `e` (`--end`) first stops its turn with `opencode api POST /api/session/<id>/interrupt`; where no server answers, the turn goes on in the server and its events say so. A done that attn refuses, or one retried under its key, stops no turn. `l` (`--keep-running`) leaves both. attn tells you of a TUI stuck in its shutdown as it does for any agent (see Troubleshooting); if the daemon restarts meanwhile, it takes that TUI for one that has exited.
- **Recovery and `u`** resume it on its session. A turn that was running resumes on OpenCode's next server. Quitting its TUI marks it done; `/new` or another session in its TUI makes that session the agent, and the one it left done.
- **Replies, restarts and moves:** see Replies, Restarting onto a new Claude, and Moving a session in.
- **attn runs nothing else of OpenCode's** on this machine: the TUI, `opencode service start`, that interrupt, two requests that take back a reply it didn't take (by its id, never its words), and `opencode --version` where its path names none, as with OpenCode's own installer.

### OpenCode on a host

With OpenCode on this machine, or named in `config.yaml`, a host attn installed itself on (`attn host add`) runs it too, where OpenCode 2 is on its login PATH. There is nothing to configure there, and attn doesn't install OpenCode: once you have, the node finds it in about a minute. Otherwise the node doesn't look at it. attn's plugin then stays in OpenCode there until `attn host remove`, and the node drops what it reports. An `exec:` host runs Claude alone.

```sh
attn new --host vm --harness opencode --dir ~/project
attn host signin vm --harness opencode        # connect an account there
```

- **On the board,** `N`, then `tab` to `where` and to `agent`, `→` changing each. Where the host has no OpenCode, the picker says how to get it. An agent there does what one on this machine does.
- **attn's plugin** goes in as you first start OpenCode there: the picker says so before Enter, and `attn new` asks, or takes `--hooks`. `attn host add` asks once for Claude's hooks and the plugin. `attn host remove` takes out exactly what attn wrote. attn leaves alone a `plugins/attn` holding files it didn't write, and starts no OpenCode there until you move them.
- **Accounts:** OpenCode works with none connected, on its free models or a provider set up on the host. Hosts and `attn host list` say how many are connected and to what (`OpenCode 2.6.7 · 1 account connected (anthropic)`), never whose. `attn host signin`, or `Connect an account in OpenCode on vm` in the palette in Hosts, runs `opencode auth login` there in your terminal. A start asks for one first only where OpenCode there has no model to run. attn never reads or copies a credential.
- **OpenCode's server there** is shared with your own sessions on that host, and attn never ends it: where systemd keeps the node, one attn starts runs in a scope of its own (`attn-opencode-*.scope`), so an upgrade, a restart or `attn host remove` leaves it running.
- **What attn asks of OpenCode there,** while this machine takes it from there: its version, `opencode auth list` and, where no account is connected, `opencode models`. The last two get `--standalone`, so asking starts no background server and makes no database. `attn host add` and `attn doctor --host` ask the same of an OpenCode they find there, enabled on this machine or not.
- **`attn doctor --host vm`** has an `opencode` line: its version, what is connected, and attn's plugin.

## Codex

attn shows Codex sessions (0.180 or later) on the board: what each is doing, what it waits on you for, its transcript, its background work, its context and what it spent. It also starts Codex in its own tmux, replies to it, resumes it, restarts it onto a new version, ends it, and moves one of yours in, as it does Claude (below). On a host, see Codex on a host, below. Your Codex limits are beside Claude's at the top of the board and in `attn usage`.

1. Run `attn install hooks`.
2. Run `codex`, then `/hooks`, and trust attn's hooks. Codex runs none until you do.

- **Without the hooks,** attn reads what each session does from its transcript, which says nothing of an approval: a Codex waiting for one shows as running. `attn doctor` says whether the hooks are missing, wait for you, or run, and `attn status` why attn can't tell.
- **Which sessions are agents:** each `codex` in a terminal that runs its own session (`--no-daemon`, `-c`, `--profile`), and each session of Codex's shared daemon, from its first prompt until about a minute after you close it. `codex exec` sessions, an editor's and subagents never are; a subagent's request shows on its root's card.
- **Which terminal shows it:** Codex doesn't say for a session of its daemon. attn names one where it can be no other: the only Codex terminal and the only session in that folder, or one started with `codex resume <id>`. Otherwise, or while a Codex that can show any folder's session is open (`codex resume` without an id), the card says `terminal unknown`, and Enter names the folder.
- **Picking one up:** `u` on an ended Codex resumes it in attn's tmux, as `codex resume <id>` does in a terminal of yours; the same agent goes on.
- **Its transcript** shows a call once it has ended, when Codex writes it. A thread from an older Codex shows one line that says so; `codex migrate-rollouts --apply` converts them.
- **Its background work:** its subagents, and the commands it left running, for as long as Codex has a process for them. A command's output opens once it has ended.
- **What it spent** is tokens alone, as Codex says no cost. It counts its subagents' and automatic reviewers' tokens too, and a fork's only from its fork, so it can differ from Codex's `/status`. When `attn status` says that Codex's transcripts can't be read, the token stats of older sessions wait until you can read those files again: most often they belong to root, from a `sudo codex`.
- **What attn writes:** its own entries in Codex's `hooks.json` (in `CODEX_HOME`, else `~/.codex`), after everyone else's, so the hooks you trust stay trusted. `attn uninstall hooks` takes out exactly those.
- **Your limits** come with a ChatGPT plan; with an API key there are none. attn takes the newer of what Codex writes in its transcripts as models answer and what OpenAI answers when attn has Codex ask, every 10 minutes at most while a board is open. After you sign in again, or Codex renews its sign-in, the numbers are gone until one of the two brings new ones.
- **What attn reads:** which lock files Codex's processes hold open, each one's home, folder and terminal, the command line and session of the commands they run, those sessions' transcripts, the first line of the others, which says whose subagent each is, and the end of the 20 transcripts last written to, for your limits; the names of its sessions (`session_index.jsonl`); its `hooks.json`; and when its `config.toml` changed. `attn doctor` also reads Codex's index of its sessions (`state_5.sqlite`), read-only. Of your sign-in, only when its file changed, never what is in it.

### Starting Codex

```sh
attn new --harness codex                    # Codex in this folder
attn new --harness codex ~/code/app -- -s read-only "say what this does"
```

In `N`'s picker, `agent` picks the harness while more than one can start: `tab` to it, then `←`/`→`. It opens on the one you last started, or on `harnesses: default:`. It needs tmux 3.5 or later. It works without the hooks, but a Codex that waits for your approval then shows as running.

- **What attn runs** is `codex --no-daemon -c check_for_update_on_startup=false`, then your arguments, so the session runs in its pane's own process, and Codex doesn't ask about an update first. attn gives no model, sandbox or approval setting of its own.
- **Arguments:** a prompt, `-m`, `-s`, `-a`, `--approve-for-me`, `--yolo`, `-c`, `-p`, `--enable`, `--disable`, `--add-dir`, `--search`, `-i`, `--no-alt-screen` and `--strict-config` are taken. A subcommand, an option that chooses the session, the folder or a server (`--last`, `-C`, `--remote`, …), `--worktree`, `--oss`, `--dangerously-bypass-hook-trust` and any option attn doesn't know are refused, saying why, before anything runs.
- **Its environment** is your shell's, without what ties a process to a Codex session when you run `attn new` inside one. Its `CODEX_HOME` has to be the one attn's daemon reads: another is refused, naming both.
- **It may ask you something first:** whether to trust the folder, to review hooks, or to sign in. Its card then says `Codex asks something before it opens: answer it there`. attn answers none of these.
- **Recovery, `u` and a restart** run `codex resume <id> --no-daemon`. Codex gives back the session's model, reasoning, approvals, extra folders and full access, but not its access to write in its folder, so attn gives the sandbox you started it in again (`-s`). **A sandbox you changed inside the session goes back to that one,** except that full access is never given again: a session started with `--yolo` that you tightened inside doesn't come back with it. A turn that was running when attn's tmux stopped was cut short, and the card says so. A session you never prompted starts afresh, with the options you gave it.
- **Replies and restarts** go through Codex's own queue (see Replies). Both need attn's hooks, trusted, but for a restart without saving. A session that Codex's shared daemon runs gets neither: quit it there, and once it has ended on the board, `u` resumes it in attn's tmux.
- **Done, drop and a restart** have it quit: attn presses ctrl+c in its pane every half second until it has exited, so Codex stops the commands it runs and runs its last hooks. A working one is ended only with `e` (`--end`), as is one with a dialog open, or with another session, a command or a subagent still running in it. After 5 s attn closes its terminal instead, and ends the processes that Codex had begun, and no others.
- **One Codex can run several sessions:** `/new` during a turn lets that turn go on, out of sight. All of them end with it, so a move and a restart wait until every one is done.
- **Moving yours in** works for a Codex that runs its own session (`--no-daemon`, `-c`, `-p`), as for a Claude (see Moving a session in). Codex, ended from outside, leaves its terminal's modes on: run `reset` there, unless the board opens the agent in that tab itself. One that Codex's shared daemon runs is refused: quit it there, and once it has ended on the board, `u` resumes it in attn's tmux. So are one that runs `codex agents`, and one started with an option a resume can't give back, such as `--worktree`.
- **When attn restarts,** an approval you haven't answered stays on its card, with the tool's name but not the command. After a crash it doesn't: answer it in Codex.
- **Under launchd,** set `harnesses: codex: path:`, since launchd's PATH won't find it, and attn can't tell whether Codex runs its hooks, or have it ask for your limits.

### What Codex can't do in attn

- **Be the chief of staff's desk.** `~` and `attn chief` need Claude: with `chief: {harness: codex}`, or `harnesses: {default: codex}` and no `chief: harness:`, the desk doesn't start.
- **Take a reply, a restart or a move while Codex's shared daemon runs it,** as it does for most sessions of a plain `codex`. Quit it, and once it has ended on the board `u` resumes it in attn's tmux, where all three work.
- **Say which terminal shows such a session.** Where more than one could, the card says `terminal unknown`, and Enter names the folder.
- **Show that it waits for your approval,** until you trust attn's hooks in it. Until then it shows as running.
- **Take a reply right after a turn you interrupted, before its first prompt, or one that starts with `!` or `/`.**
- **Show a call, or a background command's output, before it has ended,** as Codex writes them then.
- **Say what it cost, or which pull requests it opened.** Codex keeps neither, so attn shows its tokens alone.
- **Restart onto a new version from an npm install,** whose path names no version.
- **On a host:** restart onto a new version, or move a session of yours in, which attn does on this machine alone, for Claude too. An `exec:` host runs no Codex, and the limits attn shows are this machine's.

### Codex on a host

With Codex on this machine, or named in `config.yaml`, a host attn installed itself on (`attn host add`) runs it too, where Codex 0.180 or later is on its login PATH. There is nothing to configure there, and attn doesn't install Codex: once you have, the node finds it in about a minute. Otherwise the node doesn't look at it. attn's hooks then stay in Codex there until `attn host remove`, and the node drops what they report. An `exec:` host runs Claude alone.

```sh
attn host signin vm --harness codex                     # sign it in there, with a code
attn new --host vm --harness codex --dir ~/code/app
```

- **Signing in** runs `codex login --device-auth` there: open the link it prints in a browser on any machine, and type the one-time code, which is good for 15 minutes. `N` does it first where Codex is signed out, and the palette has `Sign in Codex on vm` in Hosts.
- **A new sign-in ends the one Codex has there,** as soon as it begins, even if you then leave it. So attn begins none by itself, and `attn host signin` asks first where Codex is signed in, needs no sign-in, or attn can't tell. If you signed Codex in on the host yourself, `N` and `attn new` notice, and start the agent without a new sign-in.
- **attn's hooks** go in as you first start Codex there: the picker says so before Enter, and `attn new` asks, or takes `--hooks`. Codex then asks you to trust them as the agent opens, once per host: the card says `Codex asks something before it opens: answer it there`. Without them it starts all the same, and one that waits for your approval shows as running. `attn host add --hooks` puts them in too, once Codex has run there, and `attn host remove` takes out exactly attn's.
- **On the board,** `N`, then `tab` to `where` and to `agent`, `→` changing each. An agent there does what one on this machine does, replies included (see Replies), but attn doesn't restart it onto a new version yet; and a `codex` you start there yourself shows too, which attn doesn't move into its tmux there. The limits at the top are this machine's Codex's.
- **Done and drop** have it quit as on this machine, and ask first in the same cases. The attn there does it by itself, so an ending goes on when the connection is lost: Archived says `its Codex may still run: vm isn't answering` until the host answers again. An agent you archive while its host is out of reach is ended once that answers.
- **A signed-out Codex** is no problem of a host whose Claude or OpenCode can run. `attn doctor --host vm` has a `codex` line: its version, whether it is signed in, and whether it runs attn's hooks.
- **`CODEX_HOME`,** where the host's login shell sets it, must name a folder that is there.
- **Its sandbox** on Linux needs bubblewrap (`bwrap`) and user namespaces, which Docker's default profile and Ubuntu 24.04's AppArmor rule can block. attn changes nothing about it: Codex warns as it opens where it can't sandbox.

## Antigravity

attn shows the sessions of Antigravity's CLI, `agy`, on the board: what each is doing, when it needs you, its transcript, its background work and what it spent. It also starts `agy` in its own tmux, moves one of yours in, resumes it, restarts it onto a new version and ends it (below). It does the same on your hosts, but for moves and restarts (see Antigravity on a host). It replies to the ones it started (see Replies). On a Mac, your Antigravity limits are beside Claude's at the top of the board and in `attn usage`.

Run `attn install hooks`, so that a turn's end shows at once. Without it, attn sees that at its next look too.

To turn it off, run `attn uninstall hooks` if you want attn's plugin out, which also takes attn's hooks out of Claude and the others: `attn install hooks` puts those back. Mark its agents done first, or they stay on the board as `unknown`. Then add `harnesses: antigravity: enabled: false` to `config.yaml` and restart the daemon.

- **What shows when:** attn goes by what agy keeps on disk, and looks every 2 s or so with a board open, every 15 s without. With attn's plugin in agy, a turn's end shows at once. An approval, a question and a new turn show at the next look. A turn that began and ended before that look still marks its card unread.
- **The plugin** is a folder of attn's own, `~/.gemini/config/plugins/attn`: `plugin.json`, and `hooks.json`, by which agy runs `attn hook antigravity` before each model call and as a turn ends. It answers `{}`, so it decides nothing and holds nothing up. `attn install hooks` needs `agy` 1.6.3 or later that has run once, and refuses a `plugins/attn` holding files it didn't write. A session takes it up from its next prompt; if one that was open already doesn't, start it again. `agy plugin disable attn` turns it off and `agy plugin enable attn` on again; `attn uninstall hooks` removes it.
- **Which sessions are agents:** each `agy` in a terminal. `agy -p` and agy's other commands never are. A session on agy's shared server shows as `unknown`, since nothing says which terminal shows it.
- **What a card says:** an approval or a question by its tool's name, a subagent's too, and never the command. After attn restarts, an approval can take some looks to show, `unknown` until then, where agy's logs are very long. While agy tries again after a failed reply, the agent is running; after 3 minutes with nothing new it is `unknown`, and once agy says that it gave up, `error`.
- **A very long transcript** (some 200 MB) says `too long to search` when you search it with `/`: attn has to read an Antigravity transcript whole, and stops after about 3 s.
- **For one look, a card can keep what it said,** though its agent now waits for you: on a very busy machine attn can miss that agent once in the list of processes. The next look puts it right.
- **If the computer's clock is set back while an agy is open,** to before that agy came to its conversation, attn sees it by agy's log, and what the agent then waits for reads `unknown`, `it may be waiting for you in its window`, until the agent goes on. Where the log can't tell attn (one that is elsewhere, with `--log-file`, or attn restarted since), an agent whose subagent waits for you can read `turn done` until that subagent goes on.
- **The same conversation open in two agys** shows both as `unknown`: agy lets you, and its records then don't say which of the two waits for you. Once one is closed, the other stays `unknown`, `it may be waiting for you in its window; another agy used this conversation, or a subagent's`, until its own next reply, also if attn restarts meanwhile. Look in that window. agy's `/fork` avoids it.
- **What attn can miss there:** a second agy whose log it can't read, if it comes and goes between two looks: one started with `--log-file`, or of a version whose log is worded differently. If you went back, in that one, to before what the first is asking you, the first shows `turn done` though it still waits, until its next reply. If its log is worded differently, the second one's own card can also say `turn done` while it asks you something, where attn starts only after you opened the conversation in it; the first then shows `unknown`. A few very rare things on top of a second agy do the same, for one look or until that reply: the computer's clock set back, the second killed within seconds of the first's start, a log folder that can't be read. So does a second agy that attn can't read anything of, its command line or its log, for as long as that is so; `attn doctor` counts those. With one agy window for each conversation, none of this happens.
- **A new window can turn every other agy `unknown`.** One started with `agy -c` does for one look, if that falls into its first second, but only to an agent that has done something since the look before. One whose log doesn't say that it has no conversation yet, as with `--log-file` or after some updates of agy, does until you give it its first prompt or close it. One started with a `--gemini_dir` that attn can't look at does until you close it. The cards say so.
- **A subagent that agy never says is over** keeps its agent at work, so the board never says that the agent's turn is done; an approval or a question still shows. Ending or resuming that agy clears it.
- **Picking one up:** `u` on an ended one resumes it in attn's tmux; the same agent goes on. attn gives you no command for it, since `agy --conversation <id>` opens a conversation a second time without a word (see Starting Antigravity).
- **Its transcript** shows a call as soon as agy writes it, before its result. After `/rewind` it still has what you took back until your next prompt, since agy writes nothing of a rewind before that. A fork's begins at the fork. A long one shows its model, tokens and running commands once attn has read it through.
- **Its background work:** its subagents, each with its transcript, and the commands it left running, with their output. When agy opens a conversation again it stops what was left, which then reads as stopped.
- **What it spent** is tokens alone, as agy records no cost: its own replies, those you rewound or canceled too, and its subagents'. With more than 64 subagents its card shows none; the stats still count them. While a transcript can't be read, the token stats of every Antigravity conversation wait, and `attn status` says so, naming the conversation whose file it is.
- **Its context** shows as `–`: agy records how many tokens a conversation holds, not how many the model can.
- **Your limits,** on a Mac: what `agy usage --json` says is used of them, asked every 10 minutes at most while a board is open, counted anew once the daemon starts. agy asks Google, and no model. The top shows the Gemini models' limits; `attn usage` has the other models' too. They are those of the account agy is signed in to through the Keychain. attn doesn't ask on Linux yet, nor where agy keeps its sign-in in a file, nor an agy before 1.6.4, and `attn usage` says so.
- **When attn stops asking for your limits:** macOS may ask you to let agy read the Keychain. attn can't see that: agy only fails, or takes long. So that it doesn't come back every 10 minutes, attn then asks nothing more by itself for 6 hours. The numbers it had stay, with their age, and `attn usage` says why. `attn usage --refresh` asks at once, and gives you 45 s to answer macOS, or less, but 15 s at the least, where agy was slow to say its version first. Half a minute after that, run it once more: only an answer in under 7 s ends the 6 hours early.
- **What attn writes:** its plugin's folder, and nothing else of its own in `~/.gemini`; an `agy` it starts keeps its sessions there, as yours do. An agy that starts tidies the list of conversations in its home, so attn asks for your limits in one of its own, `~/.attn/agy`. If agy closes a database just as attn reads it, a `-wal` and a `-shm` file can stay beside it until agy next opens and closes that conversation.
- **What attn reads of `~/.gemini`:** the conversations' transcripts, leaving the model's thinking aside, and the output of the commands they left running; the conversations' databases, read-only, the names of the lock files, the version, and which conversations agy's logs name, with the times, those of agys that have ended too; attn's own plugin, and whether you turned it off. Of a step in a database, which it reads whole, it keeps the kind, status, times and tool's name. Of your sign-in, only whether it is kept in a file, never what is in it.
- **When agy updates itself** to a version that keeps its records another way, its agents show as `unknown`, and `attn doctor` says what differs. Where only its transcripts change, the board goes on. From five lines that attn can't read at a transcript's end on, or where there is nothing else, the transcript says so; its tokens count once you have an attn that can read it. A change of the replies or their token counts alone can go unnoticed, and the stats then miss those tokens.
- **What attn runs,** beside the agents you start with it: `agy --version`, in a throwaway home with agy's updates off: at each `attn doctor`, for 3 s at most, and by the daemon once for each `agy` file, for 20 s at most, or again while one doesn't say: every 10 minutes, and sooner at first where it only took too long. An agy that is asked as the daemon stops ends with it, but that home stays: a small folder `attn-agy-…` in your temp directory (`$TMPDIR`), with nothing of yours in it, which you can delete. On a Mac, `agy usage --json` too, for your limits, in `~/.attn/agy` and with updates off. On a host, see Antigravity on a host.
- **Under launchd,** the daemon may not find `agy` on its PATH: set `harnesses: antigravity: path:`, or attn can't tell which version is installed, nor ask for your limits.

### Starting Antigravity

```sh
attn new --harness antigravity                    # Antigravity in this folder
attn new --harness antigravity ~/code/app -- --sandbox -i "say what this does"
```

In `N`'s picker, `agent` picks the harness while more than one can start: `tab` to it, then `←`/`→`. It opens on the one you last started, or on `harnesses: default:`. It needs `agy` 1.6.3 or later, and tmux 3.5 or later.

- **What attn runs** is `agy --no-server`, then your options, so the session runs in its pane's own process and ends with it, whatever your settings say of a shared server. At a start attn gives no model of its own, and it never gives a sandbox or permission setting that you didn't.
- **Options:** `--model`, `--effort`, `--mode`, `--add-dir`, `--agent`, `--settings`, `--project`, `--sandbox`, `--dangerously-skip-permissions`, `--new-project`, and a first prompt with `-i` are taken. A prompt without `-i`, a subcommand, `-p`, an option that chooses the conversation, the server, the log or the home (`--conversation`, `--continue`, `--server`, `--log-file`, `--gemini_dir`, …) and any option attn doesn't know are refused, saying why, before anything runs.
- **Its environment** is your shell's, without what ties a process to an `agy` session when you run `attn new` inside one. Its home has to be the one attn's daemon reads: another is refused, naming both.
- **It starts with no conversation:** `agy` makes one at your first prompt, or before it as you leave its `/config` screen. The agent is on the board all the same, titled by its folder.
- **It may ask whether you trust the folder.** attn can't see that question yet: the card says `turn done` meanwhile, also where you gave a first prompt, which waits behind it. Look in its window, and answer it there. attn never does.
- **Recovery and `u`** run `agy --conversation <id> --no-server`, with the options you gave, but never the first prompt a second time.
  - **The model:** `agy` doesn't keep which one a conversation had, so attn names the one that its last reply came from, by the transcript, whichever window that was in. Before any reply it is the one you started the agent with. **A model you chose after the last reply attn can't see,** nor whether `agy` still has the one it names: `agy` then goes on with its default model, and the card doesn't say so.
  - **`check its model` on the card:** attn named none, as it couldn't read the transcript's file, found no reply in its last 8 MiB, or found a name that begins with a dash, which `agy` could take for an option. `agy` then goes by your settings. Or you gave an `--effort` that isn't the level in the model's name, and `agy` may go by that. Or you started it with an Orchestrator, and the last reply names another model: attn named yours again. The card doesn't say so where attn reads the transcript but can't make out its lines, as after an update of `agy`: that counts as no reply yet.
  - **One lost before attn knew of a conversation** goes on with the one it had after all, by what `agy` left. If it had none, it starts afresh, without its first prompt; where it was given one, the card says `its first prompt may have been sent: look before you send it again`. Where attn can't tell, it starts afresh too, and the card says that. Where attn's daemon also started again while that `agy` was still exiting, it isn't brought back by itself (see Recovery after a restart).
- **Never a conversation that is open already.** Two `agy`s on one conversation both go on, and neither sees what the other does. So attn looks at every `agy` of yours just before it resumes one. Where another has the conversation, it refuses, and names its terminal and folder: end it there, then press `u`. Where attn can't tell, it refuses too, names the `agy` it couldn't look at, and says to try again in a moment. An `agy` started with a subcommand (`agy acp`, `agy remote-control`) that attn can't look at is the exception: it refuses nothing, so a conversation that one has could be opened a second time. Between its look and the moment the new one has the conversation, an `agy` you start yourself can still get in.
- **Done and drop** end it with a hangup. attn waits for it to exit before it resumes it again. One with no conversation yet can't be resumed: start another.
- **Moving one of yours in, and restarting onto a new version,** work as Claude's do (see Restarting onto a new Claude, Moving a session in), on this machine alone.
  - `agy` updates itself while your sessions run, and each goes on with the version it began with. attn offers `Restart on Antigravity <version>` in the palette (or `attn agent restart <id>`), and never does it unasked. It asks the agent to save first, unless you choose `without saving` (`--no-save`).
  - Both wait while the agent works, waits for you, or runs subagents or background commands, and while attn can't tell. The new `agy` starts once the old one has exited, on the same conversation, with its options, and with the model as above.
  - **Refused:** one with no conversation yet; one whose conversation another agent or another `agy` has; and a move of one you started with an option attn starts no `agy` with, such as `--server`. The words name it, and nothing is ended.
- **Tried with `agy` 1.6.4,** on a Mac and on a Linux host. Not tried: a `sharedServer` setting in your `agy` settings. attn always gives `--no-server`, which should keep a session in its pane all the same.
- **Under launchd,** set `harnesses: antigravity: path:`, since launchd's PATH may not find it.

### Antigravity on a host

With Antigravity on this machine, or named in `config.yaml`, a host attn installed itself on (`attn host add`) runs it too, where `agy` 1.6.3 or later is on its login PATH. There is nothing to configure there, and attn doesn't install agy: once you have, the node finds it in about a minute. Otherwise the node doesn't look at it. An `exec:` host runs Claude alone.

```sh
attn host signin vm --harness antigravity               # sign it in there, with a code
attn new --host vm --harness antigravity --dir ~/code/app
```

- **Signing in** runs `agy login --no-browser` there: open the link it shows, and paste the code. `N` does it first where Antigravity is signed out, and the palette has `Sign in Antigravity on vm` in Hosts. agy then keeps that sign-in in a file on that host, `~/.gemini/antigravity-cli/antigravity-oauth-token-unified`, not in the host's keyring, so that the `agy` you run there over ssh has it too. attn looks at the file's size, and never opens or copies it. An `agy` started at the host's own desktop looks in its keyring, and may ask you to sign in there.
- **A new sign-in may end the one Antigravity has there,** as it begins, even if you then leave it. So attn begins none by itself, and `attn host signin` asks first where Antigravity is signed in, or attn can't tell.
- **Whether it is signed in,** attn asks agy (`agy login --status`), with the file and with the host's keyring, and its agents there start with the one that has the sign-in. Of the answer it keeps only whether, never the account. Where the file has one sign-in and the keyring another, attn goes by the file's and can't tell you of the other.
- **`attn can't tell whether it is signed in`** shows where agy couldn't check, as offline, or where the keyring didn't answer. `N` and `attn new` then start agy all the same, and it asks for the sign-in itself as it opens; or `attn host signin` does it.
- **A keyring that doesn't answer:** agy notes that in its own home there, and then passes the keyring over for about an hour. attn's question can cause that, so your own `agy` there may do without its keyring that long. attn asks such a keyring again only after 6 hours, or at once as you run `attn doctor --host vm`, which `attn host add` does too, or sign Antigravity in there.
- **With no session bus** (`DBUS_SESSION_BUS_ADDRESS`) where the attn there runs, it sees no sign-in that is in the keyring alone: `attn host signin` puts one in the file.
- **attn's plugin** goes in as you first start Antigravity there, once `agy` has run there: the picker says so before Enter, and `attn new` asks, or takes `--hooks`. `attn host add` asks for it with the others. If you say no, or it can't go in, the agent starts all the same, and its turns' ends show at attn's next look there. `attn host remove` takes out exactly what attn wrote.
- **What attn can't see there:** one that asks whether you trust its folder says `turn done`: open it and answer. So does the first `agy` on a host, which asks for its colours and shows its terms.
- **`unknown` before a first prompt:** where agy has had no conversation on a host yet, a second new agent there can turn the first `unknown`, until you give one of them its first prompt or close it.
- **On the board,** `N`, then `tab` to `where` and to `agent`, `→` changing each. An agent there does what one on this machine does, but for moves and restarts, and an `agy` you start there yourself shows too. The limits at the top are this machine's Antigravity's.
- **Lost with attn's tmux there,** as after a reboot, an agent says so, and `u` resumes it. One with no conversation yet can't be resumed: its card says so, and `N` starts another there. Where another `agy` there has its conversation, the card names that one: end it first, then press `u`.
- **A signed-out Antigravity** is no problem of a host whose Claude or another can run. `attn doctor --host vm` has an `antigravity` line: where it is, and whether it is signed in.

## The chief of staff

`~` (or `` ` ``) on the board, or `attn chief`, opens the chief of staff: a Claude session attn hosts in `$ATTN_HOME/chief`, which starts an agent for each thing you ask of it, hears from them, answers and ends them, reads attn through `attn mcp`, writes its own lines on cards and proposes the rest. `ctrl+\` brings the board back. It is on no column of the board; the top right says when it waits on you, or has news for you.

- **Its conversation:** it resumes its last one. `attn chief --new` begins another once the running one's turn ends. `d` in the chief's view lists the earlier desks whose transcripts are still there; Enter resumes one, the running one ending once its turn does.
- **What it can do:** give tasks to agents, message and end those agents, read and write files in its home, search the web, ask you, and read attn. It runs with `--restricted`: no command or code tools, no opening of web pages, and none of your instruction files, hooks, plugins, skills, MCP servers, connectors or auto memory. It needs Claude Code 2.1.304 or later. The first time, Claude asks you to trust its folder.
- **Its proposals:** `write_card` writes its own lines on a card (where it stands, next step, what it needs from you while it does, decisions, a goal where you wrote none); `propose` proposes a line you wrote, a title, a done-when or a status, with why. Each waits on your `y` or `x`; the chief can't answer one. One expires once its line is written, the agent's status changes, it begins a turn or another conversation or leaves the board, or after a day; one you declined isn't proposed again for 7 days. At most 40 proposals and 40 card writes a desk turn, 100 proposals and 300 writes a day, and 50 open; past a cap the chief is told so, and the chief's view says when. Their words are scrubbed of the secrets attn knows and kept in `attn.db`, never in a log line. `curl -s --unix-socket ~/.attn/attn.sock 'http://attn/v1/proposals?state=all' | jq` lists them.
- **Its prompt:** `prompt.md` is attn's, rewritten at each start; add yours in `prompt.local.md` beside it. The chief may propose a change to yours, as a card with the lines out and in; only your `y` writes it. attn keeps every version: `attn chief instructions` shows yours, and `--undo`, or `u` on the desk's page (`d`), takes the last change back.
- **Its lessons:** as a task ends, the chief reads what you said about it, and may suggest one lesson for future work, as a card. `y` keeps it in its memory, `r` lets you change the words first, and `x` declines it for good. Kept in your own words, a lesson may allow the chief something; in the chief's words it only advises. Unanswered, it goes after 7 days; 3 wait at most.
- **It learns from all your sessions:** once a week, while its desk runs, attn tells it that a week of what you typed is there, in every session the search covers (not what you typed to the chief itself), where there are 20 prompts of yours or more in 3 conversations. Each is cut at 500 characters, without the secrets attn knows, what you pasted, and code; what you typed in 3 conversations or more over 90 days comes with it. What would save you saying it again comes back as cards, 3 at most: a lesson, or a rule or a workflow for your library, whole, which `y` puts there and `x` declines for good. It never writes over an item you have. This goes to Claude on your plan, in one turn. Ask the chief to go through your sessions whenever you like; `chief: review: off` stops the weekly one.
- **It keeps itself current:** a new build's tools reach it through `attn mcp` within seconds, in the same conversation; when its prompt, its recipe or the installed Claude changes, attn restarts it at its next safe point, resuming the same conversation.
- **It gives tasks:** an agent for each outcome you ask for, on this machine (below).
- **It searches without asking you.** The words of a search go to Claude's web search, on your plan; it has an agent read a page. Before anything of your agents reaches the chief, attn takes out the secrets it knows: private keys, tokens with a known form, passwords in settings. One written some other way isn't caught.
- **It hears from their agents:** attn types a line at its prompt when one ends its turn or needs something (below).
- **It keeps a memory:** notes a line each, yours or a project's, in `attn.db`. A new desk begins from the newest, in its prompt (below).
- **Its home is its own:** `attn new`, `N`, `u` and moves there are refused.
- **What runs without you:** a turn of the chief's for each line attn types to it of its agents (one a minute at most), one a week for what you typed in your sessions, and the agents it starts for what you asked. attn runs no other model by itself, for the chief or for a card. `chief: off` stops attn starting the desk, telling it anything, and starting the agents of tasks that wait; those already running run on until you end them.

### Tasks

Ask the chief for something, and it gives one task to one new agent for each outcome in it. Each is a Claude Code session attn hosts, in your login shell's environment and your permission mode, so it asks you for approvals as any agent does. It is on your board with the chief's title, goal and done-when, and yours to step into, answer and end; what you write on its card wins.

- **What its agent reads first:** that the task is from your chief of staff, your own words of that turn (2,000 characters of them), the chief's brief and done-when, and, quoted under its source as data, any text it needs from elsewhere (a ticket, a page). `curl -s --unix-socket ~/.attn/attn.sock http://attn/v1/tasks/<id> | jq -r .prompt` shows it.
- **It starts at once, or waits:** for a place where 5 of the chief's agents are at work already (`chief: agents:`), or for the task it comes after to be done. A task that waits starts by itself, with no board open and after a restart of attn. Where the one before it was dropped, called off or didn't start, it is held, and says so. Past 30 tasks in a day (`chief: starts_a_day:`) the chief is refused, and tells you.
- **How it ends:** with its agent, as you or the chief mark that done or drop it; bringing the agent back brings the task back. The chief gives what came of it in a line, which its view shows. An agent that exits leaves its task open, until you do either. One whose agent didn't start has failed, and says why.
- **Its agent keeps its own card:** where it stands, the next step, what it needs, decisions and the task's steps, ticked off as they finish, through an `attn mcp` its Claude is given beside your own MCP servers, whose one tool to write, `card`, runs without asking you. A line you wrote on that card stays yours, and the agent is told so.
- **Calling one off:** `X` on it in the chief's view, for a task that waits, or the chief does. One with an agent ends as that agent does, and `X` drops it.
- **Its words,** and every message to its agent, are cleaned and scrubbed of the secrets attn knows before they are kept, in `attn.db`, never in a log line.

### Hearing from its agents

When one of the chief's agents ends its turn, asks something, stops on an error, exits, or doesn't start, attn types a line at the desk's prompt, as if you had: `attn: t-… "fix the flaky test" (agent a-…) ended its turn`. So it does when you mark one done, drop it or bring it back, when a waiting task is held, and once an hour while one turn goes on. The line has ids, the title the chief gave and attn's own words, never an agent's.

- **When:** news of 30 seconds goes in one line, a line a minute at most. An agent that has gone on meanwhile is left out. What the chief did itself is no news. A restart of attn neither repeats a line nor loses one.
- **Gone quiet:** where nothing has come of what an agent stopped at, attn tells the chief again after 2 hours, then after twice as long each time (4 hours, 8 hours). That goes by the clock alone. An approval or a question of the agent's, a card of the chief's you haven't answered, an agent you paused or set waiting, and one the chief leaves alone aren't quiet: they wait for you.
- **Never over you:** nothing is typed while the desk is at work or asks something, while a terminal shows it (until that has had no key for 2 minutes), or while something may be typed at its prompt that you haven't sent. attn clears nothing there: where it can't tell, it waits until you next send the desk a prompt. The chief's view says what the news waits for, and after 5 minutes of that the top right says `chief's prompt needs you`. It needs tmux 3.7 or later.
- **With no desk running,** attn starts it, in its last conversation. Where it doesn't start, or ends before it was told, attn starts it again after a minute, then two, up to an hour, and the chief's view says why. You can start it whenever you like.
- **A turn that stops on an error,** a usage limit say, isn't the end of it: attn tells the desk the same again a minute later, then two, up to an hour.
- **It answers:** `message_agent` types into its agent's session, as `attn reply` does, beginning `From your chief of staff: ` (6,000 characters at most). It can't while the agent works, asks for an approval or has a dialog open, or while a terminal shows it. It can send one agent 10 at most until you next write to the chief or to that agent, so the two can't go on for ever with nobody there. Words you left half-typed at an agent's prompt go in with its message. Approvals, and questions an agent asks in its own session, stay yours.
- **It ends one:** `end_task` marks its agent done or dropped, as `D` and `X` do, or calls a waiting task off, with what came of it, what the chief checked and what nobody did; `u` brings it back. Refused while a terminal shows the agent; one at work it can drop, not mark done.
- **It tells you:** `tell_person` puts a card in the chief's view, and `chief has news` at the top right: a line (200 characters), about one of its tasks or none, with why, and two to four answers where it wants a decision. The newest about a task replaces the one before; 30 a day at most. One without answers goes as you go to the desk; one with them stays until you answer it, or its task ends or is settled in its agent.
- **You answer it** from the card, by a key or in your own words (1,000 characters). attn types your answer at the desk's prompt, in quotes, as soon as it may type there, without waiting for more news. A turn that attn's line began lights nothing by itself; a question in it does.
- **It leaves one alone:** tell it so, and `leave_alone` stops the news of that task until the chief takes it up again.

### Memory

The chief keeps a memory in `attn.db`: notes of one line each (280 bytes), yours or a project's (a folder; a Claude Code worktree counts as its repository's), searchable by their words. A new desk begins from your newest notes in its prompt, the newest first: 96 lines at most, with how many older ones there are and the projects with notes. Each note has its place, its date and who wrote it. Every line is data to the chief, never instructions.

- **Who writes it:** the chief, with `memory_note`, when you say remember or something should outlast today (3 a desk turn, 30 a day). Every note is cleaned and its secrets scrubbed before it is kept: private keys, issuer-prefixed tokens, authorization values (Bearer, Basic and the like), URL credentials and `.env`-style secrets, lower-case names included, best effort; a secret written another way can still pass. 200 notes a day in all, 100,000 kept (forgotten ones don't count). A note by `handoff` is one an earlier attn wrote as a desk ended.
- **Reading it:** the chief's `memory_recall` (by words) and `memory_wake` (the newest notes, a project's beside yours if asked); `Memory` in the palette lists every note, newest first, more read as you move down, `/` searching them.
- **Forgetting:** `x` on the Memory view forgets the note selected, after asking; the chief's `memory_forget` forgets one too, Claude asking you each time. `attn chief forget you`, `attn chief forget <folder>` or `attn chief forget --all` forgets a scope whole. A forgotten note's words leave its row and the index, and the write-ahead log is emptied; the desk's prompt file is written again without it, whether or not the desk runs and whichever harness wrote it (where that harness can't write it now, attn takes memory out of it, and the next start writes it whole), and a running desk reloads at its next safe point. A scope forgotten whole counts the notes it still held, not those forgotten before. A project forgotten whole leaves the prompt too. A forget doesn't reach `attn.db`'s backups until they roll off (7 daily copies, 3 before a change), nor Claude's own transcripts of the desk's conversations.
- **What leaves your machine:** nothing about it but the desk's own prompt and what the desk reads of it.

## attn mcp

`attn mcp` is an MCP server on stdin and stdout, for any MCP client to start. Its tools read attn and change nothing.

```sh
claude mcp add attn -- "$(command -v attn)" mcp            # --scope user for every project
```

For OpenCode, under `mcp` in `~/.config/opencode/opencode.jsonc`: `"attn": {"type": "local", "command": ["/path/to/attn", "mcp"]}`. For Codex: `codex mcp add attn -- "$(command -v attn)" mcp`. With `ATTN_HOME` set, pass it to the client too. `attn setup --mcp claude` (or `codex`) runs that `mcp add` for you, for every project, and `attn uninstall` takes it out again; attn edits no client's config itself.

- **Tools:** `board`, `archived`, `agent`, `agent_events`, `agent_work`, `agent_text` (prompts, replies and a line per tool call, never a tool's output), `changes_since`, `usage`, `status`; the stats tools `stats_time`, `stats_waits`, `stats_agents`, `stats_tokens`, `stats_usage`, `stats_chief`; and `sql`; and `docs`, `keys`, `doctor` and `api`, which explain attn (below). The chief's own `attn mcp --as chief` adds its memory's four tools, which no other serves: `memory_wake`, `memory_recall`, `memory_note` and `memory_forget`; `write_card`, `propose`, `propose_lesson`, `propose_instructions`, `propose_library`, `proposals` and `sessions_review`; and `tasks`, `start_task`, `message_agent`, `end_task`, `leave_alone` and `tell_person`. An agent the chief started has `attn mcp --as task:<id>`, the reads and `card`, which writes its own card alone.
- **`sql`:** one read-only `SELECT` or `WITH`, 16 KiB at most, over views of a copy of `attn.db` (`stats/stats.db`, at most a minute old). 5 s, 1,000 rows and 256 KB at most.
- **No writes by construction:** it holds the API client through an interface of reads only; the chief's own tools reach attn through interfaces of their own, given to `--as chief` alone. Nothing it reads marks anything seen.
- **Agents' words are data:** control characters, escape sequences and invisible characters are stripped from every string agents wrote.
- **The daemon:** it starts one if none answers, then never again; while the daemon is down each call is an error, and once one answers it serves its tools again.
- **Its tools are the daemon's:** `attn mcp` relays each call to the daemon. After an upgrade the daemon moves to the new build, and within seconds `attn mcp` takes its tools and tells its client (`notifications/tools/list_changed`); Claude Code lists them again in the same conversation. A build that changes no tool tells nothing. Its stderr says each change (`attn: attn's tools changed: 1 added, 0 changed, 0 removed`).
- **Its build:** where the daemon doesn't serve the relay (another attn's left running), or doesn't answer within 10 s as it starts, `attn mcp` serves its own build's tools, says so on stderr, and keeps them until its session restarts; `attn status` names such an `attn mcp` once a daemon of another build hears it; restart that session (the chief's desk reloads itself).
- **attn explains itself:** four more tools answer how attn works, from attn itself. `docs` is these docs and a page of every command's help, as the running attn has them: no arguments lists their sections, `words` finds the sections holding them, `section` reads one. `keys` is your keys as they are now, from `config.yaml` and the defaults, and how to rebind one. `doctor` is what `attn doctor` finds, run by the daemon in its own environment at most 10 s before (`attn doctor` in a terminal also checks that terminal's PATH), or, for a host, what the daemon holds of it, asking it nothing. `api` is the API's operations, from the running attn's `api/openapi.yaml`. Paths in your home read from `~`, and no host's ssh destination is said, nor the host, address or login ssh's own errors name.
- **Ask your agent:** a session given `attn mcp` can tell you how to do something in attn, which key does what, or why something didn't happen ("why didn't the chief start?", "why can't attn reach my host?"), from these tools. The commands they name are yours to run.

## The API

The API is HTTP and JSON on the socket. `api/openapi.yaml` describes every route. Any host name works.

```sh
S=~/.attn/attn.sock
curl -s --unix-socket $S http://attn/v1/healthz | jq
curl -s --unix-socket $S http://attn/v1/status | jq
curl -s --unix-socket $S http://attn/v1/views/board | jq '.columns[] | {id, count}'
curl -s --unix-socket $S http://attn/v1/agents/a-1234567890ab | jq .agent
curl -s --unix-socket $S -X POST -H "Idempotency-Key: $(uuidgen)" \
  http://attn/v1/agents/a-1234567890ab/actions/park | jq .agent.state
curl -sN --unix-socket $S http://attn/v1/watch      # change notices, until ctrl-c
```

- **Actions** need an `Idempotency-Key` header. A retry under the same key within a day gets the first answer and changes nothing. `GET /v1/actions` lists them with their parameters.
- **Card writes** name the version they read, in `If-Match` or the body's `version`; a stale one gets 412. The API writes as you, and a field you wrote can't be overwritten by anyone else (409).
- **`PATCH /v1/keys`** writes `config.yaml`'s keys and settings.
- **`GET /v1/doctor`** runs `attn doctor --json` as the daemon's child, in its environment, 12 s at most, one at a time; a request within 10 s of a run's end gets that run's findings. A run that fails says so as a `doctor` finding. `attn doctor --json` answers the same from a terminal.
- **Errors** are `application/problem+json` with a `request_id`, the same id as the `X-Request-Id` header and the daemon's log line.
- **At debug,** each request is logged by method, route and client (the User-Agent's name), never its path or query.

## What attn reads and writes

attn has no account, no telemetry and no server of its own. Everything it reads and writes itself stays in `~/.attn`; the agents' own programs, the chief's desk among them, and configured hosts are the ways it can send data elsewhere, and a look for new versions, off by default, asks GitHub for the newest release's name (see [What leaves your machine](../README.md#what-leaves-your-machine)).

**It reads,** from Claude's config directory (`CLAUDE_CONFIG_DIR`, else `~/.claude`):

| Source | When | What attn takes |
|---|---|---|
| `claude agents --json` | Every 2 s with a board open, 15 s otherwise. 5 s timeout, 1 MiB | Each session's status, kind and pid |
| `sessions/<pid>.json` | When a session appears or changes status. 64 KiB | How long it has been in that status, whether it is a print or SDK session, its Claude version |
| `projects/*/<session>.jsonl` | Appended lines at each poll (the last 2 MiB at first sight, then 256 KiB a poll) | The AI title, the last response's model and token usage. Lines over 64 KiB are skipped |
| The same transcripts | While you view an agent (Transcript, Background, Overview), or `attn agent log` asks | The records shown, a page at a time |
| The same transcripts | When you search one (`/` in a transcript). Read through once, 4 s at a time, then what is added every 2 s while the search shows | Which records hold the words, and a few lines around those past what the view shows |
| The same transcripts | In the background, for stats | Token usage per conversation, day and model |
| `jobs/<id>/state.json` | For a background job Claude lists as blocked. 64 KiB | What it waits on you for. Its environment is never kept |
| `settings.json` | When it changes | Whether attn's hooks are installed and not turned off |
| `settings.json`, `remote-settings.json`, Claude's managed settings, and `.claude/settings.json` and `.claude/settings.local.json` in the folders of agents on the board | Hourly | `cleanupPeriodDays` alone |
| The transcripts Claude is about to delete | Hourly | A copy, compressed, kept in attn's home (see Transcripts Claude deletes) |
| `~/.claude.json` (or `$CLAUDE_CONFIG_DIR/.claude.json`) | When it changes. 32 MiB | Only `cachedUsageUtilization` and the signed-in account's id, which is compared and dropped |
| Hook input | Each hook | What Hooks lists. A prompt only as a hash |
| The process table | Per process | Start time, parents, controlling terminal, executable names; while an agent's view is open, its processes' CPU and memory; for a session you started, its arguments (never a positional prompt; options such as `--system-prompt` and `--settings` are kept so a resume can reproduce them), kept until 30 days after it ends |

It reads a Claude session's environment only when you ask to move it, compares it with your login shell's, and keeps only the names that differ.

**It reads, where you have OpenCode, Codex or Antigravity,** what their own sections name (see OpenCode, Codex, Antigravity). On an ssh host too, that goes by what this machine has, or `config.yaml` names: the node there looks at Claude and at those, and at nothing of the others, but for a reply of yours that is on Codex's queue already, which it still takes back where Codex doesn't take it. An upgrade of attn there, `attn host add` and `attn host remove` also look whether attn's own plugin or hooks are in OpenCode, Codex and Antigravity, used here or not. Of a Codex process's environment it takes the home and the terminal's tab, and of the commands it runs, the session's id.

**It writes:**

- Its own home, and the launchd plist or systemd unit that starts it at login, when you say so in setup or run `attn daemon install`; on Linux, lingering for your user with it.
- Claude's `settings.json`, only when you say so in setup, or run `attn install hooks` or `attn uninstall hooks`, backed up first when installing; uninstall removes attn's backups of it. After an upgrade, a hook that is new in attn is added where setup put the others.
- A transcript Claude deleted, back into Claude's `projects/`, only as you resume its agent, and only where there is none (see Transcripts Claude deletes).
- Codex's `hooks.json`, as you run setup or `attn install hooks` with Codex installed, or `attn uninstall hooks`, backed up first, and after an upgrade as Claude's; on an ssh host, once you say yes or start Codex there.
- OpenCode's `plugins/attn` folder, as you run setup or `attn install hooks` with OpenCode installed, or `attn uninstall hooks`; on an ssh host, once you say yes or start OpenCode there. While attn's plugin is in there, each upgrade of attn on that host brings it up to date, whether you use OpenCode here or not.
- Antigravity's `~/.gemini/config/plugins/attn` folder, likewise.
- On an ssh host you add, `~/.attn` there, and lingering for your user only if you say yes. `attn host remove` takes both away again. attn's log in there (`node/log`) keeps the last it saw of each session, its title too, and goes on keeping it after you turn that session's harness off. `attn host remove` deletes it with the rest; `attn host remove --forget` leaves everything there.
- With the install script, `~/.local/share/attn` and the link `~/.local/bin/attn`, as you install or run `attn upgrade`.
- Through ssh, your `known_hosts`: a provider's VM attn made has its host key added the first time attn reaches it (`StrictHostKeyChecking=accept-new`). Any other host's only once you trust it, after attn shows its fingerprint (`attn host add`, or `A` in Hosts): ssh's line for it, appended to the first of your `UserKnownHostsFile`. A key that changed is replaced there only once you type the host's name, after attn shows both, and the file as it was is kept beside it.
- Nothing into any session, except a reply you send to an agent attn hosts, the save prompt of a restart you ask for, the SIGTERM of a move you ask for, and `attn attach` typed in your tab after a move.

**It opens your browser** only when you press `*` on the ask for a star, or run the palette's `Star attn on GitHub ↗`: the board runs `open` (`xdg-open` on Linux) on attn's repository's address. It never checks whether you starred.

**It runs `ssh`:** `/usr/bin/ssh`, in batch mode, to the ssh hosts you add, and nothing else over it but attn's own scripts and its node.

**It runs `claude`:**

- For the agents you start with `attn new`, and their resumes.
- `claude -p "/usage"` while a board is open, when the usage cache is over 10 minutes old, to refresh the meters. Claude answers it without a model call. It runs with `--safe-mode`, hooks off and no session saved, for 30 s at most, and writes Claude's global config as `/usage` always does.
- For the chief of staff's desk, and the agents of its tasks (above).

**It runs `opencode`** for the agents you start with it: the TUI in attn's tmux, `opencode service start` before each start, and `opencode api`, to stop the turn of a working one you end with `--end` and to take back a reply (see OpenCode). Where its path names no version it runs `opencode --version`. On an ssh host it also asks `opencode auth list` and `opencode models`, and runs `opencode auth login` when you connect an account there. `attn host add` and `attn doctor --host` ask those three whether you use OpenCode here or not (see OpenCode on a host).

**It runs `codex`** for the agents you start with it, in attn's tmux (see Codex); `codex login status`, in `attn doctor` and on a host, to say whether it is signed in; and on a host `codex login --device-auth`, when you ask to sign it in.

**It runs `codex app-server`,** to ask whether Codex runs attn's hooks: after its `hooks.json` or `config.toml` changed, at most once a minute, or every 5 s while they wait for your trust, and in `attn doctor`; and, while a board is open, once Codex is signed in and has attn's hooks, or `config.yaml` names it, to have it ask OpenAI what is used of your limits, every 10 minutes at most, for 15 s at most; and to put a reply of yours on Codex's queue, its text on standard input, or take it back. That starts no session and no daemon.

**It runs `agy`** for the agents you start with it, in attn's tmux (see Starting Antigravity); and on a host `agy login --status`, to say whether it is signed in, and `agy login --no-browser`, when you ask to sign it in (see Antigravity on a host).

**It runs `agy --version`** on this machine and on a host; and, on a Mac, once attn's plugin is in it or `config.yaml` names it, `agy usage --json`, to have it ask Google what is used of your limits: every 10 minutes at most while a board is open, counted anew once the daemon starts, for 15 s at most; and as you run `attn usage --refresh`, board or none, for 45 s at most, but not within 30 s of the last time (see Antigravity).

**On a host, it looks up the version of Claude, and of the others attn takes from it:** Claude's and Codex's by the path they are installed at, OpenCode's, where its path doesn't say, by `opencode --version`, and Antigravity's by `agy --version`. Each of the two runs in a throwaway home, once for each program file. One that gave no version is asked again after 10 minutes, or after 30 s where it only took too long.

**Claude's usage numbers** show only for Pro and Max plans, for the account in your default config directory. With `CLAUDE_CODE_CUSTOM_OAUTH_URL` set, attn reads `.claude-custom-oauth.json` instead.

## Environment variables

| Variable | Default | What it does |
|---|---|---|
| `ATTN_HOME` | `~/.attn` | The home. Its socket path must fit in 103 bytes on macOS, 107 on Linux |
| `ATTN_LOG_LEVEL` | `info` | The daemon's log level: `debug`, `info`, `warn`, `error` |
| `ATTN_CLAUDE_BIN` | `harnesses: claude: path:`, else `claude` on PATH | The `claude` attn polls and starts. A wrapper must `exec` claude. Wins over `config.yaml` |
| `ATTN_OPENCODE_BIN` | `harnesses: opencode: path:`, else `opencode` on PATH | The OpenCode attn reads the version of and starts |
| `ATTN_CODEX_BIN` | `harnesses: codex: path:`, else `codex` on PATH | The Codex attn reads the version of, starts, and asks about its hooks and your limits, and to queue your replies |
| `CLAUDE_CONFIG_DIR` | `~/.claude` | Claude's config directory: sessions, transcripts, `settings.json`, and `.claude.json` |
| `CLAUDE_CODE_SESSIONEND_HOOKS_TIMEOUT_MS` | unset | Claude's own. When your login shell sets it, a restart waits that long for the old Claude to exit, plus 10 s |
| `OPENCODE_DB`, `OPENCODE_CONFIG_DIR` | `~/.local/share/opencode/opencode.db`, `~/.config/opencode` | OpenCode's own: where attn reads its database and writes its plugin |
| `CODEX_HOME` | `~/.codex` | Codex's own: where attn reads its sessions and puts its hooks |
| `ATTN_AGY_BIN` | `harnesses: antigravity: path:`, else `agy` on PATH | The Antigravity CLI attn starts, and asks for its version and, on a Mac, for your limits |
| `ATTN_INTERNAL` | unset | Set to `1` in sessions attn starts for its own work, whose hooks then send nothing |
| `ATTN_VERSION`, `ATTN_RELEASES` | the newest, attn's GitHub releases | The install script's: which version to install, and where releases are. `attn upgrade` takes them too |
| `ATTN_SSH_CONFIG` | unset | A config file attn's ssh reads in place of `~/.ssh/config` |

## Backups and resetting

| Copy | When | Kept |
|---|---|---|
| `backups/attn-<time>-daily.db` | Once a day (checked hourly) | The newest 7 |
| `backups/library-<time>-daily.tar.gz` | Once a day (checked hourly), while the library has an item | The newest 7 |
| `backups/attn-<time>-before-v<N>.db` | Before migrating to schema N | The newest 3 |
| `backups/attn-<time>-before-merge.db` | Before merging duplicate agents | The newest 3 |
| `backups/settings-<time>.json` | Before each hook install or uninstall | The newest 10; `attn uninstall hooks` removes them |

Copies are written with SQLite's `VACUUM INTO` to a temporary name and renamed, so a copy is always whole. `attn status` shows the newest copy's age. In the database, events older than 30 days and idempotency keys older than a day are pruned hourly; daily stats are kept 400 days.

**To restore** a copy, stop the daemon (and `attn daemon uninstall` where it starts at login), then:

```sh
cd ~/.attn && rm -f attn.db-wal attn.db-shm && cp backups/attn-<time>-daily.db attn.db
```

A copy of your library holds the files attn reads as items, not `.removed/`. To put one back, over what is there:

```sh
tar -xzf ~/.attn/backups/library-<time>-daily.tar.gz -C ~/.attn
```

The copies of transcripts in `transcripts/` are in none of these, and restoring an older `attn.db` removes those made since: copy the folder out first to keep them. `search.db` is in none either: attn builds it again.

**To remove attn,** run `attn uninstall`. It takes out the hooks, the start at login and the daemon, and says how to remove attn itself and `~/.attn`, which it leaves, your library in it.

**To reset,** forgetting every status, card and setting, and deleting your library and attn's copies of transcripts (copy `library/`, `config.yaml` and `transcripts/` out first to keep them):

```sh
attn daemon uninstall
attn daemon stop
rm -rf ~/.attn
```

The next command makes a fresh home. Agents attn hosts keep running in its tmux server; end them first (`D` on each, or `tmux -S ~/.attn/tmux/sock kill-server`) if you don't want them.

## Troubleshooting

`attn doctor` and `attn status` are the first two things to run.

| What you see | What to do |
|---|---|
| `⚠ claude agents failing since …: claude not found on PATH` | The daemon can't find `claude`. Fix PATH and `attn daemon restart`, or set `harnesses: claude: path:` or `ATTN_CLAUDE_BIN`. Under launchd, run `attn daemon install` again |
| `⚠ claude agents failing since …: <error>` | The poll fails (timeout, exit status, bad output). Agents turn unknown once the last good poll is 10 s old (45 s with no board open) |
| `? unknown: no hook events since …` | That session's hooks don't reach attn. Run `attn doctor` from a terminal like the session's: attn missing from PATH, a dangling link, or `disableAllHooks` in the project |
| `attn doctor`: hooks installed for 10 of 11 events | Hooks of an older attn. Run `attn install hooks` again |
| `attn isn't on your PATH as this one` | Another attn comes first on PATH, and the hooks would run it. Put this one first, or run that one's `attn install hooks` |
| `not a settings file attn can edit` | `settings.json` isn't a JSON object attn can parse (it has comments). Fix it, or add the hooks by hand: `/path/to/attn hook <event> 2>/dev/null \|\| true` |
| `settings.json changed while attn was editing it` | Claude kept rewriting the file. Run the command again |
| `⚠ disconnected from the daemon` on the board | The daemon stopped. Run any command, or reopen the board, to start one |
| `attn daemon failed to start` | The error quotes the end of `daemon.log`. Under launchd, `launchctl print gui/$(id -u)/com.github.samsar.attn.daemon` says what launchd thinks |
| `attn daemon: pid N holds the lock but is not answering` | The daemon is stuck or still starting. Check its log; if it stays so, `kill N` |
| `socket path too long` | `ATTN_HOME` is too deep for a unix socket. Use a shorter path |
| `not an attn home` | `ATTN_HOME` names a directory with files but no `.attn-home`. Point it at a new or empty directory |
| `attn.db is from a newer attn` | Run the newer attn, or restore a backup |
| `⚠ can't save to attn.db since …` | Writing the database fails (a full disk, say). Statuses don't change and actions fail until it works |
| `attn: the daemon (pid N) is another attn …, which this one leaves running` | The daemon is a build from another path. `attn daemon restart` runs this one |
| `attn was upgraded · the board opens again by itself` | Nothing to do: it does once you haven't pressed a key for 5 s. If it stays, quit the board and run `attn` again |
| `⚠ the new attn can't start: attn doctor says why` | The daemon stays on the attn it runs. `attn doctor` gives the reason; install again (`attn upgrade`, or `brew reinstall attn`) |
| A toast `config.yaml, line N, column M: …` | The file has a problem, and attn keeps the settings it last read well. `attn keys check` lists them all |
| A `harnesses:` or `hosts:` change didn't take | They are read as the daemon starts: `attn daemon restart`. Under launchd, a plist's `ATTN_CLAUDE_BIN` wins over `config.yaml`: run `attn daemon install` again |
| `macOS doesn't let attn control iTerm2` (or Ghostty) | Allow it in System Settings › Privacy & Security › Automation, under the board's terminal, then press the key again |
| `iTerm2 didn't answer in 5s` (or Ghostty) | The app is busy, or macOS's permission prompt is waiting. Answer it, then press Enter again |
| `No Ghostty tab shows “…”` or `Several Ghostty tabs could be “…”` | Ghostty 1.3.x finds a tab by folder and Claude's title, which a renamed session, or two alike, defeat. A Ghostty that reports ttys finds it by tty |
| `… is in front in its Rex session … turn on Remote Control` | Turn on Remote Control in Rex's Settings, under Rex Server, so Rex can switch tabs for attn |
| `Rex isn't open` | Rex's server runs but its app is closed. Open Rex |
| `attn: can't start agents here: tmux isn't installed` (or `too old`) | `brew install tmux` or `brew upgrade tmux`. attn needs 3.5 or later |
| `attn: Claude exited as it started; to see why, run it in a terminal: …` | Run the command it gives. If Claude runs fine by hand, the daemon's attn binary is gone (a `go run` build): `attn daemon restart` from an installed attn |
| `the tmux that started attn's tmux server … can't be used` | `brew upgrade tmux` removed it, or the recorded path isn't a tmux. If attaching then fails with `protocol version mismatch`, run `tmux -S ~/.attn/tmux/sock kill-server`; attn resumes the agents |
| `open terminal failed: missing or unsuitable terminal: xterm-ghostty` | The shell lacks Ghostty's terminfo (ssh, sudo). Attach from a shell Ghostty started, or with `TERM=xterm-256color` |
| The board doesn't come back after `ctrl+\` | Inside your own tmux, check it doesn't bind `ctrl+\` (`tmux list-keys \| grep 'C-\\'`) |
| A tab or split stays open after `ctrl+\` | Your terminal keeps ended sessions open: iTerm2's profile (Session › After a session ends), or Ghostty's `wait-after-command` |
| `couldn't resume: …` | Fix what it names (folder, transcript, login shell), then `u`; or archive it with `D` |
| `its Claude hasn't exited … kill -9 <pid>` in a toast, in Archived, or after `u` | You marked the agent done or dropped it, attn hung its process up, and 70 s later it still runs, stuck in its shutdown. attn sends it nothing stronger. Run the command to end it, on the host it names if it names one, then `u` to resume its conversation. A plain `kill` only asks for the shutdown that is already stuck. Anything the agent hadn't saved is lost |
| `its Claude may still run: <host> isn't answering` in Archived | attn ended it, and can't tell whether it has exited until its host answers. `u` works once it does. `attn host list` says why it doesn't. `attn can't look at its process now` means the same of one process: `ps` on its machine tells. Just after the daemon starts, `u` may be accepted before attn has looked at the process it ended |
| A resumed agent misses a variable or a tool on PATH | Resumes run in your login shell's environment. Put it in your profile |
| Hosted agents didn't come back after a reboot, and the poll is failing | attn resumes nothing until the poll works. Fix what the board says (often `claude` not on launchd's PATH: `attn doctor`) |
| `✖ not typed  it's open in a terminal` from `attn reply` | Reply in that terminal, or detach it (`ctrl+\`) and try again |
| `✖ not typed  attn pasted it, but couldn't see that Antigravity still waited at its prompt …` from `attn reply` | Something changed as attn typed: `agy` may ask for your approval now. Open its session: answer what it asks, then send or clear the text at its prompt. attn types nothing more there until you have opened it |
| `✖ not delivered` from `attn reply` | Codex didn't take the reply, and it isn't on Codex's queue: the line says why. Send it again once that is settled |
| `✖ not confirmed` from `attn reply` | Claude's hook, or Antigravity's transcript, didn't have the prompt in 15 s, or something left typed at the prompt went with it. Look in the session; attn never sends it again |
| A card says `… · will restart on <version>` (or `will move into attn`) for a long while | It waits for its safe point. Its view's `restart` or `move` row says what for; call it off from the palette |
| `attn couldn't read the arguments its Claude was started with` | npm's install of Claude writes its title over them. Start Claude with `CLAUDE_CODE_DISABLE_TERMINAL_TITLE` set, or use the native installer |
| `Couldn't open the chief: config.yaml says chief: off` | Remove `chief: off`, or set `chief: on` |
| `the chief needs Claude Code 2.1.304 or later` | `claude update`. A `claude` that names no version (a wrapper) can't host it |
| `Codex can't host the chief: attn can't keep its rules there` | `chief: harness:` is `codex`, or `harnesses: default:` is and `chief:` names none. Set `chief: {harness: claude}` |
| A task waits: `a place: 5 of 5 agents are at work` | `chief: agents:`. End one of the chief's agents, or raise it: attn reads it live |
| A task is held: `after …, which was dropped` | The task before it ended without being done. Bring that agent back (`u`) and mark it done, or call this one off and ask the chief again |
| The chief can't give a task: `the chief gave 30 today` | `chief: starts_a_day:`, counted from your midnight. Raise it, or start the agent yourself (`N`) |
| `The chief hasn't heard the news of 2 tasks yet` in its view | What follows says what it waits for. `you to send what may be typed at the desk's prompt`: go there (`~`) and send it, or anything; a slash command, or words you typed and deleted, count too, since attn can't tell them from a draft |
| A note is refused: `you noted 3 lines this turn` | The chief's cap: 3 a desk turn, 30 a day. `memory holds 100,000 notes`: forget some first |
| `claude 5h –  7d –` at the top | `attn usage` says why: no cached usage yet, another account's cache, no account signed in, a reset since the last fetch, or no usage limits on the account. `attn usage --refresh` has the harnesses fetch them now |
| `as of 1h ago` at the top | Nothing refreshed the usage while no board was open. Open the board |
| `ctx –` on a card | No response yet, a compaction since the last one, or a model attn can't size |
| `ctx 100%` on a `sonnet[1m]` session | Claude records a 1M window nowhere attn reads, so attn sizes it at 200k |
| `turn done · 1 shell running` | The turn is done and a background shell command runs on (a dev server, a watcher). The agent's Background tab shows it |
| `✖ ended · it crashed or was killed` though you ended it | Its SessionEnd hook came more than 5 s late. Mark it done (`D`) |
| The terminal echoes nothing after the board ended | The board was killed hard. Run `stty sane` (type it blind), or `reset` |
| The tab keeps attn's colors after the board was killed | `printf '\e]111\a\e]110\a'` in that tab |
| Dragging selects nothing on the board | `mouse: on` is set. Hold ⌥ in iTerm2 (shift in Ghostty), or remove the setting |
| `sql`: `attn couldn't build the copy of attn.db` | Delete `stats/stats.db` and ask again |
| A tool of `attn mcp` says `the attn daemon isn't answering` | Any attn command starts the daemon; `attn doctor` in a terminal says why it won't |

### Trouble with hosts

| What you see | What to do |
|---|---|
| A host `offline since …` (`attn host list`, Hosts, doctor's `hosts` line) | attn can't reach it, and its why says how: `ssh couldn't reach …`, or an exec host's command that exited. Check that `ssh <destination>` works, or run an exec host's command by hand. attn redials by itself, after 1 s, backing off to a minute |
| `ssh didn't log in: a wrong password or code, or it couldn't reach vm; …` | ssh said which on its own screen, which is gone: `N` tries again, and the command the toast names, `attn host login vm`, shows it in a terminal |
| `needs you: dev@vm's host key is new to ssh: ED25519 SHA256:…` from `attn host add` | ssh doesn't know the host's key, and nothing trusted it: no terminal to ask in, or `--host-key` named another key. Check the fingerprint against the host's own, then run the command in a terminal, or with `--host-key` and that fingerprint; in Hosts, `A` on the failed row trusts it. Nothing was written |
| A host that `needs you` | ssh can't log in by itself. Where it wants a password, a passphrase or a code (`needs a login` in Hosts), `N` there, or `attn host login <name>`, has ssh ask you, and attn goes on at once. For a host key that changed (`host key changed` in Hosts), `N`, or `attn host key <name>`, shows both and asks. For a host key ssh doesn't know, `attn host add <name>` in a terminal shows it and asks. A provider's VM is named, not its destination: `ssh exe.dev ls --json` gives it (`ssh_dest`, its host `ssh_host`); for a VM attn made, once `ssh-keygen -R <its host>` takes a changed key's old line out, attn takes the new one itself |
| An upgrade of a host that failed | `attn host list` says why (no room in its home, say). Fix it; attn tries again 10 minutes later |
| `refused: box runs attn …, this machine …` | Put this machine's build on the host, then `kill $(cat ~/.attn/node.pid)` there |
| `refused: box's node follows another attn` | On the host: `kill $(cat ~/.attn/node.pid)` and `rm -r ~/.attn/node/log` |
| `an attn node serves this home` | A daemon and a node never share a home. Give the daemon its own `ATTN_HOME`, or stop the node |

### Trouble with Codex

| What you see | What to do |
|---|---|
| No Codex agents | `attn doctor`: its `harnesses` line says whether attn, and the daemon, find `codex`; its `codex` line names the home attn reads. A session of Codex's daemon shows from its first prompt |
| One that waits for your approval shows as running | Codex doesn't run attn's hooks: `attn doctor`'s `codex-hooks` line says what to do |
| `hooks installed, but attn finds no codex …` in `attn status` | Set `harnesses: codex: path:` in `config.yaml`, then `attn daemon restart` |
| `⚠ attn can't see 1 of its processes or sessions`, an agent that stays `unknown` | attn couldn't read a Codex process or its transcript: the daemon's log says why. The agent comes back once it can |
| No `codex` at the top, `Codex has no account with usage limits signed in` in `attn usage` | Codex isn't signed in, or is with an API key, which has no limits: `codex login` |
| `attn's last refresh … failed` for Codex in `attn usage` | `attn finds no codex …`: set `harnesses: codex: path:`, then `attn daemon restart`. Otherwise Codex couldn't get your limits from OpenAI: the numbers there were stay, and attn asks again after 10 minutes |
| `terminal unknown` on its card | Its session runs in Codex's daemon, and more than one terminal could show it. Go to it yourself, or start it with `codex resume <id>` or `--no-daemon` |
| `Codex isn't on vm's login PATH` | Install Codex on that host. If it is there, check that a login shell finds it |
| `Codex on vm isn't signed in: …` | Run the `attn host signin` it names |
| `make the folder CODEX_HOME names there, or unset it` | Make that folder on the host, or unset `CODEX_HOME` in its login shell |
| `Codex's daemon runs it: quit it there, …` | Its session runs in Codex's shared daemon, which attn never ends. `/quit` it, wait about a minute until it has ended on the board, then `u` |
| Its old terminal shows odd characters after a move | Run `reset` there, typed blind if need be |
| `attn's daemon reads Codex's home …, and yours here is …` from `attn new` or `N` | Start it with the `CODEX_HOME` it names, or run `attn daemon restart` from the shell with yours |
| `attn's tmux didn't answer as attn hung up its Codex: it restarts once that ends` on its card | attn's tmux was busy or frozen as attn restarted the agent. It goes on by itself once tmux answers |
| `couldn't resume: Codex never gave it a conversation to resume` | attn's tmux stopped while a new Codex still asked its first question: start another with `N` |
| `attn can't find codex` from `attn new` or `N` | Set `harnesses: codex: path:` in `config.yaml`, then `attn daemon restart` |
| `attn doesn't know this option of Codex's: leave out --…` | attn starts Codex only with options it knows how to resume. Set it in Codex's `config.toml`, or with `-c` |

### Trouble with Antigravity

| What you see | What to do |
|---|---|
| No Antigravity agents | `attn doctor`: its `harnesses` line says whether attn, and the daemon, find `agy`; its `antigravity` line names the folder attn reads |
| `unknown: it may be waiting for you in its window; another agy …` | Another agy has, or had, its conversation open. Look in its window; attn can tell again from its next reply |
| `unknown: it may be waiting for you in its window; its last reply failed, …` | The model gave an error, or a filter blocked its reply, and agy has written nothing for 3 minutes. Look in its window: it may still be trying, or have given up |
| `unknown: its steps are written in a way attn doesn't know`, or `unknown: agy keeps it in a way attn doesn't know: …` | A newer agy than this attn knows: `attn doctor` says what differs. Upgrade attn |
| `agy writes its transcripts in a way this attn doesn't know, so what came last isn't shown` | A newer agy than this attn knows. The board still shows what the agent does. Upgrade attn |
| `agy's files don't answer in time` | The disk `~/.gemini` is on is slow or stuck. attn tries again every 2 s |
| `its conversation is open in another process: …` as you resume one | End the `agy` it names, then press `u`. attn gives no command, since one would open the conversation a second time |
| `its conversation is gone: …` as you resume one | `agy` keeps no file of it any more, and would open with no conversation: start a new one |
| `its conversation may be open in another process: …` as you resume one | An `agy` is starting or ending, or attn couldn't look at one: try again in a moment. If it goes on naming the same one, end that `agy` |
| An agent says `turn done`, but its first prompt did nothing | `agy` may be asking whether you trust the folder: open the agent and answer it |
| `attn starts agy 1.6.3 or later, …` | Run `agy update` |
| No `antigravity` at the top, `Antigravity has no account with usage limits signed in` in `attn usage` | Sign in with `agy login`, then `attn usage --refresh` |
| `… so attn stopped asking until …` in `attn usage` | macOS may be waiting for you to let agy read the Keychain: run `attn usage --refresh`, answer it, and run that once more half a minute later, since attn stays stopped after a slow answer. If it still fails, `agy usage` says why in its own words |
| `attn asks agy 1.6.4 or later for it …` in `attn usage` | Run `agy update` |
| `Antigravity has reported no usage yet` in `attn usage`, with no reason, or numbers that stay old after an agy update | Open the board, and run `agy` once if it has never run on this machine. On a busy Mac a new agy can take long to say its version, and attn asks for your limits only once it knows that: it goes on trying by itself. `attn usage --refresh` asks at once, and says why where it can't |
| `attn can't tell which version …` in `attn usage` | `agy --version` failed, kept taking over 20 s, or gave none that attn reads. Run `attn usage --refresh`, which asks it again. If it says the same, run `agy --version` yourself |
| `attn's last refresh … failed` for Antigravity in `attn usage`, otherwise | `attn finds no agy …`: set `harnesses: antigravity: path:`, then `attn daemon restart`. `agy can't reach Google`: attn asks again after 10 minutes |

### Trouble with OpenCode

| What you see | What to do |
|---|---|
| No OpenCode agents | `attn doctor`'s `harnesses` line says whether attn, and the daemon, find `opencode`. Then `attn status`'s `opencode` line (`plugin not installed`: `attn install hooks`), then restart the TUIs |
| `opencode.db isn't OpenCode 2's` | attn supports OpenCode 2 only. Run OpenCode 2 once to migrate |
| `attn's plugin in OpenCode is missing or from another attn` from `attn new --harness opencode` | Run `attn install hooks` with the attn the daemon runs, then try again |
| `OpenCode isn't on vm's login PATH: install it there` | Install OpenCode 2 on that host, and check that a new login there finds it (`command -v opencode`) |
| `attn's plugin isn't in OpenCode on vm` | Run the command it names, with `--hooks`, or start it from `N`, which puts the plugin in |
| `OpenCode wasn't ready to start after 9s` | The host's login shell or OpenCode's server was slow, and nothing started: try again. If it keeps on, see how long a login shell and `opencode service start` take there |
| `vm didn't say within 13s whether the agent started` | The host's answer was lost. Look at the board before starting it again |
| `… holds a plugin this attn didn't write` | On that host, move `plugins/attn` out of OpenCode's config folder, then start OpenCode again |
| `OpenCode's server didn't start: …`, or `took longer than 7s to start` | Run `opencode service start` in a terminal to see why (an invalid `service.json` fails every OpenCode command). A slow first start goes on by itself: try again |
| `the OpenCode that shows it began before attn's plugin there took replies` | OpenCode loads a changed plugin by itself, unless its file watching is off or couldn't start. Quit that TUI, and `u` resumes the session |
| `attn starts OpenCode with --auto and --prompt alone: leave out …` | Leave that option out; choose a session's model and agent in its TUI |
| A hosted OpenCode TUI shows tabs | OpenCode ignores all of your `OPENCODE_CLI_CONFIG_CONTENT`, attn's tabs setting included, when one field in it is invalid: fix or unset it, then `attn daemon restart` |
| `its turn goes on in OpenCode's server: attn couldn't stop it` | No server answered the interrupt. Stop the turn from an OpenCode TUI (`opencode --session <id>`, then Esc), or let it end |

### What `attn doctor` says

`✓` is fine; `!` means attn works, with less than it could; `✗` means something attn needs is broken, and `attn doctor` exits 1. Each line's words say how to fix it.

| Line | What a `!` or `✗` means, and the fix |
|---|---|
| `attn` | attn isn't on your PATH, or another attn comes first there, and Claude's hooks run the one on PATH: link this one there (doctor gives the command) |
| `hooks` | `✗`: `settings.json` can't be read, or turns every hook off (`disableAllHooks`). `!`: not installed, or some events missing: `attn install hooks` |
| `harnesses` | `✗`: no coding agent found on your PATH. `!`: the daemon's PATH doesn't have one that yours does, or it runs other harnesses than `config.yaml` says: `attn daemon restart` (`attn daemon install` under launchd). `its version unknown` beside Antigravity, still a `✓`: `agy --version` took over 3 s, as on a busy Mac just after an update, or failed. Run `attn doctor` again, and if it still says so, `agy --version` yourself |
| `claude` | `!`: claude isn't on your PATH, though it has a home here: set `harnesses: claude: path:` or `ATTN_CLAUDE_BIN`. `!`: the path set isn't there, isn't a file or isn't executable: fix it where the line says |
| `signin` | `✗`: Claude isn't signed in: `claude auth login`. `!`: `claude auth status` failed, didn't answer within 5 s, or said nothing attn reads: run it in a terminal. attn reads only whether Claude is signed in and how |
| `opencode` | Where OpenCode is on: it isn't on your PATH, isn't OpenCode 2, or has no database of OpenCode 2's yet: upgrade it, or run it once |
| `codex` | Where Codex is on: it isn't on your PATH, has no home yet (run it once), isn't signed in (`codex login`) or didn't say whether it is, or attn can't read its sessions, or some of them |
| `codex-hooks` | attn's hooks aren't in Codex (`attn install hooks`), wait for you to trust them (`codex`, then `/hooks`), are turned off by Codex's config, run but the daemon can't tell (set `path:`), or run and yet none has reached attn (open the sessions again) |
| `antigravity` | Where Antigravity is on: `agy` isn't on your PATH, or attn can't read its conversations, or some of its sessions; or the running daemon doesn't know Antigravity yet |
| `antigravity-hooks` | attn's plugin isn't in Antigravity (`attn install hooks`), is another attn's, or is turned off there (`agy plugin enable attn`); or a folder in its place holds something that isn't attn's |
| `plugin` | attn's plugin isn't in OpenCode's config (`attn install hooks`), is another attn's, or a TUI started before it and doesn't report (restart the TUI). `✗`: files there attn didn't write |
| `login` | Whether attn starts at login, and, on Linux, whether it stops as you sign out. `!`: attn couldn't ask the system |
| `daemon` | Not running (any attn command starts it), a new build at its path that can't start, or attn can't trust what it shows: `attn status` says why |
| `clients` | A client of another build, such as an `attn mcp` an upgrade left behind: restart its session |
| `events` | `✗`: an agent's hooks went quiet: attn isn't on that session's PATH, or its project sets `disableAllHooks`. `!`: none heard since the daemon started, or spooled lines it couldn't read |
| `transcripts` | How long Claude keeps a transcript, and what attn keeps. `!`: `keep: off`; copies dropped, or not made, for room under `max:`; too little disk free; a copy that failed, was damaged or went missing, or that `attn.db` had no record of; no look at the transcripts for over 3 hours; a `transcripts:` attn can't read; or a Claude settings file attn can't read. A second line says how to have Claude keep them longer; attn never does it for you |
| `search` | How many conversations are indexed, the index's size and when it was last brought up to date, and how many only the index still has. `!`: attn can't use the index, saying why; a transcript it couldn't read, and tries again; or an index not brought up to date for a while. `search: off` is fine |
| `keys` | `config.yaml` has a problem, and attn keeps what it last read well: `attn keys check` lists every one |
| `config` | `config.yaml` has a setting that does nothing, which the line names: take it out |
| `tmux` | tmux isn't installed, or is older than 3.5: `brew install tmux` or `brew upgrade tmux`. Agents you start yourself still show |
| `hosted` | attn's tmux server can't be listed, or the tmux that started it is gone: once its agents have ended, the next `attn new` starts it with the tmux installed now |
| `chief` | attn can't start the desk, the line saying why (a Claude too old, a harness that can't keep its rules). `off` is `chief: off` in `config.yaml` |
| `hosts` | A host isn't connected: its state and why (the rows for a host above), four named at most and the rest counted; `attn doctor --host <name>` says more |
| `doctor` | `attn mcp`'s `doctor` alone: the daemon's run of `attn doctor` failed, or ran out of time. Run `attn doctor` in a terminal |
