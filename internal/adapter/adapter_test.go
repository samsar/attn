package adapter

import (
	"slices"
	"testing"

	"github.com/samsar/attn/internal/config"
)

// The harnesses with an adapter are those config.yaml knows, in its order,
// and a harness's home variable is one that says where it keeps its things.
func TestKindsAreThoseConfigKnows(t *testing.T) {
	for _, k := range Kinds {
		if known, _ := config.HarnessOf(k.ID); known.HomeEnv != "" && !slices.Contains(k.Env.Places, known.HomeEnv) {
			t.Errorf("%s keeps its things where %s says, which its Places %q leave out", k.ID, known.HomeEnv, k.Env.Places)
		}
	}
	if known := config.KnownHarnesses(); !slices.Equal(Kinds.IDs(), known) {
		t.Errorf("adapters for %q, config.yaml knows %q", Kinds.IDs(), known)
	}
}

// A host's node takes where Claude and OpenCode keep their things, and
// nothing attn leaves running keeps a session's variables of either.
func TestKindsEnvironment(t *testing.T) {
	want := []string{"CLAUDE_CONFIG_DIR", "OPENCODE_DB", "OPENCODE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"}
	if got := Kinds.Places(); !slices.Equal(got, want) {
		t.Errorf("Places = %q, want %q", got, want)
	}
	env := []string{"PATH=/usr/bin", "CLAUDECODE=1", "CLAUDE_CONFIG_DIR=/c", "OPENCODE_SESSION_ID=ses_1", "OPENCODE_DB=/o.db"}
	if got, want := Kinds.Scrub(env), []string{"PATH=/usr/bin", "CLAUDE_CONFIG_DIR=/c", "OPENCODE_DB=/o.db"}; !slices.Equal(got, want) {
		t.Errorf("Scrub = %q, want %q", got, want)
	}
	for _, k := range Kinds {
		if got := k.Env.Complete(env, true); !slices.Equal(got, env) {
			t.Errorf("%s's commands get %q, want what they would have", k.ID, got)
		}
	}
}
