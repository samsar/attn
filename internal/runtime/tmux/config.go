package tmux

// DetachKey is the only key attn's tmux keeps for itself: it detaches the
// terminal and the agent runs on. Claude Code already reserves ctrl+\ (the
// terminal's quit signal), so no agent key is lost to it.
const DetachKey = `ctrl+\`

// config is the only configuration attn's server reads (tmux -f), so the
// user's ~/.tmux.conf and /etc/tmux.conf never apply. It makes tmux
// invisible by default. scrollKeys adds per-session bindings for Codex
// and Antigravity when creating their panes.
const config = `# attn's tmux server reads this file, and no other. attn writes it
# before it starts the server: changes made here are lost.

# No prefix, no key of tmux's but the detach key (ctrl+\), no status bar,
# and the mouse the agent's: the agent fills the terminal.
set -g prefix None
set -g prefix2 None
unbind -a -T prefix
unbind -a -T root
bind -n 'C-\' detach-client
set -g status off
set -g mouse off

# Keys as the agent asks for them: modified keys (shift+enter) as CSI u,
# an escape at once, never held to see whether a sequence follows, and
# the terminal's focus.
set -s extended-keys on
set -s extended-keys-format csi-u
set -s escape-time 0
set -s focus-events on

# A key is a key however fast it follows another. tmux takes keys less
# than 1 ms apart for a paste, and passes ctrl+\ on to the agent: over ssh,
# keys often arrive together.
set -g assume-paste-time 0

# The agent's own sequences reach the terminal, and its title is the
# terminal's.
set -g allow-passthrough on
set -g set-titles on
set -g set-titles-string '#{pane_title}'

set -g history-limit 10000
set -s default-terminal tmux-256color

# attn sets each run's environment as it starts it; attaching changes
# none of it.
set -g update-environment ''

# No log of the commands the server runs: it would keep them as long as
# the server lives, for any client to read.
set -s message-limit 0

# A run lives until its agent exits, attached or not; the server, until
# attn ends it once it hosts nothing. A server that went otherwise was
# stopped (killed, or the Mac restarted), and attn resumes its runs.
set -g destroy-unattached off
set -g remain-on-exit off
set -s exit-unattached off
set -s exit-empty off
`
