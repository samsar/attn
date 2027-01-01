# attn

**Attention is all you have.**

attn is one TUI for all your agent harnesses. It shows every agent you have running, which ones need you, and allows you to stay in the terminal the entire time.

![The board: four columns, needs you, running, waiting and parked, one card per agent](docs/images/board.png)

attn is my solution to running too many agents at once and losing track of which ones were waiting for me. It's designed so you spend your time only where it's needed. You see one screen at a time, the top level is broad and quiet, and details are a key away.

attn is terminal-first and terminal-only. It is not a harness, and instead tracks all your harness instances that you have open, so you can stay entirely in the terminal. You can track and open agent harnesses in native terminal tabs, or within attn's terminal window (backed by tmux).

## What it does

- **One board.** Every session you have, in a column per state: needs you, running, waiting, parked. The ones that need you come first, with the reason: a turn done, a question, an approval for `git push`. You can move and park items to keep yourself organized.
- **Agents that outlive the terminal.** `attn new` starts Claude in attn's own tmux, out of sight. Close the terminal or quit the board, and the agent keeps running. Restart your machine, and attn resumes its conversation.
- **Enter goes in.** Enter opens the agent in place of the board, and `ctrl+\` brings the board back as you left it. For a session you started in a tab of your own, Enter takes you to that tab in iTerm2, Ghostty, Rex, kitty or WezTerm.
- **Detail when you ask for it.** `d` opens what attn knows about an agent: its card, its transcript as it works, its subagents and background jobs, and its history.
- **Search.** `/` narrows the board as you type. `:` or `ctrl+k` finds any action or agent, archived ones too. `6` then `/` finds a conversation by what was said in it, and opens it there. `/` in a transcript goes to your words, and `n` to the next.
- **Meters.** Each card shows how full its context is. The top shows your 5-hour and 7-day Claude usage and, where you use Codex or Antigravity, your limits there beside it (Antigravity's on a Mac).
- **A chief of staff.** `~` opens a Claude session that reads the board. Tell it what you want done, and it starts an agent for each task in it, on your board like any other, answers what your words to it settle, and brings you the rest. Ask it what happened while you were away. It writes its own lines on cards and proposes the rest, a title, a status, a line you wrote, which you accept with `y` or decline with `x`. It keeps a memory you can read and forget, and a new desk begins from its newest notes.
- **A library.** `7` keeps your rules, workflows and notes in one place, each a markdown file in `~/.attn/library`. `e` opens one in your own editor, `n` adds one, and any other program can change them too.
- **Room for a phone.** Under 60 columns, over ssh on a phone or in a narrow split, every view is one column and takes taps.
- **Your keys.** Every key can be rebound in `~/.attn/config.yaml`, or from `?` on the board.

## A look around

**The chief of staff.** `~` opens it, and you tell it what you want done. `4` shows what came of that: what waits for you, one card at a time, then the tasks its agents are on and what they finished. Answer a decision with `1` to `4`, or `r` in your own words.

![The chief's view: a decision for you, which release a fix goes in, with two answers to pick from, over five tasks under way and three finished](docs/images/chief.png)

**Show more.** `z` switches between the quiet view and the full one. The full board adds each card's harness, folder, age and context, your usage limits, and the keys for the agent you're on.

![The board with more shown: Claude Code, Codex, OpenCode and Antigravity agents, each card's folder, age and context meter, Claude and Codex usage at the top, and the selected agent's keys along the bottom](docs/images/show-more.png)

**Details.** `d` opens an agent's Overview: what you first asked, what it asks you now, your last prompt and its answer, and what still runs. Its transcript, conversations, events and background work are a tab away.

![An agent's Overview: its question for you, a recap, your last prompt, the agent's answer, two things still running, and its model, context, folder and process](docs/images/details.png)

**Search.** `6` then `/` finds a conversation by what was said in it, in Claude Code, Codex, OpenCode and Antigravity, on this machine and on your hosts. Enter opens it at those words.

![Search: five conversations that mention a comma, each with its host, folder, when it was, and the words around it](docs/images/search.png)

**Agents.** `2` lists every agent in one table, in the board's order. `/` searches it, and `T`, `W`, `H`, `S`, `A` and `C` sort it by title, folder, host, time in its state, age and context.

![Agents: a table of all twelve agents with each one's state, what it's doing and how long it has been at it](docs/images/agents.png)

**Hosts.** `3` shows this Mac and each Linux host, whether it's connected, and how many agents run on it. `A` there makes a new exe.dev machine and puts attn on it, `p` pauses it, `u` resumes it and `X` destroys it.

![Hosts: this Mac and five Linux hosts, four connected and one offline, with each one's agents](docs/images/hosts.png)

**Library.** `7` lists your rules, workflows and notes. Enter reads one, `e` opens it in your editor, and `n` adds one.

![Library: three rules, two workflows and two notes, each with its first line and when it changed](docs/images/library.png)

**Archived.** `a` shows the agents off the board: ones you marked done or dropped, and ones whose session ended. `u` brings one back. `/` finds one by its title, its folder, its goal or what was said in its conversations.

![Archived: five agents that left the board, how each one left, its folder and when](docs/images/archived.png)

**On a phone.** ssh to the machine attn runs on, and the board shows one column at a time. Tap a column, a card or an answer. Enter opens an agent's transcript where its own tab is out of reach.

![Three views on a phone: the board's Needs you column, the chief's view with a decision to answer, and an agent's Overview](docs/images/phone.png)

## Requirements

- **macOS or Linux.** Either runs the board. A Linux machine your ssh reaches can also run agents for a board elsewhere, as a host: attn starts them there, and the board enters, replies to and resumes them.
- **A coding agent:** Claude Code, a current one (`claude update`), OpenCode 2, Codex or Antigravity (early support). attn finds each one you have by itself.
- **tmux 3.5 or later,** for the agents attn starts. Homebrew installs it with attn; on Linux attn brings its own where yours is missing or older.

## Install

On a Mac with Homebrew:

```sh
brew install samsar/tap/attn
```

On Linux, or a Mac without Homebrew:

```sh
curl -fsSL https://github.com/samsar/attn/releases/latest/download/install.sh | sh
```

Then open the board:

```sh
attn
```

The first time, the board opens on its setup: which coding agents it found, what connecting each one changes, and whether attn starts at login. Nothing is written until you press Enter. Skip it and attn still works, only slower to notice things: it looks every few seconds instead of hearing from your agents as they work. `S` opens setup again.

![Setup: Claude Code and Codex ticked, OpenCode connected, Antigravity not run yet, and whether attn adds its hooks, starts at login and looks for new versions](docs/images/setup.png)

The script needs no sudo. It puts attn in `~/.local/share/attn`, links `~/.local/bin/attn`, checks what it downloads, and edits no shell file (`sh -s -- --dry-run` says what it would do).

**Let an agent install it.** Paste this into Claude Code, Codex or another coding agent:

> Install attn for me by following https://raw.githubusercontent.com/samsar/attn/main/docs/agents.md

### Upgrades

`attn upgrade` brings the newest attn, however you installed it; `brew upgrade attn` does too. The daemon and an open board move to the new one by themselves, your agents run on, and the board says once what is new. attn never upgrades by itself.

### From source

You need Go 1.21 or later; the Makefile fetches the exact Go version that `go.mod` names.

```sh
git clone https://github.com/samsar/attn
cd attn
make build                                  # writes bin/attn
ln -s "$PWD/bin/attn" ~/.local/bin/attn     # anywhere on your PATH
attn
```

The link comes before setup, since your agents' hooks run attn by the path it has on your PATH. If you move attn later, run `attn setup` again.

## Use

```sh
# open the board
attn
```

On the board:

| Key             |                              |
| --------------- | ---------------------------- |
| `enter`         | go into the agent            |
| `ctrl+\`        | back to the board            |
| `d`             | details                      |
| `!`             | next agent that needs you    |
| `/`             | search the board             |
| `6` then `/`    | search conversations         |
| `7`             | your library                 |
| `:` `ctrl+k`    | the command palette          |
| `p` `w` `D` `X` | park, waiting, done, drop    |
| `u`             | bring an archived agent back |
| `N`             | new agent                    |
| `~`             | the chief of staff           |
| `z`             | show more, or less           |
| `?`             | every key                    |

`attn --help` lists the commands. `attn agents`, `attn attach` and `attn reply` do from a shell what the board does.

## What it touches

attn has no account, no telemetry and no server of its own. Everything it reads and writes itself stays in `~/.attn`; what can leave your machine is listed below.

- **It reads** Claude Code's own files: its list of sessions, their records and their transcripts. Where you have OpenCode, it reads OpenCode's database; Codex, its transcripts and which of them its processes have open; and Antigravity, the transcripts, databases, locks and logs its CLI keeps in `~/.gemini`, never its sign-in. `harnesses: {codex: {enabled: false}}` in `~/.attn/config.yaml`, or `opencode` or `antigravity`, has attn leave that one alone.
- **It writes** one file of Claude's: your `settings.json`, when you say so in setup (or run `attn install hooks`). It backs the file up first, and `attn uninstall hooks` puts it back byte for byte and removes attn's settings backups. Setup also adds attn's plugin to OpenCode, attn's hooks to Codex's `hooks.json`, and attn's plugin to Antigravity's CLI, in a folder of its own, for those you tick. After an upgrade attn adds any hook that is new in it, and never one you took out.
- **It starts at login,** if you leave that ticked in setup: a launchd agent on a Mac, a systemd user service on Linux.
- **It keeps transcripts Claude deletes.** Claude Code deletes a conversation's transcript once it goes unused for 30 days (its `cleanupPeriodDays`). As that nears, attn copies the transcripts of your agents' conversations, compressed, into `~/.attn/transcripts`: up to 1 GiB, readable by you alone, never sent anywhere. When you resume an agent whose transcript Claude deleted, attn puts it back in `~/.claude/projects`, and never over a file that is there. `transcripts: {keep: off}` in `~/.attn/config.yaml` turns this off and deletes the copies within the hour.
- **It indexes what was said,** so you can search it: your prompts, the agent's replies and its subagents' reports, from every conversation Claude Code, Codex, OpenCode and Antigravity keep, on this machine and on your hosts, in `~/.attn/search.db`, readable by you alone. What was said on a host comes to this machine over attn's own connection to it. attn sends the index nowhere; the chief of staff reads your prompts from it, as listed below. Tool calls, their output, `claude -p` and `codex exec` runs are left out; `opencode run` and `agy -p` runs aren't, as attn can't tell them from yours. What a conversation Claude deleted said stays in the index; one you delete in Codex or OpenCode leaves it. `search: off` in `~/.attn/config.yaml` stops this and deletes the index within seconds.
- **It asks once for a star,** after five agents, in the board's status bar, and opens your browser on its GitHub page only if you press `*` (or run the palette's `Star attn on GitHub ↗`). It never checks whether you starred. `ask_star: false` in `~/.attn/config.yaml` turns the ask off.
- **It runs `claude`** for the agents you start with `attn new`; to refresh your usage meters (`claude -p "/usage"`, which makes no model call); and for the chief of staff and the agents it starts for you; and `attn doctor` runs `claude auth status`, reading only whether Claude is signed in and how, never the account. It runs `opencode` for the OpenCode agents you start with it, `opencode service start`, an interrupt of a turn you end, taking back a reply it didn't take, and its version, and, on an ssh host, to ask which providers have an account connected and, where none has, which models it can run (see the operations guide). `attn host add` and `attn doctor --host` ask an OpenCode they find there the same, used here or not. It runs `codex` for the Codex agents you start with it, and `codex app-server` to ask Codex whether it runs attn's hooks; while a board is open, what is used of your limits, which Codex gets from OpenAI; and to put a reply you send with `attn reply` on Codex's queue for that session, or take it back. None of these starts a session. `attn doctor`, and attn on an ssh host, ask Codex whether it is signed in; attn signs it in only on a host, and only when you ask. It runs `agy` for the Antigravity agents you start with it, `agy --version`, on an ssh host `agy login --status`, and `agy login --no-browser` when you ask to sign it in there, and, on a Mac, while a board is open, `agy usage --json`, which asks Google what is used of your limits. `attn usage --refresh` asks about your limits with no board open too. `chief: off` in `~/.attn/config.yaml` turns the chief off.

### What leaves your machine

- **Your agents' own traffic.** Claude Code, OpenCode, Codex, Antigravity and every agent you run talk to their providers as they would without attn. attn doesn't proxy those calls.
- **Checks of your usage limits.** attn has Claude Code, and Codex, and Antigravity on a Mac, once attn's hooks are in them or `config.yaml` names them, ask their own provider how much of your limits is used: about every 10 minutes while a board is open, and when you run `attn usage --refresh`.
- **The chief of staff's own conversation, when you open it or its agents have news.** It is a Claude session like your agents': what you ask it, what it reads of your agents to answer (their cards, prompts and replies, never a tool's output, and with the secrets attn knows taken out), its open tasks and its memory's newest notes go to your Claude plan. It can search the web without asking you: the words of a search go to Claude's web search. It opens no page itself. The agents it starts are Claude sessions too, each beginning from its brief and what you asked, in your words. The chief starts them for what you ask of it, 5 at work at once and 30 a day at most unless you say otherwise. While they work, attn types a line to the chief as one ends its turn, needs something or hasn't moved for hours, a line a minute at most, starting its desk if none runs: each is a turn of the chief's. attn starts no other model run by itself, but for the one below. `chief: off` in `~/.attn/config.yaml` turns the chief off.
- **What you typed in your sessions, once a week, to the chief.** While its desk runs, attn tells the chief to go through your prompts of the last 7 days, from every project and host the search covers, and what you repeated over 90 days, so that it can suggest lessons and library items. Each prompt is cut at 500 characters, without what you pasted, code, and the secrets attn knows; one written some other way isn't caught. They go to your Claude plan, as the rest of its conversation does. `chief: {review: off}` in `~/.attn/config.yaml` stops the weekly one; the chief also reads them when you ask it to. With `search: off` there are none to read.
- **A look for new versions, only if you turn it on.** `attn upgrade --check` asks GitHub which release is the newest; `attn upgrade --daily on` (off by default) has attn ask once a day while a board is open. With Homebrew, attn reads Homebrew's own copy of the formula instead, over no network.
- **Remote hosts, if you add them.** `attn host add` reaches a Linux machine by your ssh and pushes attn's Linux build there. With your OK it puts attn's hooks in Claude's settings there, backed up first, and, if you use them, attn's plugin in OpenCode and Antigravity and its hooks in Codex, and `attn host remove` takes them out. Agents it starts there get that machine's own login environment; nothing of this Mac's environment goes along. Of Claude's, Codex's and Antigravity's sign-ins there, attn reads only whether each is signed in and how, never the account. Asking Antigravity can make its CLI there pass over a keyring that didn't answer for about an hour. An exec host in `hosts:` runs your command to reach another machine; attn's stream is not encrypted by attn, so use SSH or another encrypted transport. An exe.dev host is reached through exe.dev's own CLI over your ssh (`ssh exe.dev`): by itself attn only lists your VMs; it makes, pauses, resumes or removes one only when you run the command, or add a host with `A` in Hosts. For a VM attn made, ssh takes its host key the first time it sees it, into your `known_hosts`, and refuses one that changed; for any other host you accept the key yourself, after attn shows its fingerprint, and one that changed only by typing the host's name, after attn shows both; your `known_hosts` as it was is kept beside it. Where a host asks for a password, a passphrase or a code, ssh asks you in your own terminal: attn never reads, keeps or logs it.

Nothing else leaves. The [operations guide](docs/operations.md#what-attn-reads-and-writes) lists every file attn reads and writes.

Its own state lives in `~/.attn`, your library too: copy `library/` out before you delete that folder. To start over, run `attn daemon uninstall` and `attn daemon stop`, then delete it. **To remove attn,** run `attn uninstall`: it takes out the hooks, the start at login and the daemon, and ends by saying how to remove attn itself and that folder.

## Docs

- [Interface](docs/ui.md): every screen and key.
- [Architecture](docs/architecture.md): how the daemon, the board and the hosts fit together.
- [Operations](docs/operations.md): every setting and file, what attn reads, and what to do when something looks wrong.
- [For agents](docs/agents.md): how a coding agent installs attn and looks after it.

An agent given `attn mcp` reads these docs, as your attn has them, your keys and what `attn doctor` finds, so you can ask it how to do something in attn, or why something didn't happen.

## Status

Early. I use it every day, with fifteen or so agents at a time. Expect rough edges, and please open an issue when you hit one.

## License

Apache License 2.0; see [LICENSE](LICENSE). The Linux builds carry a tmux, whose licences are in [LICENSES-tmux.txt](internal/runtime/tmux/own/LICENSES-tmux.txt).
