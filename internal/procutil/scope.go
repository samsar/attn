package procutil

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// ErrNoScope means a command couldn't start in its Scope, and so didn't.
var ErrNoScope = errors.New("can't start in a scope of its own")

// Scope is a command that starts another in a cgroup of its own, as
// systemd-run --user --scope does, so that what it leaves running outlives
// the unit that started it: what Argv returns, beginning with an absolute
// path, goes before the command's own, and runs in its environment plus Env.
// Argv is asked anew for each command, since a scope outlives its command
// while any process that left does, and its name can't be taken again until
// then. The scope's command says its own failures as systemd-run does, its
// stderr beginning "Failed to"; any other is the scoped command's.
type Scope struct {
	Argv func() []string
	Env  []string
}

// Run runs c in s through run. Its own failure is ErrNoScope, naming why, as
// is one that doesn't say whose it is: c never ran, or never finished.
func (s *Scope) Run(ctx context.Context, run func(context.Context, Cmd) ([]byte, error), c Cmd) ([]byte, error) {
	argv := s.Argv()
	if len(argv) == 0 || !filepath.IsAbs(argv[0]) {
		return nil, fmt.Errorf("%w: its command must begin with an absolute path", ErrNoScope)
	}
	c.Args = append(append(slices.Clone(argv[1:]), c.Path), c.Args...)
	c.Path, c.Env = argv[0], append(slices.Clone(c.Env), s.Env...)
	out, err := run(ctx, c)
	if exit, ok := errors.AsType[*ExitError](err); err != nil && (!ok || strings.HasPrefix(exit.Stderr, "Failed to ")) {
		return nil, fmt.Errorf("%w (%s): %w", ErrNoScope, filepath.Base(argv[0]), err)
	}
	return out, err
}
