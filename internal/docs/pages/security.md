# Security

attn is early software. Only the latest `main` receives security fixes.

## Reporting a vulnerability

Please report security issues privately through GitHub's [private vulnerability reporting](https://github.com/samsar/attn/security/advisories/new). Don't open a public issue for a vulnerability, and don't include real session data, tokens or transcripts in a report unless a maintainer asks for them.

Include the attn version (`attn status`), macOS or Linux, the steps that reproduce the issue, and what you expected instead. We'll acknowledge the report as soon as we can and tell you before disclosing it.

## What attn trusts

attn is a local tool. Its security boundary is your user account, and it does not try to draw a line inside it:

- **Anything running as you is trusted.** The API is a Unix socket, mode 0600. Any process running as you can reach it — including an agent's shell command — and can read your board, type into the agents attn hosts, and call `POST /v1/runs` to start a harness with the arguments and environment it chooses. attn is not a sandbox, and neither its socket nor its state files protect you from another program running as you.
- **Agents are not trusted for their text.** Titles, transcript text, tool calls and process names come from Claude Code, OpenCode, Codex and the sessions themselves. attn strips control characters and escape sequences before drawing them, including a remote host's run text when it arrives, and bounds every read and subprocess. An agent allowed to run commands is as privileged as you are; that is a property of the harness, not of attn.
- **Your terminal, tmux, and the agent CLIs are trusted.** attn drives iTerm2, Ghostty, Rex, kitty and WezTerm, runs `rex`, `kitten`, `wezterm`, `claude` and the other agent CLIs you turn on from paths it resolves, and runs `tmux` from the path it records after checking that it answers `-V`. It reads a run's file only as a private regular file, never through a symlink.
- **A configured host is trusted.** `hosts:` runs the command you wrote, with the daemon's environment less `ATTN_HOME` and the variables that tie a process to one agent session, and the node at the other end is assumed to be yours. attn's stream has no encryption or authentication of its own, so use SSH or another encrypted transport. attn's ssh accepts no host key for you, but for a provider's machine attn made itself: ssh takes that machine's key the first time it sees it, right after the provider's own login made it, and refuses one that changed.
- **Claude Code, OpenCode, Codex and their providers are outside attn.** Their handling of your prompts, transcripts and account is theirs, not attn's.

## What leaves your machine

attn has no account, no telemetry and no server. It can send data elsewhere only through:

- the agent CLIs themselves, as they would without attn, and when attn has one ask its own provider how much of your usage limits is used;
- the chief of staff's errands, card errands and memory's (its compactor and the desk's handoff), which run only when `chief: errands:` turns them on (`on`, `cards`, `memory`, or both; `chief: off` disables the desk and them), to Anthropic, or to OpenAI where the chief's harness is Codex; and
- a `hosts:` command you configure.

The README's "What leaves your machine" and the operations guide describe what each one carries.

## Secrets in the repository

If you find a credential in the repository or its history, report it privately as above rather than opening an issue.

## Out of scope

- A compromised account, terminal, tmux server, or Claude Code, OpenCode or Codex install.
- Malware or another process running as your user.
- Data you send to Anthropic or another provider through an agent.
- Denial of service against your own machine by a program running as you.
