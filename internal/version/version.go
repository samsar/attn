// Package version holds the build's identity, set at link time by the
// Makefile's ldflags.
package version

var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)
