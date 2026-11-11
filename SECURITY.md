# Security

attn is early software. Only the latest `main` receives security fixes.

## Reporting a vulnerability

Please report security issues privately through GitHub's [private vulnerability reporting](https://github.com/samsar/attn/security/advisories/new). Don't open a public issue for a vulnerability, and don't include real session data, tokens or transcripts in a report unless a maintainer asks for them.

Include the attn version (`attn status`), macOS or Linux, the steps that reproduce the issue, and what you expected instead. We'll acknowledge the report as soon as we can and tell you before disclosing it.

## What attn trusts

attn is a local tool. Its security boundary is your user account:

- **The API is a Unix socket, mode 0600.** Any process running as you can reach it, and can therefore read your board and type into the agents attn hosts. attn is not a sandbox and does not try to protect you from other programs running as you.
- **Agents are not trusted.** Titles, transcript text, tool calls and process names come from Claude Code, OpenCode and the sessions themselves. attn strips control characters and escape sequences before drawing them, and bounds every read and subprocess.
- **Your terminal, tmux, and the agent CLIs are trusted.** attn drives iTerm2, Ghostty and Rex, and runs `claude`, `tmux` and `rex` from paths it resolves and records.
- **A configured host is trusted.** `hosts:` runs the command you wrote, and the node at the other end is assumed to be yours. attn's stream has no encryption or authentication of its own, so use SSH or another encrypted transport.
- **Claude Code, OpenCode and their providers are outside attn.** Their handling of your prompts, transcripts and account is theirs, not attn's.

## What leaves your machine

attn has no account, no telemetry and no server. It can send data elsewhere only through:

- the agent CLIs themselves, as they would without attn;
- the chief of staff's errands, which are on by default (`chief: off` disables them); and
- a `hosts:` command you configure.

The README's "What leaves your machine" and the operations guide describe what each one carries.

## Secrets in the repository

The public tree is generated from a private development repository and checked with `gitleaks` before export. If you find a credential in the repository or its history, report it privately rather than opening an issue.

## Out of scope

- A compromised account, terminal, tmux server, Claude Code or OpenCode install.
- Malware or another process running as your user.
- Data you send to Anthropic or another provider through an agent.
- Denial of service against your own machine by a program running as you.
