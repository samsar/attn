package terminal

import (
	"context"
	"fmt"
	"strings"
)

// The board logs ssh in to a host that asks for a password or a code in its
// own terminal too: it hands the terminal to attn host login --board, which
// has ssh ask you there, on the alternate screen, as a sign-in is. ssh asks
// and says why on the terminal itself, so nothing of either comes to the
// board: it hears attn's own words alone, and how the login ended.

// A Login is ssh logged in to host by you: Dest is where ssh reaches one
// attn doesn't hold yet, "" for one it does; NoKeys offers it none of your
// keys, as one that allows fewer than ssh offers needs.
type Login struct {
	Host, Dest string
	NoKeys     bool
}

const (
	sshFlag    = "--ssh"
	noKeysFlag = "--no-keys"
)

// Command is l as you run it yourself.
func (l Login) Command() string {
	return strings.Join(append([]string{"attn", "host", "login", l.Host}, l.flags()...), " ")
}

func (l Login) flags() []string {
	var flags []string
	if l.Dest != "" {
		flags = append(flags, sshFlag, l.Dest)
	}
	if l.NoKeys {
		flags = append(flags, noKeysFlag)
	}
	return flags
}

// Login returns attn host login --board for l, for the board to hand its own
// terminal to until the login ends, ending with ctx. It returns ErrCantOpen
// where Handover would.
func (h *Here) Login(ctx context.Context, l Login) (*Handover, error) {
	if err := h.handsOver(); err != nil {
		return nil, err
	}
	if !hostName.MatchString(l.Host) {
		return nil, fmt.Errorf("%q isn't a host's name", l.Host)
	}
	return NewLogin(ctx, l, append([]string{h.Attn, "host", "login", l.Host, boardFlag}, l.flags()...)), nil
}

// NewLogin returns a Handover running argv, l's login, whose output the
// terminal shows. ssh's own failure is said by its likely causes, as ssh
// alone says which, on the terminal (HandoverError.BySSH).
func NewLogin(ctx context.Context, l Login, argv []string) *Handover {
	h := NewHandover(ctx, argv)
	h.shown = &shown{what: "attn host login", run: l.Command(), sshWhy: func(string) string {
		return "ssh didn't log in: a wrong password or code, or it couldn't reach " + l.Host
	}}
	return h
}
