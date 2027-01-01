# Interface

This is how the board looks and what every key does. For what attn is and how to install it, see the [README](../README.md).

## The idea

attn spends your attention only where it's needed.

- **One screen at a time.** The board, Agents, Hosts, the chief's view, its memory, Search and your library are the top level, each a key: `1` to `7`. An agent and Archived each open full screen, one level in, and so do a host's agents and its details, and a task of the chief's and its desk. Esc always goes back exactly one step, and from a top-level view to the board.
- **The board on top.** It is broad and quiet: one card per agent, in a column per state, what needs you first. Detail is a key away.
- **Nothing interrupts.** Nothing pops up on its own. Toasts only confirm what you just did, or say why it didn't happen (or hasn't yet: a process attn ended that doesn't exit). No bell.
- **Your terminal stays yours.** Enter takes you into the agent, in its own screen (Claude's, OpenCode's, Codex's), and you answer it there. attn never types into an agent's dialogs.

### Zen and full

Every screen has two views, and `z` switches between them.

- **Zen**, the default, shows the least: no key hints, two-line cards, and the usage line only while some window is at 80% or more.
- **Full** shows every hint, three-line cards and the usage always.

The choice is saved as `view:` in `~/.attn/config.yaml`. Overlays (the palette, the keys, forms, toasts) are the same in both.

## Layout

Every screen has the same bands, top to bottom. This is the board in full, at 120 columns:

```
 ┌┐┼┼┌┐
 └┴└└┘└                                                               claude 5h ▰▰▰▱▱ 61% resets in 2 hrs  7d ▰▰▱▱▱ 34%
 ── 1 board  2 agents  3 hosts  4 chief  5 memory  6 search  7 library ────────────────────────────────────────────────
                                                                                   ~  chief    a  archived →    ?  keys

  ◆ NEEDS YOU             5     ● RUNNING               3     ◌ WAITING               2     ‖ PARKED                2
 ━━━━━━━━━━━━━━━━━━━━━━━━━━━━  ━━━━━━━━━━━━━━━━━━━━━━━━━━━━  ━━━━━━━━━━━━━━━━━━━━━━━━━━━━  ━━━━━━━━━━━━━━━━━━━━━━━━━━━━
  ▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁    ▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁    ▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁    ▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁
 ▕ ◆ M5 weekly digest   14m ▏  ▕ ● ingest pipeline pe… 4h ▏  ▕ ◌ curio M5 review     2h ▏  ▕ ‖ SRE review notes    3d ▏
 ▕   curio                  ▏  ▕   curio                  ▏  ▕   curio                  ▏  ▕   attn                   ▏
 ▕   input needed  ━━━━ 63% ▏  ▕   busy          ━━━━ 88% ▏  ▕   waiting: review    38% ▏  ▕   paused until Mon…  54% ▏
  ▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔    ▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔    ▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔    ▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔
  ▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁    ▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁    ▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁    ▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁
 ▕ ◆ fix token refresh… 32m ▏  ▕ ● bump protos in 4 … 12m ▏  ▕ ◌ deploy atlas       20m ▏  ▕ ‖ flaky test hunt     2d ▏
 ▕   atlas                  ▏  ▕   atlas                  ▏  ▕   atlas                  ▏  ▕   atlas                  ▏
 ▕   permission prompt  41% ▏  ▕   busy          ━━━━ 88% ▏  ▕   waiting until 15:00 5% ▏  ▕   paused · ended         ▏
  ▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔    ▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔    ▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔    ▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔
           ▼ 1 more
 ──────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
  ⏎  go to its iTerm2 tab ↗   d  details →   p  park   w  waiting on…   D  done   X  drop                  z  show less
```

- **The top**, two lines. The `attn` logo at the left. On the right of the first line: the chief of staff's word when it waits on you or has something to tell you (`chief replied`, `chief has a question`, `chief has news`, `chief's prompt needs you`), how many of its proposals wait on you (`◇ 3 proposals`), and, off the board, the count of agents in each state (`◆ 5  ● 3  ◌ 2  ‖ 2`). On the second: your Claude usage, the 5-hour and 7-day windows, with when each resets once it is past 60%, and your Codex and Antigravity limits beside it where those are on (Antigravity's on a Mac). Where both don't fit, the meters go first, then the resets, then all but each one's fullest window.
- **Where you are**, in the faint rule under the top. At the top level, in full, it names the views, each after its key, `1 board  2 agents  3 hosts  4 chief  5 memory  6 search  7 library`, the one you're on lit (in zen, that one alone, without its key); a key of yours shows in place of the default, and a view whose key you unbound shows its name alone; one level in, the path from the view you came from: `board › archived`, `board › agent  fix token refresh race`, `agents › agent  …`, `hosts › box`, `hosts › box › details`, `chief › task  …`, `chief › desk`, `search › conversation  …`, `library › rule  …`. The level you're on is lit.
- **The location bar**, the row under it. On the left, a search you kept (`/atlas · 4 of 12 match`). On the right, in full, the keys that go somewhere (`~ chief`, `a archived →`, `? keys`), or, in an agent's view, where it sits (`agent 2 of 12 on the board`).
- **The body**: the board, or one screen full width, with a 1-cell margin. Agents, Hosts, Archived and the chief's view are in a box, its title and count in its top edge, down to the status bar; there the location bar holds only a search you kept, and `?  keys` is at the status bar's right.
- **The status bar.** On the left, in full, the keys that matter here, the last to go first when they don't fit; one level in, `esc` (the way back) always stays. On the right, `z show more` or `show less`, then a status message when there is one (`⚠ disconnected from the daemon since 14:02:10 · retrying`). All well says nothing.
- **Setup's word,** at the status bar's right on the board, when there is something to do: `hooks off   S setup`, `found Codex   S connect`, `⚠ attn's hooks left Claude Code   S put them back`, or that a new attn is out.
- **Once, a star.** When attn keeps five agents, the first board at rest asks, once ever, in its status bar in place of the keys: `★ 5 agents in — if attn helps, a star helps it: github.com/samsar/attn   * star ↗`. `*` opens attn's repository in your browser; any other key does what it always does, and the ask is gone for good. `ask_star: false` in `config.yaml` turns it off. attn never checks whether you starred.

Under 24 rows the rules go, and where you are moves to the location bar's left. Under 40×8 the board says `attn: window too small`.

### Narrow windows

Under 60 columns, on a phone or in a narrow split, the board shows one column at a time, as wide as the window:

```
 board                               ◇ 3 proposals
 Needs you 5   Running 3   Waiting 2   Parked 2
 ━━━━━━━━━━━───────────────────────────────────
  ▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁▁
 ▕ ◆ M5 weekly digest                     14m ▏
 ▕   input needed                             ▏
  ▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔
  ←→  column   ⏎  transcript →   d  details →
```

- **`←` and `→`** (or `h` and `l`) go to the next column. The strip at the top names all four and how many agents each has.
- **The board stays where you are** when the selected agent goes to another column: the next agent in the list is selected, so you can go down Needs you and answer one after another. From 60 columns the board goes with the agent.
- **Keys pause as that happens.** For a second and a half after the selection moves by itself, keys and taps that would act on the selected agent do nothing, so one meant for the agent that just left never reaches the next. The last line says what moved, `“M5 weekly digest” went to Running`, and whether a key did nothing. Moving, searching and the other views work throughout.
- **Enter opens the transcript** of an agent in a terminal of its own, here or on another host, since bringing that tab forward on your Mac is no use on a phone. `o` still goes to it. An agent attn hosts that is open nowhere else opens here, as in any window, and one in the split beside the board is zoomed.
- **Every card says how long** its agent has been in its state, in zen too, and names its host if it is on another. Under 24 rows a card is two lines with no outline.
- **The top line** has a search you kept, the chief's news, or how old the board is when the daemon is out of reach. The usage has a line of its own while it shows.
- **The last line** has the main keys, in zen too, and what the status bar would warn of.
- **Taps and clicks** work here with no setting: on a column's name to go to it, on a card to select it, and on the selected card for its details. Selecting text then needs ⌥ in iTerm2, or shift in Ghostty. `mouse: off` turns this off.

The tables take the same width: Agents, Hosts and a host's agents, Archived, Search, the Library, the chief's memory, and an agent's Conversations, Events and Background. Each row is one line, and the columns that don't fit it are under the rows, for the row you're on:

```
 agents                                ◆ 9  ● 1
 ╭─ agents (10) ──────────────────────────────╮
 │  ◆ M5 weekly digest                    14m │
 │▌ ◆ why does the token refresh flake o… 24m │
 │  ● ingest pipeline perf                45s │
 │                                            │
 ├────────────────────────────────────────────┤
 │ why does the token refresh flake on CI     │
 │                                            │
 │ now      approve Bash: go test -race ./... │
 │          and then push it all              │
 │ state    ◆ needs you                       │
 │ host     box                               │
 │ folder   atlas-platform-services           │
 ╰────────────────────────────────────────────╯
  ⏎  transcript →   d  details →   esc  board ←
```

- **On a short window** the part under the rows has fewer columns, then one line, then goes.
- **Searching and sorting** work as in any window. The top edge says what the rows are sorted by.
- **A host's dot** is filled while it answers, and has the color of what is wrong on it.
- **Taps and clicks** work as on the board: one selects a row, a second opens it.

Popups take the whole width too:

```
╭─ Waiting on…  M5 weekly digest ──────────────╮
│                                              │
│  ›  1  CI                                    │
│     2  review                                │
│     3  another agent                         │
│     4  quota                                 │
│     5  a time…                               │
│     6  something else…                       │
│                                              │
├──────────────────────────────────────────────┤
│   enter  choose    ↑↓  move     esc  cancel  │
╰──────────────────────────────────────────────╯
```

- **A tap on a row or a field** goes to it. On the row you're on in a list, a second tap chooses it.
- **A tap on a box** ticks it, and one on a choice, such as New agent's machine, chooses it.
- **A tap on the last line** does what its first key or `esc` does. Destroying a machine and trusting a host's new key take their key alone.
- **The commands that pick an agent up** can be selected as text, so that popup takes no taps.

An agent's page has its tabs by name under its title, and the Overview is one column:

```
 board › M5 weekly digest             ◇ 3  ◆ 5
 Overview   Transcript   Chats   Events   Work
 ━━━━━━━━──────────────────────────────────────
 ◆ needs you · approval · 32m

 approve
 ▌ Bash: git push origin feat/digest

 goal
 ▌ Send the digest every Monday, with last
 ▌ week's numbers.

 claude                                 15m ago
 ▌ It passes; pushing needs your approval.
 ▼ 14 more lines
  ⏎  transcript →   ←→  tabs   esc  board ←
```

- **`←` and `→`** go to the next tab, and stop at the ends. The other keys are the same: `1` to `5`, `tab`, and `l` for the Transcript. Chats is Conversations and Work is Background, where the full names don't fit.
- **The Overview scrolls as a whole,** with what the agent runs on at its end. What the agent needs from you comes first. The rest of a long answer is in the Transcript.
- **A long title** is whole at the top of the Overview.
- **The last line** says whether the Transcript is following, and has a search you kept in it.
- **Taps and clicks** work on a tab, on a row, and in the Transcript, where a second tap shows the whole of a tool's output. A swipe or the wheel scrolls.

The chief's view is its cards, as wide as the screen, over the list:

```
 chief  chief has news      ◆ 5  ● 3  ◌ 2  ‖ 2

  For you                1 of 7  ● ○ ○ ○ ○ ○ ○
 ╭─ ◆ DECISION  find the importer's leak ─────╮
 │ Which release should the leak fix go in?   │
 │ The fix is reviewed and tested, and memory │
 │ stays flat for two hours. This release     │
 │ ships today; the next one is two weeks     │
 │ away.                                      │
 │                                            │
 │  1   This release ✓                        │
 │  2   The next one                          │
 │  r   say something else                    │
 │                                            │
 │ ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━ 4 of 5 │
 │ You asked: “fix the flaky import test an…” │
 │ importer · 1h                   waiting 4m │
 ╰────────────────────────────────────────────╯

  The work
   ● fix the flaky import test          2 of 5
   ◌ audit the dependencies                 2h
   ○ write the changelog                   20s
   ○ 読み込みを速くする ⚡                  3m
   ○ bump protos in 4 repos                40m

  1-2  answer   esc  board ←
```

- **The keys are the same:** `1` to `4` and `r` answer the chief, `⏎` goes to the task's agent, or opens its transcript as on the board, `g` opens the task's page, `d` the desk's details.
- **A task's page and the desk's details** are one column, as an agent's Overview is, and scroll as a whole. An earlier desk is a line you can select there.
- **Taps and clicks:** one on an answer gives it. One on a row shows its card; a second, or one on the card, opens the task's page or goes to a proposal's agent. An earlier desk is selected, then asks whether to resume it.

A file of the Library scrolls as a whole, from where it is on disk to its end. A conversation from Search that no agent had says over it which it is and how to go on with it, on one line on a short window.

Crossing 60 columns keeps where you were and what you had selected.

**Hints say where they go.** `→` goes deeper into attn (`d details →`), `←` goes back, `↗` leaves attn for your terminal (`⏎ go to its iTerm2 tab ↗`), and no arrow acts in place.

## Setup and the empty board

The first time, the board opens on its **setup** (`S`, or `Set up attn…` in the palette): a line for each coding agent it found, one for starting at login, and one for looking for new versions. Under them it names the files Enter changes, and `v` shows the exact words for the line selected. `space` ticks or unticks, Enter does what is ticked, `esc` leaves it for later. Nothing is written before Enter. Once done, each line says how it went, and what only you can do is listed under it.

A board with no agents says how to begin: `N` starts one here, and any session you start in a terminal of your own shows up by itself. With no coding agent installed, it says which ones attn works with.

After an upgrade the board opens again by itself, where you were, and says once what is new. **What's new in attn**, in the palette, has the rest.

## The board

### Columns

| Column | State | Means |
|---|---|---|
| `◆ NEEDS YOU` | needs you | It waits on you: an approval, a question, a dialog, an error, or a turn done. |
| `● RUNNING` | running | It works right now, or background work it started goes on. |
| `◌ WAITING` | waiting | It's blocked on something that isn't you (CI, review, another agent, quota, a time), which you set with `w`. |
| `‖ PARKED` | paused | You parked it with `p`: not now. A new turn in it brings it back. |

Needs you lists the most urgent first: approvals, questions and dialogs; then agents attn can't vouch for (`?`, their signals went quiet); then errors and sessions that ended (`✖`); then turns done. Within each, the newest first. The other columns put the longest-waiting first.

Moving between columns never changes an agent's state. Only what happens in the session, or a status you set, does.

### Cards

A full card has three lines inside its outline:

1. The state's glyph, the title (yours, or its harness's; `◇` after it where the chief started the agent), and how long it has been in this state.
2. Its folder. When the board holds agents of more than one harness, the harness comes first (`opencode · proj`). For an agent attn hosts, where it is open at the right: `in a tab`, `in a split`, `in a board` or `detached`. A Codex session whose terminal attn can't tell says `terminal unknown`. An agent on another host names it first: `on vm · in a tab`. While that host's VM sleeps, it names its state instead: `sb1 asleep` (`stopped`, `starting`, `in error`; `missing` in the needs-you color), in full, as a zen card has no such line; the agent's view begins `with sb1, asleep since 10:42:00 · ` in both. Enter opens nothing then, saying so.
3. What's going on (`approve Bash: git push`, `turn done`, `waiting: review`), and how full its context window is (`ctx ━━━━ 63%`).

A zen card has the first line and the third, without the context. The selected card is outlined in its state's color, its title bold. A column shows the cards that fit, with `▲ 3 more` and `▼ 7 more` for the rest, and scrolls to keep the selected one in view. A window too short for a card shows each agent on one line.

Usage numbers and the context gauge are neutral under 60%, yellow from 60%, red from 85%.

### Acting on an agent

The keys on the board act on the selected agent: `p` park, `w` waiting on…, `D` done, `X` drop (it asks first), `u` resume, `e` edit its card. A toast confirms each: `✓ “M5 weekly digest” → paused`.

Done and drop take the agent off the board, to Archived. It comes back by itself when a new turn starts in it. For an agent attn hosts, they also end its process, and `u` resumes it later. While it works, attn asks first.

`e` edits the card: its title, goal, done-when, where it stands, the next step, what it needs from you, decisions and links. Clear the title to get the harness's back.

`N` starts a new agent: pick a folder (those your agents ran in, newest first, or type a path, which is made if nothing is there), and Claude starts there in attn's tmux, as `attn new` does. With hosts in `config.yaml`, `where` picks the host: `tab` to it, then `←`/`→`. The folders are that host's, `~` is its home there, and Claude starts on it. With more than one coding agent installed, `agent` picks which one, in the same way. The picker opens on the host and agent you last started one on (at first this machine and `harnesses: default:`). A line under the folders says what Enter starts and where, and says beforehand when starting OpenCode would replace its running server, or puts attn's plugin in OpenCode, or its hooks in Codex, on a host. Where the host lacks the harness, that line says where to get it. Where Codex there is signed out, Enter signs it in first.

## Going into an agent

**Enter** goes into the selected agent.

- **An agent attn hosts** (one you started with `attn new` or `N`) opens in the board's own terminal, in place of the board, full screen. You're in the agent's own screen, every key going to it. **`ctrl+\`** brings the board back as you left it, the same agent selected. A faint line at the bottom names `ctrl+\`, and, in full, how many others need you and how many attn can't tell of. If the agent is already open in another tab, Enter goes to that tab.
- **A session you started in a tab of your own** brings that tab to the front, in iTerm2, Ghostty, Rex, kitty or WezTerm (see [Terminals](operations.md#terminals)). Elsewhere, a toast says where it is.

Three more keys open an agent outside the board, where the board runs in one of those:

- `o` opens an agent attn hosts in a tab of its own, or goes to the tab it is in.
- `b` opens an agent attn hosts in a split beside the board. The board has one such split, and `b` on another agent switches it there. In Ghostty on Linux it is a window, not a split.
- `s` opens a shell in the agent's folder, beside the board. It works for any agent, ended ones too.

An agent attn hosts is open in one place at a time.

**An agent on another host** that attn started opens the same way, by `ssh -t` to that host, with `ctrl+\` bringing the board back; `o` and `b` open it in a new tab or split each time. One started in a terminal there can be seen on the board but not entered. `s` says how to open a shell there.

To answer an approval or a question, go in, answer in its own prompt, and `ctrl+\` back.

## The agent view

`d` opens the selected agent full screen, on its Overview. `t` opens it on its Transcript. `[` and `]` step to the previous and next agent without going back. Esc or `q` returns to where you came from.

```
  1 Overview   2 Transcript   3 Conversations   4 Events   5 Background
```

`1` to `5`, or `tab` and `shift+tab`, switch tabs. `l` is the Transcript too. The right end of the tab line says what the tab shows (`● following`, `3 conversations · the most recent first`).

- **Overview.** What it is for and how it stands: its goal (or, without one, what you first asked, as `began as`), its state, why, and how long. Then, each under its colored label: what it needs from you and where to answer it, a question its last answer ends with included; the chief's proposals for it, while any are open (`y` accepts the first, `x` declines it); its recap, in short; your last prompt; its last answer, as much as fits; and the background work still running. At the bottom, always in view, the **Runtime** box: model, context, harness and version, which conversation this is, folder, terminal, host, and its process with its CPU and memory. A `transcript` row joins it in the last week before Claude deletes one attn has no copy of. `e` shows and edits the agent's whole card.
- **Transcript.** The current conversation, much as its harness shows it: your prompts, the agent's words, each tool call and its result. It follows new output as it comes. Scrolling up pauses that; `F` or `G` follows again. `t` shows timestamps, and Enter shows the selected tool call's whole output. `/` searches it (see [Inside a transcript](#inside-a-transcript)). Once Claude has deleted the transcript, the tab reads attn's copy, with a line over it: `Claude deleted this transcript Dec 2 · attn's copy, kept Nov 29 · u resumes from it`.
- **Conversations.** Every conversation the agent has had (a `/clear` or a resume starts the next): its number, how it ended, when it began and ended, and its session. Enter opens one's transcript, from attn's copy where Claude has deleted its own.
- **Events.** The agent's history in attn's event log, the newest first: when, its source (`you`, `hook`, `poll`, `timer`), and what happened.
- **Background.** What runs behind its turn: subagents, workflows and their agents, background shell commands, monitors, and background jobs, each with its status, kind, type, when it started and how long it ran. Enter opens one's transcript or output.

The tabs' tables look as the other tables do, without a box of their own: the tab line frames them.

A conversation or a piece of background work opens one level deeper (`board › agent › conversation 4c1e2f3a`). Esc steps back to the tab.

The status bar's keys act on this agent, as on the board: Enter goes into it, and `p`, `w`, `D`, `X`, `u`, `e` work here too.

## Archived

`a` opens the agents off the board: those you marked done or dropped, and those whose session ended. The most recent to leave come first, in a table in a box, as Agents' are, its count in the top edge.

```
 ╭─ archived (5) ─────────────────────────────────────────────────────────────────────────────────────────────────────╮
 │  TITLE                                    HOW IT LEFT                                 FOLDER                  LEFT │
 │▌ fix token refresh race                   ✓ you marked it done · session still open   atlas                14m ago │
 │  meters: each card's context              ✓ you ended its session                     attn                  2h ago │
 │  bump protos in every downstream repo     · you dropped it                            protos                3d ago │
 │  nightly import of the bookmark archive   · its process ended                         curio                 6d ago │
 ╰────────────────────────────────────────────────────────────────────────────────────────────────────────────────────╯
```

Each row says its title, how it left (its glyph in its state's color), its folder, its card's goal and done-when (each a column only while some row has one) and how long ago it left. `session still open` is one you left running. One that attn ended and that hasn't exited after 70 s says that instead, with the command that ends it: `its Claude hasn't exited: kill -9 4242`. A toast says so once as well. On a narrow screen the done-when goes first, then the goal, how long ago and the folder; how it left stays whole, and the title is cut to fit.

`u` brings one back to the board. One whose process ended, attn resumes in its own tmux (`claude --resume`). Where it can't, a panel shows the two commands to run in a terminal. `d` opens an agent's view from here (`board › archived › agent`), and `/` searches the list, and what was said in the agents' conversations (see Search).

## Search

`/` searches the board as you type. Each word, in any case, must be in an agent's title or its folder. Every column narrows to its matches, its header saying how many (`1 of 5`). While you type, the status bar is the search box, with the count at its right.

Enter keeps the search, and it shows at the location bar's left (`/atlas · 4 of 12 match`). `/` edits it again; Esc clears it.

`/` in Archived works the same way, and also searches each agent's goal and done-when, and what was said in its conversations, those before a `/clear` too, on this machine and on your hosts. While an agent was found only by what was said, a SAID column shows the line, the words marked, in place of the goal and done-when. `t` on it opens its transcript at that message, searched for the same words.

### Every conversation

**Search** (`6`, or `Search conversations…` in the palette) finds what was said in every conversation Claude Code, Codex, OpenCode and Antigravity keep, on this machine and on your hosts, and in those Claude has deleted since attn read them. Press `/` to type. Until then the number keys switch views. A conversation is found where one message holds every word, each by its start.

```
 ╭─ search (5 of 133 conversations) ──────────────────────────────────────────────────────────────────────────────────╮
 │  CONVERSATION                  FOLDER      WHEN   WHO        SAID                                          MATCHES │
 │▌ token refresh, safely         atlas    44m ago   you        Make the widget parser tolerate a trailing…         7 │
 │                                                   claude     Done: a trailing comma is fine now, and tw…           │
 │  meters: each card's context   attn      3d ago   subagent   The report: every comma in the fixtures is…         1 │
 │  a comma splice in the styl…   quill     5d ago   you        is this a comma splice?                             2 │
 ╰────────────────────────────────────────────────────────────────────────────────────────────────────────────────────╯
```

The conversations last spoken in come first, each with up to three of its messages: who said it, and the line, the words marked. While any found is on a host, a HOST column says where each is. `↑`/`↓` move as you type, and Enter keeps the search. Then Enter opens the transcript at the message, searched for the same words:

- **An agent's conversation** opens in its agent's view, on the board or archived; `[` and `]` go through the agents found.
- **One attn never knew** opens one level in (`search › conversation`), with the two commands that go on with it in a terminal.
- **One Claude deleted** opens from attn's copy, or, without one, as the prompts and replies the index kept, saying it can't be resumed.
- **One on a host** opens there, or, while attn can't reach the host, as what the index has of it, saying so. A host asleep is searched as attn last read it.

Esc goes back to what was found, then clears the search, then goes to the board. Switching away and back keeps the search and the message selected. Until every conversation is read, on each host too, and with `search: off`, the box says so.

### Inside a transcript

`/` in any transcript searches the whole of it as you type: an agent's, an earlier conversation's, a subagent's, or one opened from Search. A prompt, a reply or a tool call matches where it holds every word, each by its start. You go to the nearest match above where you are, or below with none above, and every match on screen has its words marked, the one you are on in a block of color.

- **`n`** goes down to the next match and **`N`** up to the one before, around the ends, saying so. In a message or an output longer than the screen, they stop at each screen of marks first.
- **The count** says where you are, and how many of the matches are tool calls: `/comma · 3 of 23 · 16 in tool calls`. New ones are counted as they are written, and don't move you.
- **Tool calls are searched whole,** their input and all of their output. The output unfolds while you are on the match. Where the words are past what the transcript shows of an output or a long message, the lines around them come under it, with how many are left out between.
- **Enter** keeps the search, `/` edits it, and **Esc** drops it and goes back to where you were.

A transcript opened from Search, or from Archived where its search found what was said, is searched for those words already, at the message you picked. `n` and `N` go on from it, and Esc goes straight back to what was found.

It reads the transcript, not the index, so it works with `search: off`, for OpenCode's, Codex's and Antigravity's sessions, and for agents on a host whose attn is as new as this.

## The command palette

`:` or `ctrl+k` opens one search over everything you can do from where you are:

- the **actions** on the selected agent, each with its key; one that doesn't apply now is dimmed, saying why;
- the **views**: the board, Archived, the chief's view, its memory, Search, the library, the agent's tabs, the keys, each with the key that goes there;
- every **agent** on the board, and, once you type, the archived ones that match;
- the **themes**, the **mouse** setting and tmux's **status line**.

Before you type, it lists all of them in sections, starting with what you ran lately. Type to narrow it: words match as whole words, the starts of words, or letters in order, and some rows answer to other words too (`archive` finds Done, Drop and Archived; `snooze` finds Waiting on…). `↑`/`↓` move, Enter runs, Esc closes.

In the library, the palette has its actions too: edit or remove the item selected, or add one.

Some actions live only in the palette: **Move into attn** moves a session you started in your own terminal into attn's tmux, **New chief desk** begins a new conversation for the chief, **What's new in attn** says what each release brought, and **Star attn on GitHub ↗** opens attn's repository in your browser.

## The chief of staff

`~` (or `` ` ``) opens the chief of staff's desk: a Claude session attn hosts beside the board, which starts an agent for each thing you ask of it, reads the board, writes its own lines on agents' cards, and proposes what only you change. Ask it for something, or what happened while you were away. It shows in the board's place, as a hosted agent does, starting first if it isn't running, and `ctrl+\` brings the board back.

While the desk waits on you, the top right of every screen says so: `chief replied`, `chief has a question`, `chief needs your OK`. `chief has news` is a line it has for you, which its view shows until you go to the desk (`~`). `chief's prompt needs you`: attn has had something to tell the chief for 5 minutes, and words you didn't send may sit at its prompt, so go there and send them, or anything.

**Tasks.** Ask the chief for three things, and three agents start, each on the board with a title, a goal and what done means, in the chief's words until you write your own. They are agents like any other: step into one, answer it, end it. The chief has 5 at work at once at most, a task past that waiting its turn, and gives 30 tasks a day at most; `chief: agents:` and `chief: starts_a_day:` in `config.yaml` change both.

The chief hears from them: attn types a line at its desk's prompt when one ends its turn, needs something or ends. It answers an agent that asks what your brief to it settles, ends one whose work is done, and brings you what is yours to decide. attn never types there while you are at the desk, or while something you typed sits at its prompt.

**Proposals.** The chief writes where an agent stands, its next step, what it needs from you, its decisions and a goal where you wrote none. What only you change it proposes: a line you wrote, a title, a done-when, or a status (done, drop, waiting on something), with why and the events that show it. Each waits on you: on the agent's Overview, as a card in the chief's view, and counted at the top right of every screen (`◇ 3 proposals`). `y` does what it shows, as you (a status asks what its own key asks: drop asks first, and done on a working Claude asks whether to end it), and `x` declines it. Nothing changes until you accept. Where the list refreshes and another takes the place of the one you were reading (the chief replaced it, or it expired), the next `y` or `x` answers nothing and says so; the one after answers what now shows. After you answer one, only the one that was next to it takes its place without this. One expires once what it would change moves on (you write that line, the agent's status changes, it begins a turn, it leaves the board), or after a day; one you declined isn't proposed again for 7 days.

**Lessons.** As a task ends, the chief may suggest something to keep for future work: a `LESSON` card with the exact words, whether they are yours or the chief's, and where they hold. `y` keeps it, `r` changes the words first, `x` declines it, and it isn't suggested again. Once a week it goes through what you typed in all your sessions, and what you keep saying may come back as a lesson, or as a `FOR YOUR LIBRARY` card: a rule or a workflow, whole, which `y` puts in your library. It may also propose a change to its own instructions, a card with the lines out and in. `d` shows how its tasks went since the last such change and before it, and `u` there takes it back.

The **chief's view** (`4`, or `Chief` in the palette) shows one card at a time, what needs you first, over a list of the work.

```
  For you                                                            1 of 4  ● ○ ○ ○
 ╭─ ◆ DECISION  find the importer's leak ───────────────────────────────────────────╮
 │ Which release should the leak fix go in?                                         │
 │ The fix is reviewed and tested, and memory stays flat for two hours. This        │
 │ release ships today; the next one is two weeks away.                             │
 │                                                                                  │
 │  1   This release   the chief suggests this                                      │
 │  2   The next one                                                                │
 │  r   say something else                                                          │
 │                                                                                  │
 │ ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━ 4 of 5 │
 │                                                                                  │
 │                                                                                  │
 │ You asked: “fix the flaky import test and look into the memory leak”             │
 │ importer · 1h                                                         waiting 4m │
 ╰──────────────────────────────────────────────────────────────────────────────────╯

  The work
   ● running    fix the flaky import test                  ━━━━━━━━━━━━ 2 of 5   38m
   ◌ waiting    audit the dependencies                                            2h
   ○ starting   write the changelog                                              20s
   ○ queued     読み込みを速くする ⚡                                             3m
   ○ queued     bump protos in 4 repos                                           40m

  Finished
   · dark mode for the docs  dropped                                              1d
   ✓ upgrade the linter  merged as #412, with two rules off                       2d
   · upgrade the test runner  called off                                          2d
   ✖ upgrade the formatter  failed: Claude isn't logged in                        2d
   ✓ tidy the scripts                                                             3d

   5 of 5 agents at work: the next task starts as one ends
```

**For you** comes first: a decision the chief wants from you, a line it has for you, an agent that needs an approval or an answer, a task on hold, a proposal. `1 of 4` says how many. On a decision, `1` to `4` give one of the chief's answers, and `r` lets you answer in your own words; the chief gets it as you wrote it. While a decision shows, those numbers answer it and don't switch views: Esc first, then the number.

`↓` goes past those cards into the list: **The work**, then **Finished**. The card shows the row you are on: where the work stands, its steps as its agent ticks them off, and what you asked for; for a finished one, what came of it, what the chief checked, and what nobody did. While you read one, `◆ 2 for you` stays at the card's right, and what comes meanwhile never takes its place: Esc goes back to it.

A task with an agent shows that agent's state, as the board does; `with chief` means its turn ended and the chief is looking at it. Before that it is `queued`, saying what it waits for: a place, or the task before it. `on hold` means the task before it ended without being done, so it won't start by itself. One that ended is `done`, `dropped`, `called off`, or `failed` where no agent could start. Under the list, attn says what news of your tasks the chief hasn't heard yet, and what it waits for.

- **Enter** goes to the task's agent, as it does on the board. For an agent that has ended, it opens the agent's view; for a task with no agent yet, the task's page.
- **`g`** opens the task's page: what you asked, its steps, what it needs from you, where it stands and what comes next, what done means, what its agent runs behind its turn, and what the chief told it; then its folder, harness and model. Enter there goes to the agent, and Esc back to its card.
- **`X`** calls off a task that hasn't started, or drops the agent of one that has. It asks first.
- **`d`** is the desk itself, your conversation with the chief, laid out as an agent's Overview: its state, what you and the chief last said, and what it runs on. **`n`** there begins a new desk, which keeps your open tasks and the chief's notes. Under it are the earlier desks you can still go back to, each with the last thing you asked in it; Enter resumes the one selected, after asking.
- **`~`** opens the desk.

An agent the chief started has `◇` after its title, on its card and in the tables, and its Overview says what `you asked`.

The chief's **Memory** (`5`, or `Memory` in the palette) lists every note, newest first, in a table in a box (`memory (412)`): its date, its scope (you, or a project), who wrote it, and its line. `/` searches them; `x` forgets the one selected, after asking; the foot says what a forget can't reach. Esc goes to the board. Switching away and back keeps its search and the note selected.

`chief: off` in `config.yaml` turns the chief off.

## Agents

**Agents** (`2`, or `Agents` in the palette) lists every agent the board shows, on every host, in one table, in the board's order: what needs you first.

```
 ╭─ agents (12) ──────────────────────────────────────────────────────────────────────────────────────────────────────╮
 │  TITLE                 STATE         HOST    FOLDER      NOW                  HARNESS   MODEL      CONTEXT   SINCE │
 │▌ M5 weekly digest      ◆ needs you   box     curio       input needed         claude    opus 5.5       63%     14m │
 │  token refresh, saf…   ◆ needs you   local   atlas       approve Bash: git…   claude    opus 5.5       41%     32m │
 │  nightly import        ✖ needs you   local   curio       failed               claude    opus 5.5        3%      3h │
 │  design attn           ◆ needs you   local   attn        turn done            claude    opus 5.5       61%      5m │
 │  git-repos-q6          ◆ needs you   local   git-repos   turn done            claude    opus 5.5         –      2h │
 ╰────────────────────────────────────────────────────────────────────────────────────────────────────────────────────╯
```

Each row says its title, its state, its host (while some agent runs off this machine), its folder, what is going on (the card's line), its harness, model and context, how long it has been in its state, and how old it is. On a narrow screen the columns go in a fixed order, age first, then harness, model, host, folder and context; zen keeps the title, state, what is going on and how long. A row takes the board's keys: Enter, `d` (its view, where `[` and `]` step through the table), `t`, `o`, `b`, `s`, the actions and `N`. `/` searches as you type, in the title, folder and host; Enter keeps the search, Esc clears it. Esc goes to the board; switching away and back keeps the agent selected, the search and the sort.

`T`, `W`, `H`, `S`, `A` and `C` sort the table by title, folder (where), host, time in its state, age and context: titles, folders and hosts A to Z, the times and context the longest, oldest and fullest first. The same key again sorts the other way; `0` goes back to the board's order. The sorted column's header says which way (`SINCE↓`); where that column doesn't show (in zen, or on a narrow screen), the box's top edge says it (`agents (12) · by folder ↑`). A host's agents sort the same way, and keep their sort from host to host.

## Hosts

**Hosts** (`3`, or `Hosts` in the palette) lists every host attn holds, this machine (`local`) first, then `config.yaml`'s order, in the words `attn host list` uses:

```
 ╭─ hosts (8) ────────────────────────────────────────────────────────────────────────────────────────────────────────╮
 │  NAME    STATE                    AGENTS                   SYSTEM         LOCATION              STATUS             │
 │▌ local   connected                9 (◆ 4  ● 2  ◌ 1  ‖ 2)   darwin/arm64   this machine              ok                 │
 │  box     connected                2 (◆ 1  ● 1)             linux/amd64    dev@box.example       a gap in its log   │
 │  lab     offline since 10:42:07   1 (◌ 1)                  linux/arm64    ops@lab.example       ssh: connect to h… │
 │  gpu     refused                  0                        linux/amd64    ml@gpu.example        upgrade failed: t… │
 │  edge    upgrading                0                        linux/arm64    pi@edge.example       pushing the build  │
 │  fresh   connected                0                        linux/amd64    me@fresh.example      claude not signed… │
 │  ci      connected                0                        linux/amd64    build@ci.example      no hooks           │
 │  vm      connected                0                        linux/amd64    its command (exec:)   ok                 │
 ╰────────────────────────────────────────────────────────────────────────────────────────────────────────────────────╯
```

AGENTS is the board's agents on the host, the total and each state's count. STATUS is `ok`, or what is wrong in a few words: in the error color what keeps the host from answering, in the needs-you color what you should fix (a login ssh needs you for, a host key that changed, Claude not signed in, no hooks, no tmux that starts agents). A host that doesn't answer is dimmed but for its state and status. In zen the table keeps the name, state, agents and status. Enter on a host shows its agents, as Agents' table has them; `d` shows its details: why something is wrong and the command that fixes it (`attn doctor --host lab`, `N` or `attn host signin fresh`, `attn host add ci --hooks`), then how attn reaches it, its machine, tmux, attn there and its clock, each harness there, its sign-in and attn's hooks in it, its home and the last gap in what attn read of its log. Esc goes back to the hosts, and from them to the board. `N` opens the new agent's picker on the host selected; on a host no agent can start on now (offline, refused, upgrading), a toast says why instead. With no host but this machine, it says how to add one. Switching away and back keeps the host selected.

`A` adds a host: a new machine at a provider (exe.dev), or a Linux machine you reach by ssh, with attn put on it. A form asks for its name, saying as you type what a name can't be, the machine, and whether attn's hooks go in Claude's settings there, with its plugin in OpenCode and its hooks in Codex where you use them; for a new machine, whether it is a standalone VM; for one you reach by ssh, its destination, as `ssh` takes it (an alias in `~/.ssh/config`, `user@host`, or `ssh://user@host:port`), also checked as you type. tab and the arrows go between the fields, ←/→ choose the machine, space ticks, Enter adds the host and Esc closes the form. The board then runs `attn host new` or `attn host add`, and the host's row says each step (`adding 2m`, `waiting for sb3-3fa9c2 to run`, `pushing attn …`) until it connects; `d` shows all the command said. An add that fails stays as a row saying why, and what to do first, and `A` on it tries again, while `X` clears the row. Where ssh doesn't know the host's key yet, the row shows it (`needs you: dev@vm.example's host key is new to ssh: ED25519 SHA256:…`, whole in `d`), and `A` on it trusts that key, as ssh's own `yes` would, and tries again at once: check the fingerprint first. Where you trust that key for another host already, the row says for which. Where the host's key changed, `A` asks as `N` does below. Where ssh needs a password, a passphrase or a code, `A` on the row lets you log in, as `N` does below, and the add goes on. Quitting cuts the add off and says in your terminal where it left the machine.

A host you reach by ssh that asks for a password, your key's passphrase or a one-time code says `needs a login`, and `N` on it logs in: the board hands its terminal to `attn host login`, where ssh asks you itself. attn never reads what you type. Once you are logged in the board comes back to Hosts, and a toast says the host is connected; ctrl+c goes back without logging in. `Log in to box`, in the palette in Hosts, does the same.

A host whose key isn't the one ssh knew says `host key changed`: the machine was rebuilt, or someone is in between. `N` on it fetches the key it has now and shows both, whole. Check the new one against the host's own, then type the host's name to trust it; Enter does nothing until it matches, or in a window too small to show both keys, and Esc leaves everything as it was. attn then replaces the old key in your known hosts file, keeping a copy of it, and connects. `Replace box's host key`, in the palette in Hosts, does the same.

Where Claude isn't signed in on the host, `N` signs it in first: the board hands its terminal to Claude's own sign-in there, as `attn host signin` does. Open the link in your browser and paste the code back, and the board goes on to the picker on that host, if you are still there; ctrl+c goes back to Hosts. Enter in the picker does the same for a host you picked there. `Sign in Claude on fresh`, in the palette in Hosts, signs in and no more. Codex signs in the same way, with a one-time code you type in the browser; Hosts' `N` does it only where no other harness there can start. Where no tmux there can start agents, `N` says that first. After `A` the sign-in comes by itself, then the picker, if you are still on the host it added; if you went on to something else, a toast says what is next (`sb3 connected: N signs Claude in there`).

A machine attn made that no host holds, as a failed or cut-off add leaves one, shows under the hosts as `kept`, since it may bill: `A` on it goes on with it, and `d` names the command that removes it. Removing and taking a host, and `attn doctor --host`, are commands.

On an SSH host you added directly, `X` asks before taking attn off the named destination. This removes its node and `~/.attn` and undoes the hooks attn installed. The machine stays. End hosted sessions there first. The STATUS column also reports signed-out harnesses and OpenCode when it has no model to run.

On an exe.dev host, `p` pauses its VM, keeping its memory, so its agents go on where they were once `u` resumes it. `X` destroys the VM, after asking: its agents end and everything on it goes, transcripts included, so `y` alone is yes. The host's row says what goes on (`pausing 3s`, `exe paused it; waiting for it to be asleep`) and a toast how it ended. Commands on different hosts can run at the same time. Each host's row shows its progress. Wait for that command to finish before starting another on the same host. What can't be done says why and what works instead: a VM attn didn't make takes `attn host destroy --force`. Quitting meanwhile waits for exe.dev to take the pause or the resume, or to finish the destroy, 10 seconds at most, and says in your terminal where the host stands.

An exe.dev host's STATE is its VM's while it isn't running, for how long (`asleep 1h`, faint; `missing` in the needs-you color; `error` in the error color), and LOCATION is where exe.dev says the VM is (`exe sb1-3fa9c2 (lon)`). STATUS says what resumes a sleeping one (`u resumes it`), `provider failing: …` while exe.dev doesn't answer, `missing: exe lists no sb1 since 10:42`, and `exe lists no sbx-3fa9c2` for a VM no list names, whose name in `config.yaml` may be wrong. Its details say whose VM it is (`exe sb1-3fa9c2 (lon) · standalone · attn's`) and what fixes it (`u resumes it, as attn host start sb1 does`, `attn host forget sb1`).

## Your library

The **library** (`7`, or `Library` in the palette) is one place for how you want work done: **rules** for every task, **workflows** for one kind of task, and **notes** on why. Each is a markdown file in `~/.attn/library`.

```
 ╭─ library (4) ──────────────────────────────────────────────────────────────────────────────────────────────────────╮
 │  KIND       TITLE                  ABOUT                                                                   CHANGED │
 │▌ rule       Comments               Prefer none. A comment says why, never what, and is as short as it c…       14h │
 │  rule       Scope                  Do what was asked, and stop there: what you notice besides goes in t…        7h │
 │  workflow   Large feature          One agent plans and hands out the parts, another reviews each; a per…        2d │
 │  note       Success criteria       What can be measured converges: give an agent a way to tell that it …        7d │
 ╰────────────────────────────────────────────────────────────────────────────────────────────────────────────────────╯
```

The rules come first, then the workflows, then the notes, each by title. An item's title is its file's first heading, else its name, and ABOUT its first paragraph.

- **Enter** reads one, full screen. Esc goes back to the list, and from there to the board.
- **`e`** opens it in your editor, `$VISUAL`, else `$EDITOR`, else `vi`, in the board's terminal. The board comes back as you leave it. One with a window of its own ends at once unless told to wait (`code --wait`); the board shows what you save either way.
- **`n`** asks for a kind and a name, then opens your editor on the new file. A space in the name becomes `-`.
- **`/`** finds items by any words in them. Enter keeps the search, and Esc clears it.
- **`X`** removes one, after asking. Its file moves to `~/.attn/library/.removed`.

The files are yours: change, add or delete them with any program, and the board shows it within 2 seconds. A file attn doesn't read, one that is too long or a link, is listed with the reason. attn gives none of it to an agent.

## Keys

Every key here is a default. Run `attn keys`, or ask attn mcp's `keys`, for the keys in use, yours included.

| Key | Where | Does |
|---|---|---|
| `h` `l` `←` `→` | board | Column left, right |
| `j` `k` `↓` `↑` | everywhere | Move down, up; scroll |
| `g` `G` `home` `end` | board, lists | First, last (in the chief's view, `home` alone is first) |
| `ctrl+f` `ctrl+b` `pgdown` `pgup` | Agents, Archived, agent view, keys, chief's view, Memory, Hosts, Search, the library | A page down, up |
| `!` | board | Next agent that needs you |
| `enter` | board, Agents, Archived, agent view | Go into the agent |
| `enter` | Hosts | The host's agents → |
| `o` | anywhere an agent is selected | Open it in a tab ↗ (agents attn hosts) |
| `b` | anywhere an agent is selected | Open it beside the board ↗ (agents attn hosts) |
| `s` | anywhere an agent is selected | Shell beside the board ↗ |
| `d` | board, Agents, Archived | Details: the agent view → |
| `d` | Hosts | The host's details → |
| `d` | chief's view | The desk's details →, the earlier desks with them |
| `t` | board, Agents, Archived | The agent's transcript →, at the message found where Archived's search found one |
| `a` | board | Archived → |
| `1`–`7` | board, Agents, Archived, Hosts, chief's view, Memory, Search, the library | The board, Agents, Hosts, the chief's view, its memory, Search, the library |
| `/` | board, Agents, Archived, Memory, Search, the library, keys, a transcript | Search |
| `n` `N` | a transcript searched | The next match, the one before |
| `S` | board | Setup |
| `N` | board, Agents, Hosts | New agent; in Hosts, on the host selected, logging in to it, asking to replace its key where that changed, or signing in there first where nothing there can start without it |
| `tab` `shift+tab` | popups | The next field, the one before |
| `←` `→` | popups | Change a choice: the host, the agent, a new host's machine |
| `space` | popups | Tick or untick |
| `A` | Hosts | Add a host: a new machine at a provider, or one you reach by ssh |
| `p` | Hosts | Pause the host, an exe.dev VM |
| `u` | Hosts | Resume it |
| `X` | Hosts | Destroy it, after asking |
| `T` `W` `H` `S` `A` `C` | Agents | Sort by title, folder, host, time in its state, age, context; again, the other way |
| `0` | Agents | Back to the board's order |
| `~` `` ` `` | board, chief's view | Chief of staff |
| `p` | anywhere an agent is selected | Park |
| `w` | anywhere an agent is selected | Waiting on… |
| `u` | anywhere an agent is selected | Resume; in Archived, back to the board |
| `u` | the chief's desk page | Take back the last change to the chief's instructions |
| `D` | anywhere an agent is selected | Done |
| `X` | anywhere an agent is selected | Drop (asks first) |
| `e` | anywhere an agent is selected | Edit card |
| `[` `]` | agent view | Previous, next agent |
| `1`–`5` `tab` `shift+tab` | agent view | Its tabs (`2` or `l` for the Transcript) |
| `t` `F` | a transcript | Timestamps; follow again |
| `enter` | a transcript; Conversations; Background; Search | Whole output; open the conversation; open the work; open the transcript at the message |
| `enter` | chief's view | Go to the task's agent (its page → while it has none); fold or open the request; open the proposal's agent; resume the earlier desk (asks first) |
| `space` | chief's view | Fold the request, or open it |
| `g` | chief's view | The task's page → |
| `X` | chief's view | Call off the task, or drop its agent (asks first) |
| `n` | the desk's details | New chief desk |
| `x` | Memory | Forget the note (asks first) |
| `enter` | the library | Read the item → |
| `e` | the library | Open the item in your editor |
| `n` | the library | A new item: its kind and name, then your editor |
| `X` | the library | Remove the item (asks first) |
| `y` `x` | agent view's Overview, chief's view | Accept or decline the chief's proposal |
| `:` `ctrl+k` | everywhere | Command palette |
| `?` | everywhere | Keys |
| `z` | everywhere | Show more or less (zen, full) |
| `q` | everywhere | Quit on the board; back elsewhere (to the board from the chief's view, Memory, Search and the library) |
| `esc` | everywhere | Back one step, close, or clear a search |
| `ctrl+c` | everywhere | Quit |

`esc` and `ctrl+c` are reserved: no binding can take them.

### Rebinding

From the board, `?` lists every key. Select one with `j`/`k`, press `r`, then the new key. A key another binding already has is offered as a swap: `y` swaps the two, `esc` keeps them. `⌫` puts a binding back to its default. Each change is saved in `~/.attn/config.yaml` at once.

To find a key without reading them all, press `/` and type: the keys narrow as you type to the rows whose key, words, section or binding name hold each word (`page`, `ctrl+k`, `archived details`). `↑`/`↓` move among the matches; Enter keeps the search, so `j`/`k`, `r` and `⌫` work on what it found; Esc clears it, and Esc again closes the keys. The pane keeps one size whatever you select, search or rebind.

Or write them yourself, by binding name (the names `attn keys` prints):

```yaml
keys:
  archived: A
  done: ctrl+d
  move_down: [j, down]
  split: []          # no key
```

The board picks up a save within a second, without a restart, and every hint shows your keys. `attn keys check` checks the file and names any problem by its line; `attn keys --free` lists the keys still free in each view. A key may be a character, a named key (`enter`, `tab`, `pgdown`, `f1`…) or ctrl with a letter.

## The mouse

`mouse:` in `config.yaml`, or the palette, sets how the board takes the mouse:

- **`wheel`**, the default: the terminal keeps the mouse, so a drag selects text. The wheel moves and scrolls as the arrow keys do.
- **`on`**: a click selects a card, row or tab, and a click on the selected one opens it. Select text with ⌥-drag in iTerm2, shift-drag in Ghostty.
- **`off`**: the board asks the terminal for nothing, and the terminal does what its own settings say.

## The theme

`theme:` in `config.yaml`, or the palette, sets the colors:

- **`auto`**, the default, asks the terminal for its background and builds every surface just above it, so the board fits whatever theme you use. It follows the terminal when it switches between light and dark.
- **`dark`** and **`light`** set attn's own background while the board runs.

In the palette, moving over a theme previews it. Enter keeps it; Esc puts back the one you had.

Every state has a glyph and a label as well as a color, so color never carries state alone:

| Glyph | State |
|---|---|
| `◆` | needs you |
| `✖` | needs you: an error, or its session ended |
| `●` | running |
| `◌` | waiting |
| `‖` | paused |
| `?` | unknown: its signals went quiet |
| `✓` | done |
| `·` | dropped, or ended |

The accent purple marks where you are, your keys and the edges of forms. It never means a state.

## Outside the board

- **The tab's title** says what needs you, so you can see it from another tab: `attn · 3 need you`, or `attn` with none. In iTerm2 the tab's status says it too.
- **tmux's status line** in an agent attn hosts names `ctrl+\`. `status_line:` in `config.yaml` (`on`, `board` or `off`) says where it shows.

Every setting and file is in [Operations](operations.md). How the board, the daemon and the hosts fit together is in [Architecture](architecture.md).
