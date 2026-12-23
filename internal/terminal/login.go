package terminal

import (
	"context"
	"fmt"
)

// The board logs ssh in to a host that asks for a password or a code in its
// own terminal too: it hands the terminal to attn host login --board, which
// has ssh ask you there, on the alternate screen, as a sign-in is. ssh asks
// and says why on the terminal itself, so nothing of either comes to the
// board: it hears attn's own words alone, and how the login ended.

// Login returns attn host login --board on host for the board to hand its
// own terminal to until the login ends, ending with ctx. dest is where ssh
// reaches a host attn doesn't hold yet, "" for one it does. It returns
// ErrCantOpen where Handover would.
func (h *Here) Login(ctx context.Context, host, dest string) (*Handover, error) {
	if err := h.handsOver(); err != nil {
		return nil, err
	}
	if !hostName.MatchString(host) {
		return nil, fmt.Errorf("%q isn't a host's name", host)
	}
	argv := []string{h.Attn, "host", "login", host, boardFlag}
	if dest != "" {
		argv = append(argv, sshFlag, dest)
	}
	return NewLogin(ctx, host, dest, argv), nil
}

// sshFlag names, to attn host login, where ssh reaches a host attn doesn't
// hold yet.
const sshFlag = "--ssh"

// NewLogin returns a Handover running argv, a login of host, which ssh
// reaches at dest where attn doesn't hold it yet, whose output the terminal
// shows.
func NewLogin(ctx context.Context, host, dest string, argv []string) *Handover {
	h := NewHandover(ctx, argv)
	run := LoginCommand(host, dest)
	h.shown = &shown{what: "attn host login", run: run, sshWhy: func(string) string { return "ssh failed: " + run + " in a terminal shows what it says" }}
	return h
}

// LoginCommand is the login of host as you run it yourself.
func LoginCommand(host, dest string) string {
	run := "attn host login " + host
	if dest != "" {
		run += " " + sshFlag + " " + dest
	}
	return run
}
