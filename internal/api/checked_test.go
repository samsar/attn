package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

const (
	firstSession = "00000000-0000-4000-8000-000000000020"
	nextSession  = "00000000-0000-4000-8000-000000000021"
)

// stepKind is a move or a restart, for a test of both.
type stepKind struct {
	name  string
	opens func(t *testing.T, db store.Store) (*fixture, node.Run)
	asks  func(t *testing.T, f *fixture, r node.Run) (int, model.Operation)
	takes func(f *fixture, ctx context.Context)
	// ended is how many sessions f's node ended, and starts what it started.
	ended  func(f *fixture) int
	starts func(f *fixture) []node.RunSpec
}

var stepKinds = []stepKind{
	{
		name:   "a move",
		opens:  moveFixtureOn,
		asks:   func(t *testing.T, f *fixture, r node.Run) (int, model.Operation) { return f.moveAgent(t, r, "k-m9") },
		takes:  (*fixture).takeMoveSteps,
		ended:  func(f *fixture) int { return len(f.node.ended) },
		starts: func(f *fixture) []node.RunSpec { return f.node.Starts() },
	},
	{
		name: "a restart",
		opens: func(t *testing.T, db store.Store) (*fixture, node.Run) {
			f, runs := hostingFixture(t, db, "pid:20:20")
			return f, behindIn(f, runs["pid:20:20"])
		},
		asks: func(t *testing.T, f *fixture, r node.Run) (int, model.Operation) {
			return f.restartAgent(t, r, "k-r9", false)
		},
		takes: (*fixture).takeRestartSteps,
		ended: func(f *fixture) int { return len(f.node.Restarts()) },
		starts: func(f *fixture) []node.RunSpec {
			restarts := f.node.Restarts()
			specs := make([]node.RunSpec, 0, len(restarts))
			for _, spec := range restarts {
				specs = append(specs, spec.RunSpec)
			}
			return specs
		},
	},
}

// open asks for k's step of an agent at its prompt in firstSession, where
// something was said or, unless begun, nothing yet.
func (k stepKind) open(t *testing.T, db store.Store, begun bool) (*fixture, node.Run, model.Operation) {
	t.Helper()
	f, r := k.opens(t, db)
	r.Conversation.SessionID, r.Conversation.Title = firstSession, "fix the parser"
	if !begun {
		r.Conversation.Title = ""
	}
	f.node.set(r)
	f.srv.Sync()
	code, op := k.asks(t, f, r)
	if code >= 300 {
		t.Fatalf("asked for %s: %d", k.name, code)
	}
	return f, r, op
}

// goesOn has f's daemon take the steps that are due and look again, for as long
// as one that goes on could take.
func (k stepKind) goesOn(ctx context.Context, f *fixture) {
	for range 6 {
		k.takes(f, ctx)
		f.srv.Sync()
	}
}

// finds has every Look of f's node find r from now on.
func (n *fakeNode) finds(r node.Run) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.sees = []node.Run{r}
}

// transcriptsOf finds the transcripts of the conversations it names.
type transcriptsOf []string

func (has transcriptsOf) Read(_ context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	return model.Transcript{SessionID: q.SessionID, Records: []model.Record{}, Missing: !slices.Contains(has, q.SessionID)}, nil
}

// checking finds every transcript, and is called as a check asks for one.
type checking func()

func (asked checking) Read(ctx context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	asked()
	return present{}.Read(ctx, q)
}

// A move and a restart end a session only on what they were checked for. Where
// the look before the end finds that the conversation has begun since, or another
// one, they are checked anew first: how it starts goes by that, and one that can't
// be resumed is found out before anything ends.
func TestAStepGoesByWhatItsLookFinds(t *testing.T) {
	for _, tt := range []struct {
		name string
		// begun says that something had been said before the look, which finds
		// the conversation finds, untitled where nothing was said there, and then
		// the transcripts left.
		begun, untitled bool
		finds           string
		left            transcriptsOf
		resume, begin   string
		fails           string
	}{
		{name: "a whole first turn", finds: firstSession, left: transcriptsOf{firstSession}, resume: firstSession},
		{name: "a whole first turn, of which nothing is kept", finds: firstSession, fails: state.WhyNoTranscript},
		{
			name: "another conversation, nothing said in it", begun: true, untitled: true, finds: nextSession,
			left: transcriptsOf{firstSession}, begin: nextSession,
		},
		{name: "another conversation, a whole turn in it", finds: nextSession, left: transcriptsOf{nextSession}, resume: nextSession},
		{name: "another conversation, of which nothing is kept", begun: true, finds: nextSession, left: transcriptsOf{firstSession}, fails: state.WhyNoTranscript},
	} {
		for _, k := range stepKinds {
			t.Run(k.name+", "+tt.name, func(t *testing.T) {
				f, r, op := k.open(t, sqlitetest.Open(t), tt.begun)
				f.node.transcripts = transcriptsOf{}
				if tt.begun {
					f.node.transcripts = transcriptsOf{firstSession}
				}
				found := r
				found.Conversation.SessionID, found.Conversation.Title = tt.finds, "fix the parser"
				if tt.untitled {
					found.Conversation.Title = ""
				}
				f.node.finds(found)
				f.node.looked = func() { f.node.transcripts = tt.left }
				k.goesOn(t.Context(), f)

				got, _ := f.srv.opts.State.Operation(op.ID)
				if tt.fails != "" {
					if got.State != model.OperationFailed || got.Detail != tt.fails || k.ended(f) != 0 {
						t.Errorf("%s: %q, ended %d; want it failed, %q, nothing ended", got.State, got.Detail, k.ended(f), tt.fails)
					}
					return
				}
				starts := k.starts(f)
				if k.ended(f) != 1 || len(starts) != 1 || starts[0].Resume != tt.resume || starts[0].Begin != tt.begin {
					t.Errorf("ended %d, started %+v; want one, resume %q, begin %q", k.ended(f), starts, tt.resume, tt.begin)
				}
				if f.node.looks != 2 {
					t.Errorf("%d looks; want another after it was checked anew", f.node.looks)
				}
			})
		}
	}
}

// A move goes on in the folder its session is in: one that is gone by the look
// before the end fails it, nothing ended.
func TestAMoveWhoseFolderIsGoneByItsLook(t *testing.T) {
	k := stepKinds[0]
	f, r, op := k.open(t, sqlitetest.Open(t), true)
	r.Cwd = filepath.Join(t.TempDir(), "gone")
	f.node.finds(r)
	k.goesOn(t.Context(), f)
	got, _ := f.srv.opts.State.Operation(op.ID)
	if _, err := os.Stat(r.Cwd); err == nil || got.State != model.OperationFailed || !strings.Contains(got.Detail, "gone") || k.ended(f) != 0 {
		t.Errorf("%s: %q, ended %d; want it failed, its folder gone, nothing ended", got.State, got.Detail, k.ended(f))
	}
}

// A turn begun as a move or a restart is checked anew isn't cut off: nothing is
// checked between the last look and the end.
func TestATurnBegunAsAStepIsCheckedAnew(t *testing.T) {
	for _, k := range stepKinds {
		t.Run(k.name, func(t *testing.T) {
			f, r, op := k.open(t, sqlitetest.Open(t), false)
			begun := r
			begun.Conversation.Title = "fix the parser"
			busy := begun
			busy.Activity, busy.Because = model.ActivityRunning, ""
			checks := 0
			f.node.transcripts = checking(func() {
				if checks++; checks == 2 {
					f.node.finds(busy)
				}
			})
			f.node.finds(begun)
			k.goesOn(t.Context(), f)
			if got, _ := f.srv.opts.State.Operation(op.ID); got.State != model.OperationWaiting || k.ended(f) != 0 || f.node.looks != 2 {
				t.Fatalf("a turn begun in the second check: %s, ended %d, %d looks; want it waiting, nothing ended, after two", got.State, k.ended(f), f.node.looks)
			}
			f.node.finds(begun)
			f.node.set(begun)
			f.srv.Sync()
			k.goesOn(t.Context(), f)
			if starts := k.starts(f); k.ended(f) != 1 || len(starts) != 1 || starts[0].Resume != firstSession {
				t.Errorf("its turn over: ended %d, started %+v; want one, resumed", k.ended(f), starts)
			}
		})
	}
}

// A move or a restart that finds another conversation at each look gives up, in
// words, rather than check and look on and on; its agent goes on as it is.
func TestAStepWhoseConversationKeepsChanging(t *testing.T) {
	for _, k := range stepKinds {
		t.Run(k.name, func(t *testing.T) {
			f, r, op := k.open(t, sqlitetest.Open(t), true)
			another := func() {
				r.Conversation.SessionID = fmt.Sprintf("00000000-0000-4000-8000-%012d", 100+f.node.looks)
				f.node.sees = []node.Run{r}
			}
			another()
			f.node.looked = another
			k.goesOn(t.Context(), f)
			got, _ := f.srv.opts.State.Operation(op.ID)
			if got.State != model.OperationFailed || !strings.Contains(got.Detail, "kept changing") || k.ended(f) != 0 || f.node.looks != 3 {
				t.Errorf("%s: %q, ended %d, %d looks; want it failed, saying so, nothing ended, after three", got.State, got.Detail, k.ended(f), f.node.looks)
			}
			if a := f.agentOf(t, r.Key); a.State != model.StateNeedsYou || a.Move != nil || a.Restart != nil || strings.Contains(a.Detail, "couldn't resume") {
				t.Errorf("its agent: %+v; want it as it was", a)
			}
		})
	}
}

// A daemon that stops as it checks anew what its look found has ended nothing: the
// next one takes the move or the restart up, and ends and starts it once.
func TestAStepCutShortAsItIsCheckedAnew(t *testing.T) {
	for _, k := range stepKinds {
		t.Run(k.name, func(t *testing.T) {
			db := sqlitetest.Open(t)
			f, r, op := k.open(t, db, false)
			begun := r
			begun.Conversation.Title = "fix the parser"
			stopping, stop := context.WithCancel(t.Context())
			checks := 0
			f.node.transcripts = checking(func() {
				if checks++; checks == 2 {
					stop()
				}
			})
			f.node.finds(begun)
			k.goesOn(stopping, f)
			if got, _ := f.srv.opts.State.Operation(op.ID); got.State != model.OperationWaiting || k.ended(f) != 0 || stopping.Err() == nil {
				t.Fatalf("cut short: %s, ended %d, %d checks; want it waiting, nothing ended, in the second", got.State, k.ended(f), checks)
			}

			next := newFixture(t, func(o *Options) {
				o.State = newTestState(t, db, func(so *state.Options) { so.Hosts = true })
				o.LoginEnv = func(context.Context) ([]string, error) { return loginEnv, nil }
			}, begun)
			next.node.transcripts = present{}
			k.goesOn(t.Context(), next)
			if starts := k.starts(next); k.ended(next) != 1 || len(starts) != 1 || starts[0].Resume != firstSession {
				got, _ := next.srv.opts.State.Operation(op.ID)
				t.Errorf("the next daemon: %s, %q, ended %d, started %+v; want one, resumed", got.State, got.Detail, k.ended(next), starts)
			}
		})
	}
}
