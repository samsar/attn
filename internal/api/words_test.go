package api

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/model/modeltest"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// Refusing done on an agent that works, or that attn is ending already, names
// the agent's own harness, in the title too.
func TestEndingProblemsNameTheHarness(t *testing.T) {
	for harness, word := range map[string]string{model.HarnessClaude: "Claude", model.HarnessOpenCode: "OpenCode", modeltest.Meridian: "Meridian"} {
		t.Run(harness, func(t *testing.T) {
			f := newFixture(t, func(o *Options) {
				o.State = newTestState(t, sqlitetest.Open(t), func(so *state.Options) {
					so.Hosts = true
					so.Harnesses = append(slices.Clone(testHarnesses), node.HarnessInfo{ID: modeltest.Meridian, Name: modeltest.MeridianName},
						node.HarnessInfo{ID: model.HarnessOpenCode, Name: "OpenCode"})
				})
			})
			r := testRun("pid:20:20", model.ActivityRunning, "")
			r.Harness, r.Cwd, r.Terminal, r.RunID = harness, t.TempDir(), model.TerminalTmux, state.RunID("k-1")
			if err := f.srv.opts.State.BeginHosted(node.RunSpec{ID: r.RunID, Harness: harness, Dir: r.Cwd}, testNow); err != nil {
				t.Fatal(err)
			}
			f.node.set(r)
			f.srv.Sync()
			done := func(key, process string) model.Problem {
				t.Helper()
				rec := f.send(t, http.MethodPost, "/v1/agents/"+state.AgentID("local", r.Key)+"/actions/done", hdr(key, "application/json"), `{"process":"`+process+`"}`)
				if rec.Code == http.StatusOK {
					return model.Problem{}
				}
				return decode[model.Problem](t, rec, "application/problem+json")
			}
			if p := done("k-1", ""); p.Type != problemWorking || p.Title != "it is working: say whether to end its "+word {
				t.Errorf("as it works: %+v", p)
			}
			if p := done("k-2", "end"); p.Type != "" {
				t.Fatalf("told to end it: %+v", p)
			}
			if p := done("k-3", "keep"); p.Type != problemEnding || p.Title != "attn is ending its "+word+" already" || !strings.Contains(p.Detail, word) {
				t.Errorf("told to keep it then: %+v", p)
			}
		})
	}
}

// A start that ended at once says how to see why only with a command attn
// knows.
func TestStartExitedInItsOwnWords(t *testing.T) {
	for harness, want := range map[string]string{
		model.HarnessClaude: "Claude exited as it started; to see why, run it in a terminal on box: cd /x && claude --bogus",
		modeltest.Meridian:  "Meridian exited as it started; to see why, run it in a terminal on box: cd /x && mer --bogus",
		"pi":                "pi exited as it started",
	} {
		if got := startExited(model.RunRequest{Harness: harness, Dir: "/x", Args: []string{"--bogus"}}, "box"); got != want {
			t.Errorf("%s: %q\nwant %q", harness, got, want)
		}
	}
}

// A restart that didn't start says so in the agent's harness's words, with its
// own command.
func TestRestartFailureInItsOwnWords(t *testing.T) {
	res := state.Resume{Harness: modeltest.Meridian, Dir: "/Users/test/projects/attn", Session: "mer-1"}
	for _, tt := range []struct {
		err  error
		says string
	}{
		{fmt.Errorf("%w: run r-1 ended", node.ErrExited), "Meridian exited as attn restarted it; to see why, run this in a terminal: cd /Users/test/projects/attn && mer resume mer-1"},
		{node.ErrNoRun, "attn's tmux no longer ran its Meridian as attn went to restart it, so nothing was ended: no such run"},
	} {
		got := restartFailure(tt.err, res, false, node.RunSpec{})
		modeltest.NoClaude(t, got.Text)
		if got.Text != tt.says {
			t.Errorf("%v: %q\nwant %q", tt.err, got.Text, tt.says)
		}
	}
}

// A start on a host whose harness lacks attn's hooks says what they are in that
// harness, a plugin or hooks, and what puts them there: a new agent's own
// command, or, for a resume, which has none, the host's.
func TestStartWithoutHooksSaysWhatTheyAre(t *testing.T) {
	f := newFixture(t, nil)
	f.node.harnesses = append(openCodeHarnesses(), node.HarnessInfo{ID: modeltest.Meridian, Name: "Meridian"})
	for _, tt := range []struct{ harness, dir, want string }{
		{model.HarnessOpenCode, "/x", "attn's plugin isn't in OpenCode on box, so attn wouldn't see its agents: attn new --host box --harness opencode --dir /x --hooks puts it in"},
		{model.HarnessOpenCode, "", "attn's plugin isn't in OpenCode on box, so attn wouldn't see its agents: attn host add box --hooks puts it in"},
		{modeltest.Meridian, "/x", "attn's hooks aren't in Meridian on box, so attn wouldn't see its agents: attn new --host box --harness meridian --dir /x --hooks puts them in"},
		{modeltest.Meridian, "", "attn's hooks aren't in Meridian on box, so attn wouldn't see its agents: attn host add box --hooks puts them in"},
	} {
		if got := f.srv.wordStart(node.ErrNoHooks, tt.harness, "box", tt.dir); got.Error() != tt.want || !errors.Is(got, node.ErrNoHooks) {
			t.Errorf("%s in %q: %q\nwant %q", tt.harness, tt.dir, got, tt.want)
		}
	}
}
