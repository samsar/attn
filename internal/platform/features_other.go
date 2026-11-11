//go:build !darwin

package platform

// Features a node's handshake reports (internal/node/local): no terminal
// apps to focus a tab in, and no launchd.
const (
	TerminalApps = false
	Launchd      = false
)
