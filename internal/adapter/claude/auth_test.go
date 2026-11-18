package claude

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/procutil"
)

// claude auth status --json, as Claude 2.1.327 prints it (personal values
// faked): signed in it exits 0, signed out 1, and attn reads loggedIn and
// authMethod alone, never the account's email or organization, nor
// Claude's stderr.
func TestAuthStatusReadsTwoKeys(t *testing.T) {
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join("testdata", "auth", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	signedIn, signedOut := read("signed-in.json"), read("signed-out.json")
	for _, c := range []struct {
		name   string
		output []byte
		err    error
		want   harness.Auth
	}{
		{"signed in", signedIn, nil, harness.Auth{SignedIn: true, Method: "claude.ai"}},
		{"signed out", nil, &procutil.ExitError{Code: 1, Stdout: signedOut}, harness.Auth{}},
		{"a method attn doesn't show", []byte(`{"loggedIn":true,"authMethod":"has spaces & more"}`), nil, harness.Auth{SignedIn: true}},
	} {
		h := newHarness(t, nil)
		h.output, h.runErr = c.output, c.err
		got, err := h.adapter.Auth(t.Context())
		if err != nil || got != c.want {
			t.Errorf("%s: %+v, %v; want %+v", c.name, got, err, c.want)
		}
		if strings.Contains(fmt.Sprintf("%#v", got), "example") {
			t.Errorf("%s: %+v keeps the account", c.name, got)
		}
		cmd := h.cmds[0]
		if cmd.Path != fakeClaude || !slices.Equal(cmd.Args, []string{"auth", "status", "--json"}) || cmd.Timeout != authTimeout ||
			!slices.Contains(cmd.Env, "ATTN_INTERNAL=1") {
			t.Errorf("%s: ran %s %q within %s", c.name, cmd.Path, cmd.Args, cmd.Timeout)
		}
	}
	if fields := reflect.VisibleFields(reflect.TypeFor[authStatus]()); len(fields) != 2 {
		t.Errorf("attn decodes %d keys of claude auth status", len(fields))
	}
	for _, c := range []struct {
		name   string
		output []byte
		err    error
	}{
		{"an older Claude", nil, &procutil.ExitError{Code: 1, Stderr: "error: unknown command 'auth'"}},
		{"another exit", nil, &procutil.ExitError{Code: 2, Stderr: "someone@example.com", Stdout: signedIn}},
		{"no sign-in in it", []byte(`{"apiProvider":"firstParty"}`), nil},
		{"timed out", nil, procutil.ErrTimeout},
	} {
		h := newHarness(t, nil)
		h.output, h.runErr = c.output, c.err
		got, err := h.adapter.Auth(t.Context())
		if err == nil || strings.Contains(err.Error(), "example") {
			t.Errorf("%s: %+v, %v; want an error naming no account", c.name, got, err)
		}
	}
	h := newHarness(t, func(c *Config) { c.LookPath = func(string) (string, error) { return "", os.ErrNotExist } })
	if _, err := h.adapter.Auth(t.Context()); !errors.Is(err, ErrClaudeNotFound) {
		t.Errorf("no claude: %v", err)
	}
}
