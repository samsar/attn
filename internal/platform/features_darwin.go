package platform

// Features a node's handshake reports (internal/node/local).
const (
	// TerminalApps: the terminal apps attn focuses an agent's tab in
	// (iTerm2, Ghostty) run here.
	TerminalApps = true
	// Launchd: a launchd agent can keep the daemon running (attn daemon
	// install).
	Launchd = true
)
