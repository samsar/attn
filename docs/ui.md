# Interface

This is how the board looks and what every key does. For what attn is and how to install it, see the [README](../README.md).

## The idea

attn spends your attention only where it's needed.

- **One screen at a time.** The board, the chief's view and its memory are the top level, each a key: `1`, `3` and `4`. An agent and Archived each open full screen, one level in. Esc always goes back exactly one step, and from the chief's view or memory to the board.
- **The board on top.** It is broad and quiet: one card per agent, in a column per state, what needs you first. Detail is a key away.
- **Nothing interrupts.** Nothing pops up on its own. Toasts only confirm what you just did, or say why it didn't happen. No bell.
- **Your terminal stays yours.** Enter takes you into the agent, in Claude's own screen, and you answer it there. attn never types into Claude's dialogs.

### Zen and full

Every screen has two views, and `ctrl+z` switches between them.

- **Zen**, the default, shows the least: no key hints, two-line cards, and the usage line only while some window is at 80% or more.
- **Full** shows every hint, three-line cards and the usage always.

The choice is saved as `view:` in `~/.attn/config.yaml`. Overlays (the palette, the keys, forms, toasts) are the same in both.

## Layout

Every screen has the same bands, top to bottom. This is the board in full, at 120 columns:

```
 ┌┐┼┼┌┐
 └┴└└┘└                                                               claude 5h ▰▰▰▱▱ 61% resets in 2 hrs  7d ▰▰▱▱▱ 34%
 ── board  chief  memory ──────────────────────────────────────────────────────────────────────────────────────────────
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
  ⏎  go to its iTerm2 tab ↗   d  details →   p  park   w  waiting on…   D  done   X  drop             ctrl+z  show less
```

- **The top**, two lines. The `attn` logo at the left. On the right of the first line: the chief of staff's word when it waits on you (`chief replied`, `chief has a question`), and, off the board, the count of agents in each state (`◆ 5  ● 3  ◌ 2  ‖ 2`). On the second: your Claude usage, the 5-hour and 7-day windows, with when each resets once it is past 60%.
- **Where you are**, in the faint rule under the top. At the top level, in full, it names the views, `board  chief  memory`, the one you're on lit (in zen, that one alone); one level in, the path from the view you came from: `board › archived`, `board › agent  fix token refresh race`, `chief › agent  …`. The level you're on is lit.
- **The location bar**, the row under it. On the left, a search you kept (`/atlas · 4 of 12 match`). On the right, in full, the keys that go somewhere (`~ chief`, `a archived →`, `? keys`), or, in an agent's view, where it sits (`agent 2 of 12 on the board`).
- **The body**: the board, or one screen full width, with a 1-cell margin.
- **The status bar.** On the left, in full, the keys that matter here, the last to go first when they don't fit; one level in, `esc` (the way back) always stays. On the right, `ctrl+z show more` or `show less`, then a status message when there is one (`⚠ disconnected from the daemon since 14:02:10 · retrying`). All well says nothing.

Under 24 rows the rules go, and where you are moves to the location bar's left. Under 40×8 the board says `attn: window too small`.

**Hints say where they go.** `→` goes deeper into attn (`d details →`), `←` goes back, `↗` leaves attn for your terminal (`⏎ go to its iTerm2 tab ↗`), and no arrow acts in place.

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

1. The state's glyph, the title (yours, or Claude's), and how long it has been in this state.
2. Its folder. When the board holds agents of more than one harness, the harness comes first (`opencode · proj`). For an agent attn hosts, where it is open at the right: `in a tab`, `in a split`, `in a board` or `detached`. An agent on another host names it first: `on vm · in a tab`.
3. What's going on (`approve Bash: git push`, `turn done`, `waiting: review`), and how full its context window is (`ctx ━━━━ 63%`).

A zen card has the first line and the third, without the context. The selected card is outlined in its state's color, its title bold. A column shows the cards that fit, with `▲ 3 more` and `▼ 7 more` for the rest, and scrolls to keep the selected one in view. A window too short for a card shows each agent on one line.

Usage numbers and the context gauge are neutral under 60%, yellow from 60%, red from 85%.

### Acting on an agent

The keys on the board act on the selected agent: `p` park, `w` waiting on…, `D` done, `X` drop (it asks first), `u` resume, `e` edit its card. A toast confirms each: `✓ “M5 weekly digest” → paused`.

Done and drop take the agent off the board, to Archived. It comes back by itself when a new turn starts in it. For an agent attn hosts, they also end its Claude, and `u` resumes it later. While it works, attn asks first.

`e` edits the card: its title, goal, done-when, where it stands, the next step, what it needs from you, decisions and links. Clear the title to get Claude's back.

`N` starts a new agent: pick a folder (those your agents ran in, newest first, or type a path), and Claude starts there in attn's tmux, as `attn new` does. With hosts in `config.yaml`, `tab` picks the host (`on vm` in the picker's first line): the folders are that host's, `~` is its home there, and Claude starts on it.

## Going into an agent

**Enter** goes into the selected agent.

- **An agent attn hosts** (one you started with `attn new` or `N`) opens in the board's own terminal, in place of the board, full screen. You're in Claude's own screen, every key going to Claude. **`ctrl+\`** brings the board back as you left it, the same agent selected. A faint line at the bottom names `ctrl+\`, and, in full, how many others need you. If the agent is already open in another tab, Enter goes to that tab.
- **A session you started in a tab of your own** brings that tab to the front, in iTerm2, Ghostty or Rex. Elsewhere, a toast says where it is.

Three more keys open an agent outside the board, where the board runs in iTerm2, Ghostty or Rex:

- `o` opens an agent attn hosts in a tab of its own, or goes to the tab it is in.
- `b` opens an agent attn hosts in a split beside the board. The board has one such split, and `b` on another agent switches it there.
- `s` opens a shell in the agent's folder, beside the board. It works for any agent, ended ones too.

An agent attn hosts is open in one place at a time.

**An agent on another host** that attn started opens the same way, by `ssh -t` to that host, with `ctrl+\` bringing the board back; `o` and `b` open it in a new tab or split each time. One started in a terminal there can be seen on the board but not entered. `s` says how to open a shell there.

To answer an approval or a question, go in, answer in Claude's prompt, and `ctrl+\` back.

## The agent view

`d` opens the selected agent full screen, on its Overview. `t` opens it on its Transcript. `[` and `]` step to the previous and next agent without going back. Esc or `q` returns to where you came from.

```
  1 Overview   2 Transcript   3 Conversations   4 Events   5 Background
```

`1` to `5`, or `tab` and `shift+tab`, switch tabs. `l` is the Transcript too. The right end of the tab line says what the tab shows (`● following`, `3 conversations · the most recent first`).

- **Overview.** A header: the state and why, how long, its age, its title, folder, terminal, model and context. Then **Needs you**, while it does: what it asks and where to answer it. Then its **Card**, each field with who wrote it and when (you, or the chief). **Since you looked**: your last prompt, its last words, tool calls, files edited, commits and PRs since you were last in it. **Where** and **Process**: the folder, the terminal and tty, and the processes under it with their CPU and memory. **Session**: its id and which conversation this is.
- **Transcript.** The current conversation as Claude Code shows it: your prompts, Claude's words, each tool call and its result. It follows new output as it comes. Scrolling up pauses that; `F` or `G` follows again. `t` shows timestamps, and Enter shows the selected tool call's whole output.
- **Conversations.** Every conversation the agent has had (a `/clear` or a resume starts the next): when each began and ended, how, and its session. Enter opens one's transcript.
- **Events.** The agent's history in attn's event log, the newest first: when, its source (`you`, `hook`, `poll`, `timer`), and what happened.
- **Background.** What runs behind its turn: subagents, workflows and their agents, background shell commands, monitors, and background jobs. Enter opens one's transcript or output.

A conversation or a piece of background work opens one level deeper (`board › agent › conversation 4c1e2f3a`). Esc steps back to the tab.

The status bar's keys act on this agent, as on the board: Enter goes into it, and `p`, `w`, `D`, `X`, `u`, `e` work here too.

## Archived

`a` opens the agents off the board: those you marked done or dropped, and those whose session ended. The most recent to leave come first.

```
  LEFT        AGENT                                   FOLDER              HOW IT LEFT
 ▌14m ago   ✓ fix token refresh race                  atlas               you marked it done · session still open
  2h ago    ✓ meters: each card's context             attn                you ended its session
  3d ago    · bump protos in every downstream repo    protos              you dropped it
  6d ago    · nightly import of the bookmark archive  curio               its process ended
```

`u` brings one back to the board. One whose process ended, attn resumes in its own tmux (`claude --resume`). Where it can't, a panel shows the two commands to run in a terminal. `d` opens an agent's view from here (`board › archived › agent`), and `/` searches the list.

## Search

`/` searches the board as you type. Each word, in any case, must be in an agent's title or its folder. Every column narrows to its matches, its header saying how many (`1 of 5`). While you type, the status bar is the search box, with the count at its right.

Enter keeps the search, and it shows at the location bar's left (`/atlas · 4 of 12 match`). `/` edits it again; Esc clears it.

`/` in Archived works the same way, and also searches each agent's goal and done-when.

## The command palette

`:` or `ctrl+k` opens one search over everything you can do from where you are:

- the **actions** on the selected agent, each with its key; one that doesn't apply now is dimmed, saying why;
- the **views**: the board, Archived, the chief's view, its memory, the agent's tabs, the keys, each with the key that goes there;
- every **agent** on the board, and, once you type, the archived ones that match;
- the **themes**, the **mouse** setting and tmux's **status line**.

Before you type, it lists all of them in sections, starting with what you ran lately. Type to narrow it: words match as whole words, the starts of words, or letters in order, and some rows answer to other words too (`archive` finds Done, Drop and Archived; `snooze` finds Waiting on…). `↑`/`↓` move, Enter runs, Esc closes.

Some actions live only in the palette: **Move into attn** moves a session you started in your own terminal into attn's tmux, and **New chief desk** begins a new conversation for the chief.

## The chief of staff

`~` (or `` ` ``) opens the chief of staff's desk: a Claude session attn hosts beside the board, which reads the board and can't change anything. Ask it what happened while you were away. It shows in the board's place, as a hosted agent does, starting first if it isn't running, and `ctrl+\` brings the board back.

While the desk waits on you, the top right of every screen says so: `chief replied`, `chief has a question`, `chief needs your OK`.

With errands on, the chief also keeps each agent's card current, in short runs called errands. The **chief's view** (`3`, or `Chief` in the palette) shows the desk's state; when it next changes shift (`shift change  daily · once you're away 6 hours`), when the last began and how it handed off (`last shift  9h ago · you were away 6 hours · handoff 5 lines`), and what memory holds (`memory  412 notes · 3 to merge · merged 10:42`); the earlier desks, up to 10; today's errands and what they cost, the agents it judged stuck, and how to start it. There, `~` opens the desk, `n` begins a new desk, and Enter resumes the selected earlier desk (after asking) or opens the selected errand's agent. When errands pause near your usage limits, the top says why (`◇ paused · 5h at 83%`). Nothing about memory or shift changes shows on the board.

The chief's **Memory** (`4`, or `Memory` in the palette) lists every note, newest first: its date, its scope (you, or a project), who wrote it, and its line. `/` searches them; `x` forgets the one selected, after asking; the foot says what a forget can't reach. Esc goes to the board. Switching away and back keeps its search and the note selected, and the chief's view its selection.

`chief: {errands: on}` in `config.yaml` turns errands on, every kind; `cards` or `memory` turns on one. They are off by default. `chief: off` turns the desk and errands off.

## Keys

Every key here is a default. Run `attn keys` to list the keys in use, yours included.

| Key | Where | Does |
|---|---|---|
| `h` `l` `←` `→` | board | Column left, right |
| `j` `k` `↓` `↑` | everywhere | Move down, up; scroll |
| `g` `G` `home` `end` | board, lists | First, last |
| `ctrl+f` `ctrl+b` `pgdown` `pgup` | Archived, agent view, keys, chief's view, Memory | A page down, up |
| `!` | board | Next agent that needs you |
| `enter` | board, Archived, agent view | Go into the agent |
| `o` | anywhere an agent is selected | Open it in a tab ↗ (agents attn hosts) |
| `b` | anywhere an agent is selected | Open it beside the board ↗ (agents attn hosts) |
| `s` | anywhere an agent is selected | Shell beside the board ↗ |
| `d` | board, Archived | Details: the agent view → |
| `t` | board, Archived | The agent's transcript → |
| `a` | board | Archived → |
| `1` `3` `4` | board, Archived, chief's view, Memory | The board, the chief's view, its memory |
| `/` | board, Archived, Memory | Search |
| `N` | board | New agent |
| `~` `` ` `` | board, chief's view | Chief of staff |
| `p` | anywhere an agent is selected | Park |
| `w` | anywhere an agent is selected | Waiting on… |
| `u` | anywhere an agent is selected | Resume; in Archived, back to the board |
| `D` | anywhere an agent is selected | Done |
| `X` | anywhere an agent is selected | Drop (asks first) |
| `e` | anywhere an agent is selected | Edit card |
| `[` `]` | agent view | Previous, next agent |
| `1`–`5` `tab` `shift+tab` | agent view | Its tabs (`2` or `l` for the Transcript) |
| `t` `F` | a transcript | Timestamps; follow again |
| `enter` | a transcript; Conversations; Background | Whole output; open the conversation; open the work |
| `n` | chief's view | New chief desk |
| `enter` | chief's view | Resume the earlier desk (asks first), or open the errand's agent |
| `x` | Memory | Forget the note (asks first) |
| `:` `ctrl+k` | everywhere | Command palette |
| `?` | everywhere | Keys |
| `ctrl+z` | everywhere | Show more or less (zen, full) |
| `q` | everywhere | Quit on the board; back elsewhere (to the board from the chief's view and Memory) |
| `esc` | everywhere | Back one step, close, or clear a search |
| `ctrl+c` | everywhere | Quit |

`esc` and `ctrl+c` are reserved: no binding can take them.

### Rebinding

From the board, `?` lists every key. Select one with `j`/`k`, press `r`, then the new key. A key another binding already has is offered as a swap. `⌫` puts a binding back to its default. Each change is saved in `~/.attn/config.yaml` at once.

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
