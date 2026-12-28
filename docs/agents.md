# Installing attn as an agent

This page is for a coding agent asked to install attn, or to look after it, for a person. Every command here answers without waiting for input, and is safe to run again.

## Install

1. **Get attn.** On a Mac with Homebrew:

   ```sh
   brew install samsar/tap/attn
   ```

   On Linux, or a Mac without Homebrew, the install script, which needs no sudo and changes no shell file (`sh -s -- --dry-run` says what it would do):

   ```sh
   curl -fsSL https://github.com/samsar/attn/releases/latest/download/install.sh | sh
   ```

   If it says `~/.local/bin` isn't on the PATH, use `~/.local/bin/attn` for the steps below, and pass on the line it prints.

2. **See what setup would do,** and tell the person before you do it. It changes nothing:

   ```sh
   attn setup --plan --json
   ```

3. **Do it:**

   ```sh
   attn setup --yes --json
   ```

   `--only claude,codex` limits which coding agents get attn's hooks, `--no-login` leaves out starting at login, and `--mcp claude` gives Claude Code attn's tools.

4. **Check it:**

   ```sh
   attn doctor --json
   ```

**It worked** when your own session is in `attn agents --json`, under `columns`, its `cwd` the folder you run in. attn looks every few seconds, so wait 15 s and look once more before you decide it isn't there.

## Reading setup's answer

| Field | What it says |
|---|---|
| `clis` | The coding agents' CLIs found, each with `signed_in` (null where attn can't tell) and `open_sessions` (null while no daemon runs) |
| `missing` | Those attn can work with that aren't installed. None is needed but one |
| `steps` | Each thing setup does, the `files` it writes, and its `state`: `todo`, `in_place`, `done`, `failed` (with `why`), `waits` (something comes first, `why` saying what) or `left_out` (you didn't ask for it) |
| `needs_human` | What only the person can do. Pass these on as they are |
| `blocked` | Why setup does nothing here: the machine is a host of an attn elsewhere. Leave it as it is |

`attn setup` exits 1 when a step failed, with the others done. Fix the cause and run it again.

## What to leave to the person

Don't do these yourself, even where you could:

- **Trusting attn's hooks in Codex:** they type `/hooks` in `codex` and trust attn's. Don't edit Codex's config to do it for them.
- **Signing in** to a coding agent.
- **`sudo`,** where `needs_human` lists it.
- **Restarting OpenCode windows** that were open before attn's plugin went in.
- **Opening the board:** `attn` is a full-screen program for a person. You have `attn agents --json` and `attn status`.

## In a sandbox

`attn setup` writes to the home folder: each coding agent's settings, `~/.attn`, and the login service. Where your sandbox stops that, the step fails and says `run it outside the sandbox`. Ask the person to allow the command, or to run `attn setup` themselves. Don't work around it by pointing `HOME` or `ATTN_HOME` elsewhere: attn would watch nothing.

## Fixing what doctor finds

Each finding of `attn doctor --json` has a `verdict`: `pass`, `warn` (attn works, with less than it could) or `fail`. Where one thing puts it right, `fix` has the `command`, and `by`: `anyone`, which you can run, or `person`, which you pass on.

## Looking things up

`attn docs` lists attn's own docs, as this build has them; `attn docs operations#hooks` reads a section, and `attn docs start at login` finds one. `attn <command> --help` says what a command does.

## Upgrading and removing

`attn upgrade` upgrades attn, however it was installed, or names the command that does. `attn uninstall --yes` takes out the hooks, the login service and the daemon, and says how to remove the program itself. Agents that attn hosts keep running through both.
