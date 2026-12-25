package adapter

import (
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/adapter/antigravity"
	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/codex"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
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

// What attn says signs a harness in is what it runs to, the command it finds
// on PATH among them, and one whose Kind can ask whether it is signed in has
// one sign-in. One that may end the sign-in it has is treated as one that does.
func TestKindsSignIn(t *testing.T) {
	if got, want := Kinds.SignIns().IDs(), []string{model.HarnessClaude, model.HarnessOpenCode, model.HarnessCodex, model.HarnessAntigravity}; !slices.Equal(got, want) {
		t.Errorf("attn signs in %q, want %q", got, want)
	}
	for _, k := range Kinds.SignIns() {
		known, _ := config.HarnessOf(k.ID)
		facts := model.HarnessFactsOf(k.ID)
		if runs := strings.Join(append([]string{known.Command}, k.SignIn.Args...), " "); len(k.SignIn.Args) == 0 || facts.SignIn != runs {
			t.Errorf("%s signs in with %q, and attn says %q", k.ID, runs, facts.SignIn)
		}
		if facts.SignInHow == "" || facts.Install == "" || facts.Accounts == (k.SignIn.Check != nil) {
			t.Errorf("%s: %+v, a check of it: %v", k.ID, facts, k.SignIn.Check != nil)
		}
		if facts.SignInMayEnd && !facts.SignInEnds {
			t.Errorf("%s: a new sign-in may end the one it has, and attn asks nothing before one", k.ID)
		}
	}
}

// A sign-in on a host gets the login shell's environment, OpenCode's nothing of
// attn's, which the shared server it starts would pass on.
func TestKindsSignInEnv(t *testing.T) {
	env := []string{"PATH=/usr/bin", "ATTN_HOME=/a", "TMUX=/a/tmux,1,0", "OPENCODE_DB=/o.db"}
	for id, want := range map[string][]string{model.HarnessClaude: env, model.HarnessOpenCode: {"PATH=/usr/bin", "OPENCODE_DB=/o.db"}} {
		k, _ := Kinds.Get(id)
		if got := k.SignInEnv(t.Context(), harness.Asking{Env: env}); !slices.Equal(got, want) {
			t.Errorf("%s signs in in %q, want %q", id, got, want)
		}
	}
}

// A harness that has a conversation in one process at a time is neither moved nor
// restarted: taking either doesn't ask yet whether another agent is on the conversation
// (the state's taken), as a resume does. Have it ask there before an adapter offers one.
func TestOneProcessIsNeitherMovedNorRestarted(t *testing.T) {
	asked := false
	for _, a := range []harness.Harness{(*claude.Adapter)(nil), (*opencode.Adapter)(nil), (*codex.Adapter)(nil), (*antigravity.Adapter)(nil)} {
		if !model.HarnessFactsOf(a.ID()).OneProcess {
			continue
		}
		asked = true
		for _, c := range []string{model.CapMove, model.CapRestart} {
			if slices.Contains(harness.Capabilities(a), c) {
				t.Errorf("%s has a conversation in one process at a time, and its adapter offers %q", a.ID(), c)
			}
		}
	}
	if !asked {
		t.Error("no harness has a conversation in one process at a time: this tests nothing")
	}
}

// The facts attn words a reply and the chief's errands by, with no node to ask,
// are what each adapter does. attn gives no reason for a harness it only
// watches, and starts none to reply to.
func TestReplyFactsAreTheAdapters(t *testing.T) {
	adapters := []harness.Harness{(*claude.Adapter)(nil), (*opencode.Adapter)(nil), (*codex.Adapter)(nil), (*antigravity.Adapter)(nil)}
	if len(adapters) != len(Kinds) {
		t.Fatalf("%d adapters for %d harnesses", len(adapters), len(Kinds))
	}
	for _, a := range adapters {
		caps, w := harness.Capabilities(a), model.HarnessWordsOf(a.ID())
		if queues := slices.Contains(caps, model.CapQueue); queues != w.Facts.Queues {
			t.Errorf("%s: its adapter keeps a queue is %t, its facts say %t", a.ID(), queues, w.Facts.Queues)
		}
		if _, errands := a.(harness.Errands); errands != w.Facts.Errands {
			t.Errorf("%s: its adapter runs errands is %t, its facts say %t", a.ID(), errands, w.Facts.Errands)
		}
		if replies := slices.Contains(caps, model.CapReply); replies != (w.NoReply == "" && !w.Facts.Watched) {
			t.Errorf("%s: its adapter takes replies is %t, and why not is %q", a.ID(), replies, w.NoReply)
		}
	}
}

// attn ends by ctrl+c, and moves, no more than the harnesses made for it.
func TestWhichAreQuitAndMoved(t *testing.T) {
	for _, tt := range []struct {
		harness     harness.Harness
		quit, moved bool
	}{{(*claude.Adapter)(nil), false, true}, {(*opencode.Adapter)(nil), false, false}, {(*codex.Adapter)(nil), true, true}, {(*antigravity.Adapter)(nil), false, false}} {
		caps := harness.Capabilities(tt.harness)
		if quit, moved := slices.Contains(caps, model.CapQuit), slices.Contains(caps, model.CapMove); quit != tt.quit || moved != tt.moved {
			t.Errorf("%s quits %t, moves %t; want %t, %t", tt.harness.ID(), quit, moved, tt.quit, tt.moved)
		}
	}
	if caps, want := harness.Capabilities((*antigravity.Adapter)(nil)), []string{"hooks", "transcripts", "arguments", "usage", "versions", "tokens"}; !slices.Equal(caps, want) {
		t.Errorf("Antigravity's capabilities are %q, want %q", caps, want)
	}
}

// The servers that sessions share are told by their command lines on every
// machine, a host too.
func TestKindsShareServers(t *testing.T) {
	for argv, want := range map[string]bool{
		"codex app-server --managed-daemon": true,
		"/home/dev/.local/bin/agy server":   true,
		"codex --no-daemon":                 false,
		"agy":                               false,
		"claude":                            false,
		"opencode":                          false,
		"":                                  false,
	} {
		if got := Kinds.Shares(strings.Fields(argv)); got != want {
			t.Errorf("Shares(%q) = %v, want %v", argv, got, want)
		}
	}
}

// A host's node takes where each harness keeps its things, and nothing attn
// leaves running keeps a session's variables of any.
func TestKindsEnvironment(t *testing.T) {
	want := []string{"CLAUDE_CONFIG_DIR", "OPENCODE_DB", "OPENCODE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "CODEX_HOME"}
	if got := Kinds.Places(); !slices.Equal(got, want) {
		t.Errorf("Places = %q, want %q", got, want)
	}
	env := []string{"PATH=/usr/bin", "CLAUDECODE=1", "CLAUDE_CONFIG_DIR=/c", "OPENCODE_SESSION_ID=ses_1", "OPENCODE_DB=/o.db",
		"CODEX_THREAD_ID=t", "CODEX_SANDBOX=seatbelt", "CODEX_HOME=/x", "CODEX_API_KEY=k"}
	if got, want := Kinds.Scrub(env), []string{"PATH=/usr/bin", "CLAUDE_CONFIG_DIR=/c", "OPENCODE_DB=/o.db", "CODEX_HOME=/x", "CODEX_API_KEY=k"}; !slices.Equal(got, want) {
		t.Errorf("Scrub = %q, want %q", got, want)
	}
	for _, k := range Kinds {
		if got := k.Env.Complete(env, true); !slices.Equal(got, env) {
			t.Errorf("%s's commands get %q, want what they would have", k.ID, got)
		}
	}
}
