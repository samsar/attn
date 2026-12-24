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
// Claude's stderr. It is asked in the environment its agents start in.
func TestAuthStatusReadsTwoKeys(t *testing.T) {
	loginEnv := []string{"HOME=/home/dev", "CLAUDE_CODE_USE_BEDROCK=1"}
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
		in     bool
		how    string
	}{
		{"signed in", signedIn, nil, true, "claude.ai"},
		{"signed out", nil, &procutil.ExitError{Code: 1, Stdout: signedOut}, false, ""},
		{"a method attn doesn't show", []byte(`{"loggedIn":true,"authMethod":"has spaces & more"}`), nil, true, ""},
	} {
		h := newHarness(t, nil)
		h.output, h.runErr = c.output, c.err
		got, err := h.adapter.Auth(t.Context(), loginEnv, harness.AskedFor)
		if err != nil || got.SignedIn != c.in || got.How() != c.how {
			t.Errorf("%s: %+v, %v; want %v, %q", c.name, got, err, c.in, c.how)
		}
		if strings.Contains(fmt.Sprintf("%#v", got), "example") {
			t.Errorf("%s: %+v keeps the account", c.name, got)
		}
		cmd := h.cmds[0]
		if cmd.Path != fakeClaude || !slices.Equal(cmd.Args, []string{"auth", "status", "--json"}) || cmd.Timeout != authTimeout ||
			!slices.Equal(cmd.Env, append(slices.Clip(loginEnv), "ATTN_INTERNAL=1")) {
			t.Errorf("%s: ran %s %q in %q within %s", c.name, cmd.Path, cmd.Args, cmd.Env, cmd.Timeout)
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
		got, err := h.adapter.Auth(t.Context(), loginEnv, harness.AskedFor)
		if err == nil || strings.Contains(err.Error(), "example") {
			t.Errorf("%s: %+v, %v; want an error naming no account", c.name, got, err)
		}
	}
	h := newHarness(t, func(c *Config) { c.LookPath = func(string) (string, error) { return "", os.ErrNotExist } })
	if _, err := h.adapter.Auth(t.Context(), loginEnv, harness.AskedFor); !errors.Is(err, ErrClaudeNotFound) {
		t.Errorf("no claude: %v", err)
	}
}
