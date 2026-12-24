package harness

import (
	"slices"
	"strings"
	"testing"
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
	{ID: "three"},
}

func TestKinds(t *testing.T) {
	if k, ok := fakeKinds.Get("two"); !ok || k.ID != "two" {
		t.Errorf("Get(two) = %v, %v", k.ID, ok)
	}
	if _, ok := fakeKinds.Get("four"); ok {
		t.Error("Get(four) found one")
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
		{"on this Mac", "two", shared, false, []string{"PATH=/bin"}},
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
