package antigravity

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// An agent that has ended keeps its conversation, whichever agy comes on it or seems
// to. One of another home, or whose home can't be told, isn't taken for the agent by
// what its log or its command line names: it would take the conversation from it, by
// saying later that it is on none.
func TestAnEndedAgentKeepsItsConversation(t *testing.T) {
	const was, comes = 100, 300
	// It lets go of what it holds before the look lets: not one that isn't known to be
	// of this home where attn starts again after that, which loses it (below).
	const lets, looks = 5, 14
	const never = 1000
	other := func(t *testing.T, _ *world) string { return otherHome(t) }
	for _, home := range []struct {
		name string
		path func(t *testing.T, w *world) string
		here bool
		// fails is how many looks at it do.
		fails int
	}{
		{"this home", func(_ *testing.T, w *world) string { return w.home }, true, 0},
		{"a link to it", linkedHome, true, 0},
		{"a link to it, told late", linkedHome, true, 2},
		{"a link to it, never told", linkedHome, true, never},
		{"another", other, false, 0},
		{"another, told late", other, false, 2},
		{"another, never told", other, false, never},
	} {
		for _, by := range []struct {
			name string
			args []string
			on   func(p *proc)
			held bool
		}{
			{"its lock", nil, func(p *proc) { p.holds(convA) }, true},
			{"its database", nil, func(p *proc) { p.opens(convA).shows(convA) }, true},
			{"its log", nil, func(p *proc) { p.shows(convA) }, false},
			{"its command line", []string{"--conversation", convA}, func(*proc) {}, false},
		} {
			// attn starts again before one of the looks.
			for again, when := range map[int]string{1: "at once", 3: "once it was told", 7: "after it let go"} {
				t.Run(home.name+"/"+by.name+"/"+when, func(t *testing.T) {
					t.Parallel()
					inNodesWorld(t, func(t *testing.T, w *world) {
						db := sqlitetest.Open(t)
						w.steps(convA, at(w.now, 1, stepReply, statusDone))
						w.summary(convA, row{title: "Fix the tests"})
						first := w.agy(was).holds(convA)
						ids := map[string]int{state.AgentID("local", node.ProcessKey(was, first.Start)): was}
						d := w.daemonOn(db)
						defer func() { d.stop() }()
						ended := d.look(w, ids)[was].ID
						w.end(was)
						d.look(w, ids)
						if a := d.look(w, ids)[was]; a.Activity != model.ActivityEnded || a.SessionID != convA {
							t.Fatalf("it hasn't ended: %+v", a)
						}

						path, fails := home.path(t, w), home.fails
						w.onStat = func(p string) error {
							if p != path || fails == 0 {
								return nil
							}
							fails--
							return errors.New("not yours")
						}
						p := w.agy(comes, append([]string{"--gemini_dir", path}, by.args...)...)
						by.on(p)
						told := home.here && home.fails < never
						for look := range looks {
							if look == lets && (told || again < lets) {
								p.open = p.open[:2]
							}
							if look == again {
								d.stop()
								d = w.daemonOn(db)
							}
							a := d.look(w, ids)[was]
							if a.ID != ended || a.SessionID != convA {
								t.Errorf("look %d: its record is on %q", look, a.SessionID)
							}
							if live, want := a.Activity != model.ActivityEnded, by.held || told && look >= home.fails; live != want {
								t.Errorf("look %d: the agy is taken for it %t, want %t", look, live, want)
							}
						}
					})
				})
			}
		}
	}
}

// An agy attn can't see enough of for a while, or until it ends, goes on as on record:
// it is unknown, and names no conversation then, or no title or folder, but its agent
// keeps those it had. Without them there would be nothing to resume.
func TestAnAgyThatCantBeToldKeepsItsRecord(t *testing.T) {
	const pid, server, want = 100, 200, "A begun true, /work, Fix the tests"
	alone := func(*testing.T, *world) []string { return nil }
	named := func(*testing.T, *world) []string { return []string{"--conversation", convA} }
	in := func(home func(*testing.T, *world) string) func(*testing.T, *world) []string {
		return func(t *testing.T, w *world) []string { return []string{"--gemini_dir", home(t, w)} }
	}
	holds := func(p *proc) { p.holds(convA) }
	unseen := func(_ *world, p *proc) { p.openErr = errors.New("not yours") }
	for _, tt := range []struct {
		name  string
		args  func(t *testing.T, w *world) []string
		on    func(p *proc)
		do    func(w *world, p *proc) // what happens, before attn starts again or not
		again bool
		lacks string // what its run doesn't name then
	}{
		{"its files can't be seen", alone, holds, unseen, true, "conversation, folder, title"},
		{"its files can't be seen, and its command line names it", named, holds, unseen, true, "folder"},
		{"a server comes, and it holds no lock", named, func(*proc) {}, func(w *world, _ *proc) { w.agy(server, "server", "run").TTY = "" }, false, "conversation, title"},
		{"agy's list can't be read", alone, holds, func(w *world, _ *proc) { w.lockDB(summaries) }, false, "title"},
		{
			"one of another home lets go of a lock here", in(func(t *testing.T, _ *world) string { return otherHome(t) }), holds,
			func(_ *world, p *proc) { p.open = p.open[:2] }, true, "conversation, title",
		},
		{"a link to its home can't be told, and it holds none", in(linkedHome), func(p *proc) { p.shows(convA) }, func(w *world, p *proc) {
			w.onStat = func(path string) error {
				if path == p.argv[2] {
					return errors.New("not yours")
				}
				return nil
			}
		}, true, "conversation, title"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inNodesWorld(t, func(t *testing.T, w *world) {
				db := sqlitetest.Open(t)
				w.steps(convA, at(w.now, 1, stepReply, statusDone))
				w.summary(convA, row{title: "Fix the tests"})
				p := w.agy(pid, tt.args(t, w)...)
				tt.on(p)
				key := node.ProcessKey(pid, p.Start)
				id := state.AgentID("local", key)
				d := w.daemonOn(db)
				defer func() { d.stop() }()
				look := func(when string) model.Agent {
					t.Helper()
					a := d.look(w, map[string]int{id: pid})[pid]
					rec, err := db.Agent(t.Context(), id)
					if err != nil {
						t.Fatal(err)
					}
					if got := fmt.Sprintf("%s begun %t, %s, %s", strings.Replace(rec.SessionID, convA, "A", 1), rec.Begun, rec.Cwd, rec.Title); got != want {
						t.Errorf("%s: %q, want %q", when, got, want)
					}
					return a
				}
				look("before")
				tt.do(w, p)
				if tt.again {
					d.stop()
					d = w.daemonOn(db)
				}
				var a model.Agent
				for i := range homeLooks + 2 {
					a = look(fmt.Sprintf("look %d", i+1))
				}
				var lacks []string
				for _, r := range d.n.Snapshot().Runs {
					for _, its := range [][2]string{{"conversation", r.Conversation.SessionID}, {"folder", r.Cwd}, {"title", r.Conversation.Title}} {
						if r.Key == key && its[1] == "" {
							lacks = append(lacks, its[0])
						}
					}
				}
				if got := strings.Join(lacks, ", "); a.State != model.StateUnknown || got != tt.lacks {
					t.Errorf("it is %s, and its run lacks %q; want it unknown, and %q", a.State, got, tt.lacks)
				}
				w.end(pid)
				look("once it has ended")
			})
		})
	}
}

// What the log of an agy of another home names after one it had here is that home's.
func TestALogOfAnotherHomeAfterOneHere(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := w.agy(300, "--gemini_dir", otherHome(t)).holds(convA)
		want := func(when, id string) {
			t.Helper()
			w.look()
			if got := idsOf(w.look())[300]; got != id {
				t.Errorf("%s it is on %q, want %q", when, got, id)
			}
		}
		want("holding one", convA)
		p.closes(convA)
		want("once it has let go", convA)
		p.shows(convB)
		want("naming another", "")
	})
}
