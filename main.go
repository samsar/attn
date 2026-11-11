// Command attn is one board for all your coding agents: the TUI with no
// arguments, the CLI otherwise, and `attn daemon` for the daemon.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/samsar/attn/cmd"
)

func main() {
	// The first SIGINT, SIGTERM or SIGHUP cancels the context so commands and
	// the daemon stop cleanly; a second signal kills.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	context.AfterFunc(ctx, stop)
	code := cmd.Execute(ctx, os.Args[1:])
	stop() // os.Exit skips deferred calls
	os.Exit(code)
}
