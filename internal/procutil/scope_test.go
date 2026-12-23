package procutil

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// A command runs behind its scope's, in its own environment and the scope's
// too. The scope failing is ErrNoScope, saying why, as is a command that
// never ran or finished; the command's own failure is its own.
func TestScope(t *testing.T) {
	var ran Cmd
	s := &Scope{Argv: func() []string { return []string{"/usr/bin/systemd-run", "--scope", "--"} }, Env: []string{"XDG_RUNTIME_DIR=/run/user/501"}}
	run := func(fail error) error {
		_, err := s.Run(t.Context(), func(_ context.Context, c Cmd) ([]byte, error) { ran = c; return nil, fail },
			Cmd{Path: "/usr/bin/tool", Args: []string{"start"}, Env: []string{"HOME=/home/dev"}, Dir: "/srv"})
		return err
	}
	if err := run(nil); err != nil {
		t.Fatal(err)
	}
	if ran.Path != "/usr/bin/systemd-run" || !slices.Equal(ran.Args, []string{"--scope", "--", "/usr/bin/tool", "start"}) ||
		!slices.Equal(ran.Env, []string{"HOME=/home/dev", "XDG_RUNTIME_DIR=/run/user/501"}) || ran.Dir != "/srv" {
		t.Errorf("ran %+v", ran)
	}
	for _, tt := range []struct {
		fail  error
		scope bool
	}{
		{&ExitError{Code: 1, Stderr: "Failed to connect to user scope bus"}, true},
		{fmt.Errorf("%w after 5s", ErrTimeout), true},
		{&ExitError{Code: 1, Stderr: "Invalid service config"}, false},
	} {
		if err := run(tt.fail); !errors.Is(err, tt.fail) || errors.Is(err, ErrNoScope) != tt.scope || tt.scope && !strings.HasPrefix(err.Error(), "can't start in a scope of its own (systemd-run): ") {
			t.Errorf("failing with %v: %v", tt.fail, err)
		}
	}
	s.Argv = func() []string { return []string{"systemd-run"} }
	if err := run(nil); !errors.Is(err, ErrNoScope) {
		t.Errorf("a command found on PATH: %v", err)
	}
}
