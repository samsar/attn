//go:build !darwin && !linux

package platform

// IsTerminal is supported only on macOS and Linux; elsewhere nothing is a
// terminal, so attn points to `attn agents`.
func IsTerminal(uintptr) bool { return false }
