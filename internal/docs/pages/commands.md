# Commands

Every command attn has, as its --help says it: a section each, named as you type it.

## attn

A control plane for your coding agents

```text
attn
```

```text
attn shows every coding agent you run on one board: which need you, and for
how long. With no arguments it opens the board, starting the attn daemon if
none is running. attn setup connects it to your coding agents, and attn docs
says how the rest works.
```

## attn agent

Show an agent, set its status, or edit its card

```text
attn agent <action> <id> [flags]
```

```text
Show the agent with the id attn agents prints, or take an action on it:

  show <id>                          what its view on the board shows
  log <id> [--follow] [--session S]  its conversation, as Claude Code
                                     shows it: the current one, or S
  log <id> --item I [--follow]       a piece of its background work: a
                                     subagent's or workflow agent's
                                     transcript, a command's output, a
                                     job's conversation
  work <id>                          its current conversation's background
                                     work: subagents, workflows, shell
                                     commands, monitors and jobs
  conversations <id>                 every conversation it has had
  events <id> [--limit N]            its newest events in attn's log
  park <id>                          park it ("not now")
  wait <id> --on ci|review|agent|quota
  wait <id> --on time --until T      waiting on a time, back at it
  wait <id> --on other --note TEXT   waiting on something else
  resume <id>                        back to active, while its process
                                     lives; once it has ended, resumes
                                     its conversation in attn's tmux
                                     (claude --resume, opencode
                                     --session, codex resume, agy
                                     --conversation), starts it again
                                     there if its conversation never began,
                                     or, where attn can't, says how to pick
                                     it up
  done <id>, drop <id>               it leaves the board; for one attn
                                     started (attn new), attn ends its
                                     Claude, OpenCode, Codex or agy,
                                     which resume picks up later: at once
                                     while it waits at its prompt; while it
                                     works, only with --end (which stops
                                     an OpenCode turn first), or
                                     --keep-running to leave it running;
                                     the same again on one archived with
                                     it left running (--keep-running
                                     changes nothing then)
  restart <id> [--no-save]           for one attn started, end its Claude
                                     and resume its conversation in the
                                     same run on the Claude installed, once
                                     its turn is done and nothing runs
                                     behind it or asks you anything; it
                                     first asks it to save what it would
                                     keep, unless --no-save
  restart all [--no-save]            the same for every agent attn started
                                     that runs an older Claude
  restart <id> --cancel              call its restart off, until attn ends
                                     its Claude
  move <id>                          for one you started in a terminal of
                                     yours, end its Claude there and resume
                                     its conversation in attn's tmux, with
                                     its arguments, as the same agent, once
                                     its turn is done and nothing runs
                                     behind it or asks you anything; its
                                     tab gets its shell back. An OpenCode
                                     session opens in attn's tmux at once,
                                     and nothing of yours ends
  move <id> --cancel                 call its move off, until attn ends its
                                     Claude
  seen <id>, unread <id>             mark it read or unread
  edit <id> [--title T] [--goal G] [--done-when D] [--stands S]
       [--next-step N] [--needs W] [--decision D]... [--link L]...
                                     write its card, as you, at the
                                     version it reads it at: only what
                                     you name changes, an empty value
                                     clears it, and a list given
                                     replaces the card's

T is a duration from now (90m, 2h) or an RFC 3339 time. --note adds your
words to any wait. A title you give replaces Claude's on the board, until
you clear it. A link is "URL" or "URL its label". show reads its
processes' use, which takes a second, its card with who wrote each
field, and what its conversation says since you last looked. The daemon
lists every action, with its params, at GET /v1/actions.
```

Flags:

```text
      --cancel                 restart, move: call its restart, or its move, off
      --decision stringArray   edit: a decision, again for each; the list replaces its decisions, and --decision "" clears them
      --done-when string       edit: how you'll know it's done; empty clears it
      --end                    done, drop: end the Claude of an agent attn started, also while it works
      --follow                 log: go on printing what is written, until ctrl-c
      --goal string            edit: what it is for; empty clears it
      --item string            log: a piece of its background work, by the id attn agent work prints
      --json                   print the result as JSON
      --keep-running           done, drop: leave the Claude of an agent attn started running
      --limit int              log, events: how many records or events to print (1 to 500; 100 by default)
      --link stringArray       edit: a link, "URL" or "URL its label", again for each; the list replaces its links, and --link "" clears them
      --needs string           edit: what it needs from you; empty clears it
      --next-step string       edit: its next step; empty clears it
      --no-save                restart: without asking it to save what it would keep first
      --note string            your words for what it waits on
      --on string              what it waits on: ci, review, agent, quota, time or other
      --session string         log: the conversation (a session id from attn agent conversations); its current one by default
      --stands string          edit: where it stands, in a line; empty clears it
      --title string           edit: your title for it, in place of Claude's; empty follows Claude's again
      --until string           when it ends by itself: a duration (2h) or an RFC 3339 time
```

## attn agents

List the agents on the board, or the archived ones

```text
attn agents [flags]
```

```text
List the agents on the board, column by column, in attention order.
--plain prints one tab-separated line per agent for scripts: column, glyph,
id, activity, reason (- for none), since, folder, title, detail.
--json prints the board as the API serves it.

--archived lists the agents off the board instead, the most recent to
leave first: those you marked done or dropped, and those whose process
ended. --search narrows them to those whose title, folder, goal or
done-when holds each of its words, or a message of one of whose
conversations does (see attn search), its line below the agent found by it
alone. --plain prints one tab-separated line each: state, glyph, id, how it
left, how long ago, its process (live or ended), its session (- for none),
its folder in full, title. --json prints the view as the API serves it,
goals, done-whens and those lines included. Where conversations can't be
searched, or not all yet, it says why, --plain and --json on stderr.

When attn can't trust what it lists, it still lists it, then exits 3;
--plain and --json also say why on stderr.
```

Flags:

```text
      --archived        list the agents off the board: done, dropped, or ended
      --json            print the board, or the archived agents, as JSON
      --plain           print one tab-separated line per agent
      --search string   with --archived: only those whose title, folder, goal, done-when or conversations hold each of these words
```

## attn attach

Open an agent attn started in this terminal

```text
attn attach <id> [flags]
```

```text
Open an agent attn started (attn new) in this terminal, its screen as it is:
attn's tmux shows it, and ctrl+\ gives the terminal back, the agent running on.
An agent is open in one place: a terminal that showed it lets go of it.
In a split of a tab that shows it, or of one opened with this same command
(iTerm2's ⌘D in a tab or split attn opened runs it again), it opens your
shell instead, in the folder of the agent that tab shows.
<id> is the agent's, as attn agents prints it, or the run id attn new
prints when Claude hadn't listed the run yet; chief opens the chief of
staff's desk, while it runs (attn chief starts it). A session Claude runs in
the background opens in the pane of attn's tmux that shows it, the
session that handed it over; one no such pane shows, claude attach opens
(attn attach says the command). Run from inside attn's own
tmux, it switches to the agent; from inside another tmux, it opens attn's
inside that one. tmux's status line, at the bottom, says it is attn's
tmux, and ctrl+\ to detach (or to close the split, beside a board).
The board's Enter runs it with --board, in the board's own terminal: the
line then says what else needs you, and that ctrl+\ brings the
board back; with --synced, where that terminal draws in synchronized
updates, it holds the board's frame until the agent's, and the agent's
until the board's. config.yaml's status_line says where the line shows:
on (everywhere, the default), board (the board's own terminal alone) or
off.
```

Flags:

```text
      --beside string   the terminal of the board this is the split of, which the board's b opens and switches
      --board           run by the board in its own terminal, which Enter hands over until the agent detaches: a status line says what else needs you
      --synced          with --board, the board's terminal draws in synchronized updates, which hold the board's last frame until the agent's first, and the agent's last until the board's
```

## attn chief

Open the chief of staff's desk in this terminal, starting it first

```text
attn chief [flags]
```

```text
Open the chief of staff's desk in this terminal, as attn attach opens an
agent attn started, starting it first if none runs: a Claude session attn
hosts in its tmux, in its own home ($ATTN_HOME/chief), that reads attn
through attn mcp and starts an agent for each task you give it. It can
search the web, but not run a command or open a page. It reads and writes
files in its home alone, and loads none
of your instruction files, hooks, plugins, skills, MCP servers, claude.ai
connectors or auto memory. It is on no column of the board: the board's
top right says when it waits on you, and its key (~ by default, and `
too) shows it in the board's place. ctrl+\ gives the terminal back,
the desk running on.

The desk resumes its last conversation; --new begins another, ending the
one running once its turn ends (never cutting one, nor leaving a question
or an approval open), its conversation kept. attn keeps the desk current
by itself: when attn's build, its prompt or the Claude installed changes,
it restarts the desk at its next safe point, resuming the same
conversation in the same tmux session, the chief's view saying so. attn
writes its prompt, prompt.md, in its home at each start; yours,
prompt.local.md beside it, comes after it, and attn writes it only where you
accept a change the chief proposes (attn chief instructions); then
the newest notes of its memory, which it keeps across conversations (attn
chief forget forgets them). The first time, Claude asks whether to trust
the desk's folder: answer in the desk. It runs on Claude alone yet, and
needs Claude Code 2.1.304 or later. config.yaml's chief: off stops it
starting (one running runs on until you end it, /exit in the desk). attn
attach chief opens the one running.
```

Flags:

```text
      --new   begin a new conversation, once the desk running ends its turn, where the desk resumes its last one otherwise
```

## attn chief forget

Forget the chief's notes: yours, a project's, or all of them

```text
attn chief forget you|<folder>|--all [flags]
```

```text
Forget the chief of staff's notes whole: yours (you), a project's (its
folder), or every note (--all). Their words leave attn.db and its index,
and the scope's log begins again; the desk's prompt is written again
without them, and the desk reloads at its next safe point. One note at
a time is the Memory view's x, or the chief's own memory_forget, which
Claude asks you about each time.

A forget doesn't reach attn's backups of attn.db until they roll off (7
daily copies, 3 before a change), nor Claude's own transcripts of the
desk's conversations, which are yours as any session's are.
```

Flags:

```text
      --all   forget every note, yours and every project's
```

## attn chief instructions

Show the chief's own instructions, or take back the last change

```text
attn chief instructions [flags]
```

```text
Show your part of the chief of staff's instructions: the file
$ATTN_HOME/chief/prompt.local.md, which comes after attn's own part. You may
edit it at any time. attn writes it only where you accept a change that the
chief proposes, and keeps each version. --undo puts the version before the
last back. The desk goes by them from its next safe point.
```

Flags:

```text
      --undo   put the version before the last change back
```

## attn daemon

Run the attn daemon in the foreground

```text
attn daemon
```

```text
Run the attn daemon in the foreground, logging JSON lines to stderr. Any other
command starts it in the background when none is running, and replaces one
that runs an older build of attn, so you rarely need this. A running daemon
moves to a new build at its path by itself. Stop it with ctrl-c, or attn
daemon stop.
```

## attn daemon install

Start the daemon at login, through launchd or systemd

```text
attn daemon install
```

```text
Have the system start this home's daemon at every login, and again if it
crashes: a launchd agent of yours on macOS, a systemd user service on Linux.
A daemon already running is stopped and handed over to it. It polls the
claude config.yaml names (harnesses: claude: path:), which it reads as it
starts, or else the one this shell finds on its PATH (or ATTN_CLAUDE_BIN),
and Claude's config directory (CLAUDE_CONFIG_DIR, when set). Run it again
after moving either.

On Linux, a service of yours runs while you are signed in, unless lingering is
on for you: attn setup turns it on where you come in over ssh.
```

## attn daemon restart

Restart the daemon as this attn

```text
attn daemon restart
```

```text
Stop this home's daemon, if one runs, and start this attn's in its place.
Where attn daemon install had launchd or systemd start it, that does so
instead, running the attn it was installed with (attn daemon install changes that), even after
attn daemon stop. It refuses, stopping nothing, when attn.db is from a
newer attn than this one.
```

## attn daemon stop

Stop the daemon

```text
attn daemon stop
```

```text
Stop this home's daemon gracefully, and wait for it to exit. The next attn
command starts one again. One that starts at login (attn daemon install)
stays down until then, or until the next login; attn daemon restart starts it
again.
```

## attn daemon uninstall

Stop starting the daemon at login

```text
attn daemon uninstall
```

```text
Remove this home's launchd agent, or its systemd service, which stops the
daemon it runs. The next attn command starts the daemon itself, as before the
install.
```

## attn docs

Read attn's own docs, as this build has them

```text
attn docs [topic] [flags]
```

```text
Print attn's docs, which this attn carries: the README, the operations and
interface pages, the architecture, security, and every command's help.

With no topic, the pages and their sections. A topic is a page (operations), a
section by its id (operations#hooks), read whole, or words to find, the
sections holding every one first:

  attn docs start at login

It needs no daemon and no network. Agents given attn mcp have the same as its
docs tool. --json answers as that does.
```

Flags:

```text
      --json   answer in JSON
```

## attn doctor

Check that attn can see your Claude sessions, and that their hooks reach it

```text
attn doctor [flags]
```

```text
Check what attn depends on, and say how to fix what isn't right: that attn on
your PATH is this one (Claude's hooks run it from there), that its hooks
are installed in Claude's settings, the harnesses attn runs and which is
the default, that claude is found and where from, and, where
OpenCode is installed, its version, its database, and attn's plugin in it with
the servers and TUIs it hears from, and where Codex is, its
version, whether attn can read its sessions, and whether Codex runs attn's
hooks, which doctor asks it (codex app-server, which starts no session),
and where Antigravity is, its version, whether attn can read its
conversations, and attn's plugin in it; how the daemon and the hook events
reaching it are doing, how long Claude keeps a transcript nobody uses and
what attn copies of those it deletes, and the tmux attn new starts agents
in, with attn's own tmux server; whether Claude is signed in (it runs claude auth
status, reading only whether and how); and, where the daemon runs, the
chief of staff (running, off, or why it can't start), and each host in
config.yaml (connected, or its state and why), with its OpenCode, Codex
and Antigravity where this machine's are on: the version, the accounts
connected or the sign-in, and attn's plugin or hooks. It changes nothing,
though on Linux it may unpack attn's own tmux into attn's home, and never
starts the daemon, a tmux server or OpenCode. It exits 1 when something is
broken.

--json answers in JSON instead, {"findings": [{"verdict", "topic",
"text", "fix"}]}, each verdict pass, warn or fail, and fix, where there is
one, the command that puts it right and by whom: anyone, an agent too, or a
person alone. It answers within 9 seconds, a check still waiting by then
saying so, and exits 0 once it has. The daemon runs it so for attn mcp's
doctor.

--host <name> checks a host instead: how attn reaches it, its node's
build and how it is kept, and the last gap in its log, then, for an ssh
host, what the host has for agents, as attn node doctor says there (its
login shell, each tmux, Claude and its sign-in, attn's hooks, git, disk,
OpenCode with its accounts and attn's plugin, and, where this machine's is on,
Codex with its sign-in and attn's hooks, and Antigravity with its sign-in).
It changes nothing there either, but that Antigravity, asked so, notes where
a keyring didn't answer, and then passes it over for about an hour.
```

Flags:

```text
      --host string   check this host, by its name in config.yaml, instead of this machine
      --json          answer in JSON, exiting 0 once answered, as the daemon reads it
```

## attn host

The hosts attn holds beside this machine

```text
attn host
```

```text
The hosts attn holds beside this machine, each named in config.yaml's hosts:,
either with where ssh reaches it, for a Linux host attn puts itself on
(attn host add writes it), with the command whose stdin and stdout reach
attn node dial-stdio there, written by hand, or as a provider's machine
(attn host add <name> exe <machine> and attn host new write them), beside
which ssh: may stand for the provider's way in:

  hosts:
    box:
      ssh: dev@box.exe.xyz
    lab:
      exec: [/usr/local/bin/docker, exec, -i, attn-lab, /opt/attn/attn, node, dial-stdio]
    sb1:
      provider: exe
      machine: sb1-3fa9c2

attn dials a provider's machine only while its provider says it runs, so
it never wakes one by itself; attn host start, pause, stop, destroy and
forget act on one when you say. The daemon reads hosts: as it starts: attn
daemon restart reads it again.
```

## attn host add

Put attn on a Linux host over ssh, and hold it beside this machine

```text
attn host add <name> [ssh <destination> | <provider> <machine>] [flags]
```

```text
Put attn on a Linux host (x86_64 or aarch64) that your ssh reaches, and
hold it beside this machine. The destination is as ssh takes it: an alias of
your ~/.ssh/config, user@host, or ssh://user@host:port. ssh runs in batch
mode: it never asks for a password, a passphrase or a code, so where it
would, attn host login <name> --ssh <destination> logs in first. A host
key ssh doesn't know yet, attn fetches, logging in nowhere, and shows
(ED25519 SHA256:…): in a terminal it asks whether to trust it, as ssh's
own yes would, and --host-key SHA256:… trusts that key alone. Trusted, its
line goes in your known hosts file as ssh writes it. One you trust under
another name already is said to be. A host key that changed is shown beside
the one you trust, and replaced once you type the host's name, or by
--replace-host-key SHA256:… alone (attn host key --help says how).

attn looks at the host, pushes this machine's Linux build for it (attn-linux-
<arch>, beside this attn) into ~/.attn there, checks it, and starts its
node: kept by a systemd user unit where lingering is on, else detached.
Lingering off, it asks to turn it on (--linger answers yes). Once the
node answers, it adds the host to config.yaml and the running daemon.
It asks to put attn's hooks in Claude's settings there, and attn's
plugin in OpenCode and Antigravity and its hooks in Codex where each is
there and on in config.yaml here, so each agent's turn reaches the board
at once (--hooks answers yes; with no terminal the answer is no); attn
host remove takes out exactly what it put in. Codex runs them once you
trust them, which an agent asks as it opens there. Last, it says what
the host has for agents, as attn doctor --host does. Nothing of attn's
goes outside ~/.attn there but lingering, the hooks and the plugin, if
you say so. Run again, it puts right what it finds wrong: for a host
config.yaml names, its name alone will do (attn host add <name>
--hooks).

With a provider and a machine (attn host add box exe box), attn takes a
machine that exists. Over an ssh host config.yaml names, it moves the host
onto the provider, keeping its ssh: and its node: it checks the machine
runs and is the one ssh: reaches (ssh -G, connecting nowhere; --force
skips that), keeps config.yaml as it was in config.yaml.before-provider
(once), reconnects that host, and checks its node is the same, else
puts config.yaml back. attn host add <name> ssh <destination>, its kept
ssh:, puts it back. A new name puts attn on the machine as above, through
the provider's way in.
```

Flags:

```text
      --force                     move the host onto the machine though ssh: doesn't resolve to it
      --hooks                     put attn's hooks in Claude's settings there, and in OpenCode, Codex and Antigravity, without asking
      --host-key string           trust the host's key, new to ssh, where its fingerprint is this one (SHA256:…)
      --linger                    turn lingering on there without asking
      --replace-host-key string   replace the host's key that changed, where the new one's fingerprint is this one (SHA256:…)
```

## attn host destroy

Destroy a provider host's machine, and take the host out of config.yaml

```text
attn host destroy <name> [flags]
```

```text
Destroy a provider host's machine with its provider (exe: rm it), take
the host out of config.yaml and close its connection. Everything on the
machine goes, transcripts included, and its agents end. It asks first
(--yes answers yes). It refuses while agents attn started run there
(--end ends them first) and for a machine attn didn't make, such as one
you moved onto a provider (--force destroys it all the same). With
--machine it destroys that machine or none. One cut off goes on from
where it stopped when run again.
```

Flags:

```text
      --end              end the agents attn started there first; their transcripts go with the machine
      --force            destroy a machine attn didn't make
      --machine string   the machine to destroy, refused where it isn't the host's
      --yes              destroy it without asking
```

## attn host forget

Confirm a provider host's missing machine gone, and forget the host

```text
attn host forget <name> [flags]
```

```text
Confirm a provider host's machine gone, once attn host list shows it
missing (its provider has listed it no more for ten minutes and more):
its agents end, dropped, their notes saying the machine is gone, and the
host leaves config.yaml and the daemon releases it. attn ends no process
there, as it can't reach the machine. It asks first (--yes answers yes).
```

Flags:

```text
      --yes   forget it without asking
```

## attn host key

Show a host's key that changed beside the one you trust, and replace it if you say so

```text
attn host key <name> [flags]
```

```text
Show the key a host has now beside the one you trust, where ssh refuses it
as another: a machine rebuilt under the same name has a new key, and so
does someone in between. Check the new one against the host's own
(ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub there, or what your
provider shows), then type the host's name to trust it in the old one's
place. Any other answer changes nothing. With no terminal, or in one,
--replace-host-key SHA256:… names the new key instead; nothing else
answers.

attn fetches the key with ssh, logging in nowhere, and again as it replaces
it: another than the one shown is refused. It takes that host's lines for
the old key out of the first of your known hosts files, adds the new one's
as ssh writes them, and leaves every other line as it was, with a copy of
the file as it was beside it (known_hosts.attn-<time>, the newest three).
Then the daemon dials the host at once. A key marked revoked, a host with a
certificate authority, and an old key in another file are refused, saying
where to look.

For a host attn doesn't hold yet, attn host add <name> ssh <destination>
asks the same. On the board, N in Hosts does this on a host whose key
changed, and A on an add that failed for one.
```

Flags:

```text
      --replace-host-key string   replace the host's key that changed, where the new one's fingerprint is this one (SHA256:…)
```

## attn host list

List the hosts attn holds, and how each is answering

```text
attn host list [flags]
```

```text
List every host attn holds, this machine (local) first: how attn reaches it,
whether its node answers (connecting, connected, offline since when,
refused), and its node as its handshake says: the machine, its system,
its build, and how far its clock is from this machine's; then how each ssh
host runs, each harness there with its version and whether it is signed
in, why each host that isn't connected isn't, and the last gap in what
attn read of each host's log (what its node logged that attn couldn't
have, and took the view after). Last, each machine attn made with a
provider that no host holds, and both ways on.
--json prints them as the API serves them.
```

Flags:

```text
      --json   print the hosts as JSON
```

## attn host login

Log ssh in to a host that asks for a password or a code, in this terminal

```text
attn host login <name> [flags]
```

```text
Log ssh in to a host that asks you for something: a password, your key's
passphrase, a one-time code. attn's own calls to a host never ask, so a
host that would needs you once: this runs ssh there in this terminal,
where ssh asks you itself. attn never reads, keeps or logs what you type.

The login is attn's for as long as the connection holds: every call of
attn's to the host rides it, and the daemon dials the host at once. Once
the connection to a host that takes a password or a code drops, it needs
you again.

A key whose passphrase you type goes to the ssh agent of this terminal,
unless your ssh config says otherwise (AddKeysToAgent). While that agent
holds it, attn logs in by itself, where the daemon uses the same agent: the
one SSH_AUTH_SOCK named as the daemon started. IdentityAgent in your ssh
config, naming one agent's socket, has both use it.

A host that cuts ssh off for Too many authentication failures is offered
more keys than it allows before it could ask you anything: IdentitiesOnly
yes for it in your ssh config, and the key to use, if any, has ssh offer
that one alone, and --no-keys has this login offer none.

--ssh <destination> logs in to a host attn doesn't hold yet, before attn
host add <name> ssh <destination>, which then asks for nothing. A host key
new to ssh isn't asked about here: attn host add shows it for you to
check. ctrl+c leaves it. On the board, N in Hosts does this on a host that
needs a login, and A on an add that failed for one.
```

Flags:

```text
      --board        run by the board in its own terminal, which it hands over until the login ends
      --no-keys      offer the host none of your keys, so that it asks you
      --ssh string   where ssh reaches a host attn doesn't hold yet
```

## attn host new

Make a machine with a provider, put attn on it, and hold it

```text
attn host new <name> <provider> [--option key=value]... [flags]
```

```text
Make a machine with a provider (exe: exe.dev), named <name>-<6 hex>, as
provider names are global; tag it as this attn's; wait for it to run; put
attn on it as attn host add does, through the provider's way in; and hold
it as <name>. It costs what the provider bills: it refuses past 3 machines
attn made with the provider (attn host destroy one first, or remove one no
host holds, which attn host list names), and only one attn host new makes a
machine with a provider at a time, the next waiting.
A machine its provider reaches by a command, which runs attn's node there,
is held as it is: attn puts nothing there.

exe's options: standalone=true (a standalone VM, billed by the second while
it runs, not for CPU and memory while paused, if your plan allows them),
image, cpu (1 to 32), memory and disk (8GiB), egress (all or
integrations). attn passes none that could carry a credential or run code
it didn't write.

Cut off (ctrl+c) once it asked for the machine, or failed after, it says so
and the machine is kept: run it again to go on with the same one, waking it
where it sleeps. Until then attn host list and Hosts show it. --machine
names the one to go on with: where it is gone, nothing is made.
```

Flags:

```text
      --hooks                put attn's hooks in Claude's settings there, and in OpenCode, Codex and Antigravity, without asking
      --linger               turn lingering on there without asking
      --machine string       go on with this machine, which attn made for <name> before, and make none
      --option stringArray   a provider's option, key=value (exe: standalone=true, image, cpu, memory, disk, egress)
```

## attn host pause

Pause a provider host's machine, keeping what its provider keeps

```text
attn host pause <name>
```

```text
Pause a provider host's machine: exe keeps its memory, so its agents
freeze mid-turn and go on at attn host start. It says how many it
freezes, and asks nothing, since a start undoes it; then waits two
minutes at most for the machine to be asleep.
```

## attn host remove

Take attn off a host, and the host out of config.yaml

```text
attn host remove <name> [flags]
```

```text
Take attn off an ssh host and the host off this machine: its node stops,
lingering goes off if attn turned it on, the hooks attn put in Claude's
settings there come out, as do its plugin in OpenCode and Antigravity and
its hooks in Codex, ~/.attn there is removed, and the host leaves
config.yaml. The daemon releases that host and closes its ssh connection.
Each harness's own files there stay, and any agent in a terminal of yours
there runs on. It refuses while attn's tmux there holds a session, but
waits for one of an agent that attn is ending, 15 seconds at most. It asks
first (--yes answers yes).
--forget takes the host off this machine alone, for one attn can't reach,
saying what stays there. An exec host only leaves config.yaml, as attn
put nothing there. Run again, it finishes a removal cut off.
```

Flags:

```text
      --forget       take it off this machine alone, leaving what attn put there
      --ssh string   only remove the host if it still has this SSH destination
      --yes          remove it without asking
```

## attn host signin

Sign Claude, Codex or Antigravity in on an ssh host, or connect an account in OpenCode there, in this terminal

```text
attn host signin <name> [flags]
```

```text
Sign Claude in on an ssh host: this terminal becomes ssh -t there, running
Claude's own sign-in (claude auth login), the claude attn starts agents
with there, in your login shell's environment; your browser opens the
link it prints, and you paste the code back. Once it exits, the host's
node asks Claude again, so attn host list says signed in at once.
--harness opencode runs OpenCode's own there instead (opencode auth
login), which connects an account in it: which one, it asks. --harness
codex runs Codex's (codex login --device-auth): you open its link on any
machine and type the code it shows, good for 15 minutes. --harness
antigravity runs its own (agy login --no-browser), which goes as Claude's
does, and has agy keep the sign-in in a file there, not in a keyring. Codex
ends the sign-in it has as it begins another, and Antigravity may, so where
either is signed in there, or attn can't tell, attn asks first. attn never
reads or copies a credential. ctrl+c leaves it. N in the board's Hosts does
this first for a harness there that isn't signed in, or an OpenCode with no
model to run; signed in there meanwhile, any but OpenCode is left as it is,
as --if-needed has it.
```

Flags:

```text
      --board            run by the board in its own terminal, which it hands over until the sign-in ends
      --harness string   the harness to sign in: claude, opencode, codex or antigravity (default "claude")
      --if-needed        begin no sign-in where the harness there says it is signed in, or needs none, and exit with status 5
```

## attn host start

Start or wake a provider host's machine

```text
attn host start <name>
```

```text
Start a provider host's machine, or wake it where it sleeps (exe: resume
it), then wait two minutes at most for its node to be connected. The
daemon never wakes a machine by itself.
```

## attn host stop

Stop a provider host's machine

```text
attn host stop <name>
```

```text
Stop a provider host's machine, where its provider can, then wait two
minutes at most for it to be stopped. exe can't stop a machine: attn
host pause keeps its memory.
```

## attn host take

Follow a host's node another attn follows, from this machine

```text
attn host take <name> [ssh <destination>] [flags]
```

```text
Follow a host's node that another attn (another Mac's, or another home's)
follows: attn stops that node and removes its log, so the other attn
loses what it hadn't read, then goes on as attn host add does. The host
is the one config.yaml names, or a new one given as add takes it. It asks
first (--yes answers yes). A host key ssh doesn't know yet, or one that
changed, is asked about as add asks, which --yes doesn't answer: --host-key
and --replace-host-key do.
```

Flags:

```text
      --hooks                     put attn's hooks in Claude's settings there, and in OpenCode, Codex and Antigravity, without asking
      --host-key string           trust the host's key, new to ssh, where its fingerprint is this one (SHA256:…)
      --linger                    turn lingering on there without asking
      --replace-host-key string   replace the host's key that changed, where the new one's fingerprint is this one (SHA256:…)
      --yes                       take it without asking
```

## attn install

Install attn into Claude Code, OpenCode, Codex and Antigravity, those installed here

```text
attn install
```

## attn install hooks

Have Claude Code, OpenCode, Codex and Antigravity tell attn what each session does

```text
attn install hooks
```

```text
Add attn's hooks to Claude Code's user settings (settings.json, in
CLAUDE_CONFIG_DIR or ~/.claude): each runs this attn by the absolute path it
has on your PATH, so no session's PATH can choose another attn. Every other
key and hook in the file stays as it was, the file is backed up into the
attn home first, and it is replaced whole, only if Claude hasn't rewritten
it meanwhile. Running sessions pick the hooks up by themselves.
attn uninstall hooks takes them out exactly.

It does so in each of the four that is installed, unless config.yaml turns
it off (harnesses: codex: enabled: false).

For OpenCode, it writes attn's plugin into OpenCode's config folder (plugins/attn, in
OPENCODE_CONFIG_DIR or ~/.config/opencode): a folder of attn's alone,
whose two files run attn hook opencode by this attn's path. OpenCode's
server loads it at once; each TUI at its next start.

For Codex, it adds attn's hooks to its hooks.json (in CODEX_HOME or ~/.codex), after every
other hook there. Codex runs none of them until you say it may: run codex,
then /hooks, and trust attn's.

For Antigravity, it writes attn's plugin into its CLI's home
(~/.gemini/config/plugins/attn), a folder of attn's alone. It needs agy
1.6.3 or later, run once. A session takes it up from its next prompt.
```

## attn keys

List the board's keys, view by view, yours from config.yaml marked

```text
attn keys [flags]
```

```text
List every key the board takes, view by view: the board, Archived, an agent's
view, and the keys (?). Each binding is named as config.yaml's keys: names it,
and keys of yours are marked, with their defaults. A key bound twice in one
view is marked; then the mouse (config.yaml's mouse:, wheel by default), the
theme (theme:, auto by default), where tmux's status line shows in the
terminals showing the agents attn hosts (status_line:, on by default) and how
much the board's screens show (view:, zen by default); and
when config.yaml, as saved, has problems, they are listed: the keys and
settings shown are then the ones attn last read well. --free lists, instead, the keys still free in each view.
--plain prints one tab-separated line per key: view, key, name, and yours,
default or always (a reserved key); with --free, view and key. --json prints
them as the API serves them.

Change them in config.yaml, in the attn home:

  keys:
    archived: A
    done: ctrl+d
    move_down: [j, down]
  mouse: wheel       # or on, or off
  theme: auto        # or dark, or light
  status_line: on    # or board (the board's own terminal alone), or off
  view: zen          # or full (every hint, three-line cards, the usage always)

or from the board: its keys (?), select one, press r, then the new key; its
command palette (: or ctrl+k) for the mouse, the theme and the status line;
its zen key (z) for the view.
attn keys check checks a file without loading it.
```

Flags:

```text
      --free    list the keys still free in each view
      --json    print the keys as JSON
      --plain   print one tab-separated line per key
```

## attn keys check

Check a config.yaml without loading it: every problem, with its line

```text
attn keys check [file]
```

```text
Check a config.yaml's keys and settings without loading them: file, or the attn
home's config.yaml. Every problem is printed as file:line:column: problem, the
way compilers say them, so an editor can go to it: YAML attn can't read, a
name attn doesn't have, a key it doesn't take, a reserved key (ctrl+c always
quits, esc always goes back), a key bound twice in one view, a mouse other
than wheel, on or off, a theme other than auto, dark or light, a
status_line other than on, board or off, a view other than zen or full, and
a harnesses: that names a harness attn doesn't run, or a path that isn't
absolute. It exits 1 on any. It never starts the daemon, which reloads the
home's file itself as you save it (and takes harnesses: at attn daemon
restart).
```

## attn library

Your rules, workflows and notes, as files

```text
attn library
```

```text
The library is one place for how you want work done: rules for every task,
workflows for one kind of task, and notes on why. Each is a markdown file in
~/.attn/library's rules, workflows or notes folder: change them there as you
like, and attn reads them as they are. The board shows them on 7.

An item's title is its file's first heading. They are plain text: keep
passwords, keys and tokens out of them.
```

## attn library add

Add an item, from a file or stdin

```text
attn library add <kind> <name> [flags]
```

```text
Add an item: a rule, workflow or note. Its text is what is on stdin, or in
--file, which attn copies. It never replaces an item: attn library edit changes
one.

A name is letters, digits, - and _, 64 at most, and a text 64 KiB at most. Keep
passwords, keys and tokens out of it.
```

Flags:

```text
      --file string   the file whose text to add, instead of stdin
```

## attn library edit

Open an item in your editor

```text
attn library edit <kind> <name>
```

```text
Open an item's file in your editor: $VISUAL, else $EDITOR, else vi. Either can
hold arguments, as in "code --wait".
```

## attn library list

List what is in the library

```text
attn library list [flags]
```

```text
List what is in the library: the rules, then the workflows, then the notes,
each by title. A file attn doesn't read is listed with the reason.

--search keeps those that hold each of its words, in any case. --json prints
them as the API serves them.
```

Flags:

```text
      --json            print the library as JSON
      --search string   only those that hold each of these words
```

## attn library remove

Take an item out of the library

```text
attn library remove <kind> <name> [flags]
```

```text
Take an item out of the library. It asks first, and --yes answers it. The file
isn't deleted: it moves to ~/.attn/library/.removed, where it stays until you
delete it.
```

Flags:

```text
      --yes   don't ask first
```

## attn library show

Print one item

```text
attn library show <kind> <name> [flags]
```

```text
Print one item's text, as its file has it. The kind is rule, workflow or note.

--json prints it with its title, its file and its version, as the API serves
it.
```

Flags:

```text
      --json   print the item as JSON
```

## attn mcp

Serve attn's read tools to an MCP client, on stdin and stdout

```text
attn mcp [flags]
```

```text
Serve attn to an MCP client (Claude Code, OpenCode, Codex, any other) on
stdin and stdout, for the client to start: tools that read the board, the
archived agents, an agent, its events, its background work and its
transcript (prompts and replies, and a line per tool call, never a tool's
output), your usage and attn's status; and tools that explain attn: docs
(attn's own docs, of this build, by section, searched by words), keys
(your keys as they are now, and how to rebind one), doctor (what attn
doctor finds as the daemon runs it, and each host as attn holds it) and
api (the API's operations, from this build's spec). None of them changes
anything.
It starts the attn daemon if none is running as it starts, as every
command does; if the daemon stops later, each tool call is an error
until it answers again. It writes nothing on stdout but the protocol.

The tools are the daemon's: attn mcp relays each call to it, and when a
new build of attn brings other tools, the daemon the next attn command
starts serves them, and attn mcp tells its client within seconds
(notifications/tools/list_changed), the session going on. A daemon that
doesn't serve them, another attn's left running, gets this attn's own
tools served instead, which change only when the session restarts; so
does one that doesn't answer within 10 s as it starts. attn mcp says so
on stderr, and attn status names it once a daemon of another build
hears it.

Give the client attn's absolute path (command -v attn) as the command,
mcp as its argument. Claude Code, for this project or, with --scope user,
for all of them:
  claude mcp add attn -- /path/to/attn mcp
or for one session:
  claude --mcp-config '{"mcpServers":{"attn":{"command":"/path/to/attn","args":["mcp"]}}}'
OpenCode, an entry under "mcp" in its config (~/.config/opencode/opencode.jsonc):
  "attn": {"type": "local", "command": ["/path/to/attn", "mcp"]}
Codex, for every session of yours:
  codex mcp add attn -- /path/to/attn mcp
With ATTN_HOME set, give the client it too (claude mcp add -e ATTN_HOME=…;
OpenCode's "environment"; codex mcp add --env ATTN_HOME=…). attn writes
no client's config.

The chief of staff's desk (attn chief) runs it as attn mcp --as chief,
which says so with every request: the daemon serves it the chief's
tools, and its log names the chief beside attn-mcp. It gets the same
reads, its memory's tools beside them (memory_wake, memory_recall,
memory_note and memory_forget), its change tools (write_card, propose
and proposals) and those of its tasks (tasks, start_task, message_agent,
end_task, leave_alone and tell_person), which no other attn mcp serves.

An agent the chief starts gets one of its own, for its session alone, as
attn mcp --as task:<id>, the task's id: the reads, and card, which writes
the agent's own card and no other.
```

Flags:

```text
      --as string   whom it serves, which chooses its tools and names it in the daemon's log: chief, for the chief of staff's desk, or task:<id>, for the agent of that task of its
```

## attn new

Start Claude, OpenCode, Codex or Antigravity in attn's own tmux, as an agent attn hosts

```text
attn new [dir] [-- harness args] [flags]
```

```text
Start Claude (or --harness opencode, codex or antigravity, or
config.yaml's harnesses: default:) in dir (this directory by default),
with the arguments after --, in attn's own tmux, as an agent attn hosts: it
shows on the board within a second or two, and runs on when you quit attn or
restart the daemon; should attn's tmux stop (your machine restarts), attn resumes
its conversation there.
attn attach <id> opens it in a terminal, and ctrl+\ gives the terminal
back. The harness gets this shell's environment, less what names this
terminal, and is the one the daemon polls (ATTN_CLAUDE_BIN, config.yaml's
harnesses: claude: path:, or claude on its PATH; for OpenCode,
ATTN_OPENCODE_BIN, harnesses: opencode: path:, or opencode on its PATH; for
Codex, ATTN_CODEX_BIN, harnesses: codex: path:, or codex on its PATH; for
Antigravity, ATTN_AGY_BIN, harnesses: antigravity: path:, or agy on its PATH).
It needs tmux 3.5 or later (brew install tmux).

OpenCode starts on a session attn names, its tabs off, its shared server
started first; it needs attn's
plugin in OpenCode (attn install hooks). attn chooses the session and the
folder: OpenCode takes --auto and, to give a prompt, --prompt, and
nothing else.

Codex starts with --no-daemon, so that its session runs in its own process,
and doesn't ask about an update first. It takes a prompt and its own options but for those that choose the
session, the folder or a server, and any attn doesn't know. Where Codex asks
something before it opens (whether to trust the folder), its card says so.

Antigravity starts with --no-server, so that its session runs in its own
process. It takes a prompt
with -i and its own options but for those that choose the session, a server,
its log or its home, and any attn doesn't know. Where it asks whether to
trust the folder, its card says turn done: open it to answer.

--host <name> starts it on that host instead, in attn's tmux there, in
the host's own login shell's environment (nothing of this shell's goes
along), its claude, opencode, codex or agy the one that shell finds: --dir
names the folder there, absolute or from ~ (that host's home). OpenCode there
needs attn's plugin in it: where it isn't, a terminal asks to put it in
(--hooks answers yes), and attn host remove takes it out. Codex there
starts without attn's hooks too, its card then slower to change: where they
aren't in it, a terminal asks to put them in first (--hooks answers yes),
and Codex asks you to trust them as the agent opens.
```

Flags:

```text
      --dir string       the folder to start it in; on a host, absolute or from ~
      --harness string   the harness to start, by its id (claude, opencode, codex, antigravity); config.yaml's default when absent
      --hooks            on a host, first put attn's hooks in the harness there, where they aren't, without asking
      --host string      start it on this host, by its name in config.yaml
      --json             print the run, and its agent, as the API serves them
```

## attn node

Serve this machine's agents to attn on a Mac, over a stream

```text
attn node
```

```text
A node serves the agents on its machine (the sessions of Claude, and of
OpenCode, Codex and Antigravity where the Mac takes them, and attn's tmux)
to attn on a Mac, whose config.yaml names the machine as a host. The Mac
reaches it over ssh, where attn host add put attn in ~/.attn, or through the
host's exec: command, either running attn node dial-stdio here; that starts
attn node serve where none runs. They act on this home: ATTN_HOME, else
~/.attn, never one a daemon serves.
```

## attn node dial-stdio

Carry this home's node over stdin and stdout, starting it if none runs

```text
attn node dial-stdio
```

```text
Connect stdin and stdout to this home's node, starting attn node serve
where none answers, then copy bytes both ways until either side closes.
Where the user's systemd manager lingers and answers, the node runs as
the transient unit attn-node.service, restarted if it fails; elsewhere it
runs detached. Either way it runs in your login shell's PATH, as a
terminal's, not the ssh session's. A Mac's attn runs it over ssh, or through a host's exec:
command (docker exec -i), and speaks /node/v0 over it. Before the stream
it writes one line, "attn dial-stdio"; nothing else goes to stdout. Why
it failed goes to stderr, with the last lines of the node's log. The node
outlives it.
```

## attn node doctor

Check what this host has for agents (attn doctor --host runs it)

```text
attn node doctor [flags]
```

```text
Check what this host has for the agents attn starts here, in your login
shell's environment, as they start in it: the system, its CPUs and memory
(Claude asks for 4 GB), the login shell, each tmux on its PATH with its
version and the one attn uses (3.5 or later, else attn's own; replies
need 3.7), Claude and whether it is signed in, attn's hooks in its
settings, git, free space in your home, how systemd keeps the node, and
OpenCode, where it is there: its version, the accounts connected in it,
and attn's plugin in its config. --with adds another harness, by its id:
where it is, whether it is signed in, and how attn's hooks stand in it;
one attn here doesn't know is passed over. attn doctor --host runs it over
ssh; --host names the host as the Mac does, for the commands it says to
run there. --json answers in JSON. It changes nothing outside attn's home,
where it unpacks attn's own tmux if the host needs it, but that Antigravity,
asked whether it is signed in, notes in its own home where a keyring didn't
answer, and then passes it over for about an hour. It refuses on a Mac
and in a daemon's home.
```

Flags:

```text
      --host string   this host's name on the Mac, for the commands it says to run
      --json          answer in JSON, as attn doctor --host reads it
      --with id       another harness to check, by its id
```

## attn node hooks

Put attn's hooks in the harnesses here, or take them out (attn host add and remove run it)

```text
attn node hooks
```

```text
Put attn's hooks in the settings of the Claude your login shell runs here
(settings.json, in its CLAUDE_CONFIG_DIR or ~/.claude), and attn's plugin
in the OpenCode it runs, where it runs one (plugins/attn in OpenCode's
config folder), or take them out, as attn on a Mac runs it over ssh when
you say yes to attn host add, and again at attn host remove. Each hook,
and the plugin, runs this home's bin/attn by its absolute path. Claude's
file is backed up into the home first and replaced whole, only if Claude
hasn't rewritten it meanwhile; every other key and hook stays as it was.
Hooks of attn's there already that attn didn't put there are left alone,
as someone else's, as is a plugins/attn with files attn didn't write, and
uninstall takes out only what attn put there. node/install.json records
which. --with does the same for another harness attn knows (codex: attn's
hooks in its hooks.json, after the others there), whose part of the answer
is under its id; uninstall passes over one attn here doesn't know. It
answers in JSON, and refuses on a Mac and in a daemon's home.
```

Flags:

```text
      --claude    Claude's hooks alone, and any that --with names, not OpenCode's plugin
      --with id   another harness's hooks too, by its id
```

## attn node hooks install

Put attn's hooks in Claude's settings here, its plugin in OpenCode, and what --with names

```text
attn node hooks install
```

## attn node hooks status

Say how attn's hooks stand here, changing nothing

```text
attn node hooks status
```

## attn node hooks uninstall

Take what attn put in Claude's settings, OpenCode and what --with names here out

```text
attn node hooks uninstall
```

## attn node install

Make this build the home's current one (attn host add runs it)

```text
attn node install [flags]
```

```text
Make the build this attn runs from, ~/.attn/builds/<name>/attn, the home's
current one, as attn on a Mac runs it over ssh once it has pushed the
build: bin/attn is swapped to it, the node of another build is stopped
(the next dial starts this one), builds other than this one and the one
before are pruned unless a process runs them, and node/install.json
records what attn did here beyond the home. --linger turns lingering on,
where your account may, so systemd keeps the node without a login.
It refuses a node of another attn's (one its log follows, else the one
that installed it); --take stops that node and removes its log. It
answers in JSON, and refuses on a Mac and in a daemon's home.
```

Flags:

```text
      --attn string    the id of the attn installing it
      --build string   the SHA-256 of the build to make current, which this attn must be
      --linger         turn lingering on, where your account may
      --take           stop a node of another attn's, and remove its log
```

## attn node serve

Serve this home's node on its socket until SIGTERM

```text
attn node serve
```

```text
Serve this home's node on node.sock in the home (mode 0600, no TCP port),
logging JSON lines to logs/node.log, for attn node dial-stdio to carry to
the Mac: one node a home, and never in a home a daemon serves, nor a
daemon in one it serves. It runs until SIGTERM, its tmux and agents
running on. attn node dial-stdio starts it where none runs, so you rarely
need this; curl --unix-socket node.sock http://node/node/v0/hello shows
its handshake.
```

## attn node sign-in

Sign a harness in here, or connect an account in OpenCode, in this terminal (attn host signin runs it over ssh -t)

```text
attn node sign-in <claude|opencode|codex|antigravity> [flags]
```

```text
Run a harness's own sign-in here, in this terminal: claude auth login,
codex login --device-auth, agy login --no-browser, or opencode auth login,
which connects an account in OpenCode. It is the one your login shell finds,
which the node starts agents with, in that shell's environment. Codex ends
the sign-in it has as it begins another, and Antigravity may, so where
either is signed in, or attn can't tell, attn asks first. --if-needed
begins none, and asks nothing, where the harness says it is signed in, or
needs no sign-in, and exits with status 5. Once it exits, the node asks the
harness again whether it is signed in, or which accounts it has connected,
so the Mac sees it at once. attn host signin runs it over ssh -t. attn never
reads or copies a credential.
```

Flags:

```text
      --if-needed   begin no sign-in where the harness says it is signed in, or needs none
```

## attn reply

Send a reply to an agent attn hosts, and wait for it to be taken

```text
attn reply <id> <text|-> [flags]
```

```text
Type text at the prompt of agent <id>, one attn started (attn new), as you
would there, then wait for Claude to say it took it, which attn's hooks
report. - reads the text from stdin, 8 KiB at most; line breaks and tabs
are kept. Only while the agent waits at its prompt with no dialog open, no
terminal shows it (attn attach), and attn's hooks are installed. It is
bound to the turn the agent is on as you run this, or --turn's (from attn
agent show --json), and refused once the agent has moved on. Text that
begins with ! or /, which Claude runs as a shell command or a slash
command, needs --command; Claude doesn't say when it takes a command.

To a Codex or an OpenCode agent, attn puts the text on the queue the harness
keeps for the session rather than type it, whether or not a terminal shows
the agent. OpenCode takes it at once, and Codex looks there every 10 s; what
isn't taken in 30 s, attn takes back. A queue takes words, not commands, and
Codex takes nothing from it after a turn you interrupted, until you prompt it
in its session. For an agent on a host, the attn there does this, also while
the host is out of reach, and says how it ended once the host answers.

attn never sends a reply twice. It exits 0 once the reply was taken, and 1
otherwise, saying why, or that it still waits, which attn agent events <id>
follows.
```

Flags:

```text
      --command       send text that begins with ! or / as the command Claude takes it for
      --json          print the reply's operation, once it has ended, as the API serves it
      --turn string   the turn the reply answers, the agent's turn from attn agent show --json; the one it is on by default
```

## attn search

Find conversations by what was said in them

```text
attn search <words> [flags]
```

```text
Find conversations by what was said in them: your prompts, the agent's
replies, and the report of each subagent it ran. attn searches every
conversation Claude Code keeps, and Codex, OpenCode and Antigravity where they
are on, on this machine and on your hosts, whether or not attn ran it, and those
Claude deleted since attn read them; not claude -p's, codex exec's, nor the chief
of staff's. Tool calls and their output aren't searched. A host attn isn't
connected to is searched as attn last read it.

A conversation is found where one message holds every word, each by its
start, whatever the case and accents. The 50 last spoken in are listed, the
latest first, each with up to three of its messages and, below them, the
agent to open (attn agent log <id> --session <session>), or for one on this
machine that attn never knew, the commands that resume it, where attn knows
them. attn runs neither. One that was deleted, with no copy in attn's home, says
it can't be resumed.

--json prints what was found as the API serves it.

--rebuild deletes the index and builds it again in the background from the
transcripts there are, those on a host once attn is connected to it. What was
said in conversations with no transcript or copy left is lost with it, and so
are subagents' reports in those attn has only a copy of, so it says how many the
first are and asks first; --yes answers it.

search: off in config.yaml deletes the index and stops searching.
```

Flags:

```text
      --json      print what was found as JSON
      --rebuild   delete the index and build it again from the transcripts there are
      --yes       with --rebuild: don't ask first
```

## attn setup

Connect attn to your coding agents, and start it at login

```text
attn setup [flags]
```

```text
Find the coding agents' CLIs installed here (Claude Code, OpenCode, Codex and
Antigravity), put attn's hooks in each, so attn knows the moment one needs
you, and start attn at login, so your agents come back after a restart.

--plan says what it found and each file it would change, and changes nothing.
--yes does it without asking. With no flag, in a terminal, the board opens on
its setup, where you choose; elsewhere attn setup is --plan: it never waits
for an answer. It is safe to run
again: what is in place stays as it is, and a part that fails leaves the
others done.

--only names the CLIs attn's hooks go in; --no-login leaves out starting at
login. --mcp gives a CLI attn's tools too (attn mcp), which let a session ask
attn what your agents do: claude and codex take it, by their own mcp add.
--daily has attn ask GitHub once a day whether there is a newer version, which
it then says on the board; Homebrew and other package managers bring attn's
upgrades themselves.

--json answers in JSON: the CLIs found, each step and how it stands (todo,
in_place, done, failed, waits, left_out), and under needs_human what only a
person can do, such as trusting attn's hooks in Codex or signing in. It exits
1 when a step failed.

A sandbox that keeps commands from your home folder keeps attn setup from it
too: run it outside. attn uninstall takes all of it out.
```

Flags:

```text
      --daily          look for new versions of attn once a day, asking GitHub
      --json           answer in JSON
      --mcp strings    give these attn's tools (attn mcp) too: claude, codex
      --no-login       don't start attn at login
      --only strings   put attn's hooks in these alone: claude, opencode, codex, antigravity
      --plan           say what it would do, and change nothing
      --yes            do it without asking
```

## attn shell

Open a shell in an agent's folder, in this terminal

```text
attn shell <id> [flags]
```

```text
Open your shell ($SHELL) in the folder of agent <id>, in this terminal: a login
shell, as a new terminal tab starts one, with this terminal's environment.
Any agent, attn started it or not, ended too, while its folder is there.
<id> is the agent's, as attn agents prints it. The board's s runs it in a
split beside the board, with --hold.
```

Flags:

```text
      --hold   if it fails, say why and wait for Enter before exiting, for a split that closes as attn shell exits
```

## attn status

Show whether the daemon runs, and whether attn can trust what it shows

```text
attn status [flags]
```

```text
Show the daemon's pid, version, binary and home, whether attn can trust what it shows,
how the Claude poll is going, attn.db's size, backups and writes, how
Claude's hooks are reaching it, where your usage numbers come from, and a
line per harness the daemon runs, with its executable and version. With
--json, the status as GET /v1/status answers it, its harnesses among it.
It never starts the daemon: it exits 1 when none is running.
```

Flags:

```text
      --json   print the status as JSON
```

## attn uninstall

Take attn out of this machine: its hooks, its start at login and its daemon

```text
attn uninstall [flags]
```

```text
Take out what attn setup put in place: attn's hooks in every coding agent's
CLI, its start at login, and attn's tools (attn mcp) where setup gave them;
then stop the daemon. It asks first; --yes answers for you.

The agents attn hosts go on running in its tmux, and attn's own folder stays,
with your history, your library and config.yaml. It ends by saying how to
remove both, and attn itself.
```

Flags:

```text
      --yes   don't ask
```

## attn uninstall hooks

Remove attn's hooks from Claude Code and Codex, and attn's plugins from OpenCode and Antigravity

```text
attn uninstall hooks
```

```text
Remove every attn hook from Claude Code's user settings, and nothing else:
the file comes back byte for byte as it was before attn install hooks, with
whatever changed in it since. attn's settings backups in the attn home are
removed when it finishes.

Remove attn's plugin from OpenCode's config folder too, whether or not
OpenCode is installed now: the files attn wrote, then the plugins
folder its install made, once empty. attn's hooks come out of Codex's
hooks.json likewise, and every other hook there stays where it was. A
plugin of attn's comes out of Antigravity (~/.gemini/config/plugins/attn),
and a folder of that name that is anyone else's stays.
```

## attn upgrade

Upgrade attn

```text
attn upgrade [flags]
```

```text
Bring the newest attn, the way this one was installed: by attn's install
script, which checks what it downloads, or by Homebrew. Where another package
manager installed attn, it says the command that upgrades it. The daemon and
an open board move to the new attn by themselves, and your agents run on.

--check only says whether there is a newer one. Where Homebrew installed attn
it reads Homebrew's own copy of the formula, over no network, as of the last
brew update; elsewhere it asks GitHub. --daily on has attn ask GitHub once a
day while a board is open, and say so there; attn never upgrades by itself.
```

Flags:

```text
      --check          say whether there is a newer attn, and change nothing
      --daily string   on or off: ask GitHub once a day whether there is a newer attn
      --json           with --check, print JSON
```

## attn usage

Show your usage limits, such as Claude's 5-hour and 7-day windows

```text
attn usage [flags]
```

```text
Show how much of your usage limits is used, window by window, when each
window resets, and how old the numbers are: what the board's header shows,
and every limit of a harness that has several. A window attn has no number
for shows as –.
Claude's 5-hour and 7-day windows come from Claude Code's own cache of
them, in its global config (~/.claude.json), which Claude writes each time
it fetches them, as for /usage, on Pro and Max plans. While a board is
open, attn has Claude fetch them every 10 minutes (claude -p /usage).
Codex's come with a ChatGPT plan: those it writes down as its agents work,
and those it asks OpenAI for when attn has it do so, every 10 minutes at most
while a board is open (codex app-server).
Antigravity's are those agy asks Google for, on a Mac: attn has it do so every
10 minutes at most while a board is open, counted anew once the daemon starts
(agy usage --json), in a folder of attn's own. Where that fails or is slow,
macOS may be asking you to let agy read the Keychain, so attn may then ask no
more for 6 hours. On Linux it doesn't ask for them yet.
--refresh has the harnesses fetch their limits first, board or none, also
one attn has stopped asking after a failure. Codex is still asked every 10
minutes at most. It waits for them, a minute or two at most, says on stderr
which failed and why, and then exits with status 1. That goes for one attn
can't ask too, such as Antigravity on Linux.
--json prints them as the API serves them.
```

Flags:

```text
      --json      print the usage as JSON
      --refresh   have the harnesses fetch their limits first
```
