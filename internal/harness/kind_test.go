package harness

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
)

// fakeKinds are two harnesses that share a variable; the second needs one of
// its own set on a host, where it is missing.
var fakeKinds = Kinds{
	{ID: "one", Env: Env{Places: []string{"ONE_HOME", "XDG_CONFIG_HOME"}, Session: func(name string) bool { return name == "ONE_SESSION" }}},
	{ID: "two", Env: Env{
		Places:  []string{"XDG_CONFIG_HOME", "TWO_HOME"},
		Session: func(name string) bool { return strings.HasPrefix(name, "TWO_RUN_") },
		Adds: func(env []string, onHost bool) []string {
			if !onHost || slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "TWO_KEYRING=") }) {
				return nil
			}
			return []string{"TWO_KEYRING=file"}
		},
	}},
	{ID: "three", Shares: func(argv []string) bool { return len(argv) > 0 && argv[0] == "three-server" }},
}

func TestKinds(t *testing.T) {
	if k, ok := fakeKinds.Get("two"); !ok || k.ID != "two" {
		t.Errorf("Get(two) = %v, %v", k.ID, ok)
	}
	if _, ok := fakeKinds.Get("four"); ok {
		t.Error("Get(four) found one")
	}
	if !fakeKinds.Shares([]string{"three-server"}) || fakeKinds.Shares([]string{"three"}) || fakeKinds.Shares(nil) {
		t.Error("Shares: want three's server alone")
	}
	if got, want := fakeKinds.Places(), []string{"ONE_HOME", "XDG_CONFIG_HOME", "TWO_HOME"}; !slices.Equal(got, want) {
		t.Errorf("Places = %q, want %q", got, want)
	}
	env := []string{"PATH=/bin", "ONE_SESSION=1", "ONE_HOME=/one", "TWO_RUN_ID=2", "TWO_RUN_PID=3"}
	if got, want := fakeKinds.Scrub(env), []string{"PATH=/bin", "ONE_HOME=/one"}; !slices.Equal(got, want) {
		t.Errorf("Scrub = %q, want %q", got, want)
	}
}

// What a harness needs added is worked out from the environment its command
// would have and where that runs, and never written into that environment.
func TestEnvComplete(t *testing.T) {
	shared := append(make([]string, 0, 4), "PATH=/bin")
	for _, tt := range []struct {
		name   string
		id     string
		env    []string
		onHost bool
		want   []string
	}{
		{"needs nothing", "one", shared, true, []string{"PATH=/bin"}},
		{"missing, on a host", "two", shared, true, []string{"PATH=/bin", "TWO_KEYRING=file"}},
		{"on this machine", "two", shared, false, []string{"PATH=/bin"}},
		{"set already", "two", []string{"TWO_KEYRING=system"}, true, []string{"TWO_KEYRING=system"}},
	} {
		k, _ := fakeKinds.Get(tt.id)
		if got := k.Env.Complete(tt.env, tt.onHost); !slices.Equal(got, tt.want) {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
	if spare := shared[:2][1]; spare != "" {
		t.Errorf("the environment given was written past its end: %q", spare)
	}
}

// A harness's sign-in gets what any command of its does, unless its own part
// says the whole of it, with nothing added after.
func TestSignInEnv(t *testing.T) {
	plain, _ := fakeKinds.Get("two")
	own := plain
	own.SignIn.Env = func(_ context.Context, q Asking) []string { return append(slices.Clip(q.Env), "ASKED="+q.Path) }
	q := Asking{Path: "/bin/two", Env: []string{"PATH=/bin"}}
	if got, want := plain.SignInEnv(t.Context(), q), []string{"PATH=/bin", "TWO_KEYRING=file"}; !slices.Equal(got, want) {
		t.Errorf("no part of its own: %q, want %q", got, want)
	}
	if got, want := own.SignInEnv(t.Context(), q), []string{"PATH=/bin", "ASKED=/bin/two"}; !slices.Equal(got, want) {
		t.Errorf("a part of its own: %q, want %q", got, want)
	}
}

// How a harness is signed in is one short word, or goes unsaid: never an
// address, nor a name of two words.
func TestAuthHow(t *testing.T) {
	for said, want := range map[string]string{
		"claude.ai": "claude.ai", "api-key": "api-key", "": "", "someone@example.com": "", "Some One": "", "one\ntwo": "", strings.Repeat("a", 33): "",
	} {
		if got := (Auth{SignedIn: true, Method: said}).How(); got != want {
			t.Errorf("%q: %q, want %q", said, got, want)
		}
	}
	if got := (Auth{Method: "device"}).How(); got != "" {
		t.Errorf("signed out: %q", got)
	}
}

// Why a harness didn't say whether it is signed in is told in attn's own words:
// its adapter's where it vouches for them, else how the command ended, and
// never those of an error that may quote what it printed.
func TestWhyUnknown(t *testing.T) {
	const account = "someone@example.com"
	exit := &procutil.ExitError{Code: 3, Stderr: account}
	for _, tt := range []struct {
		name string
		err  error
		want string
	}{
		{"quotes its answer", fmt.Errorf("login status says %q", account), "it gave no answer attn can read"},
		{"vouched for", fmt.Errorf("asked: %w", &NoAnswer{Err: errors.New("login status says nothing of it")}), "login status says nothing of it"},
		{"out of time, vouched for", &NoAnswer{Err: fmt.Errorf("login status: %w after 10s: %w", procutil.ErrTimeout, context.DeadlineExceeded)}, "login status: timed out after 10s"},
		{"an exit", fmt.Errorf("%s: %w", account, exit), "exit status 3"},
		{"an exit vouched for", &NoAnswer{Err: fmt.Errorf("login status: %w", exit)}, "exit status 3"},
		{"out of time", fmt.Errorf("%s: %w", account, procutil.ErrTimeout), "it didn't answer in time"},
		{"out of the caller's time", fmt.Errorf("%s: %w", account, context.DeadlineExceeded), "it didn't answer in time"},
		{"interrupted", fmt.Errorf("%s: %w", account, context.Canceled), "it was interrupted"},
		{"too much", fmt.Errorf("%s: %w", account, procutil.ErrOutputTooLarge), "output too large"},
		{"not there", fmt.Errorf("%s: %w", account, node.ErrNotInstalled), node.ErrNotInstalled.Error()},
	} {
		if got := WhyUnknown(tt.err); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}
