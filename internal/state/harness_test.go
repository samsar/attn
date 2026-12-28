package state

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// pi is a made-up second harness: what attn keeps of its agents, and asks their
// node, names it, never Claude.
const pi = "pi"

// ofPi returns r as a run of pi's.
func ofPi(r node.Run) node.Run {
	r.Harness = pi
	return r
}

// twoHarnesses returns the health of a node observing Claude and pi every 15 s,
// each going as given.
func twoHarnesses(claude, other node.HarnessHealth) node.Health {
	claude.Harness, other.Harness = "claude", pi
	return node.Health{Interval: 15 * time.Second, Harnesses: []node.HarnessHealth{claude, other}}
}

// bothObserved is the two harnesses' health, each observed at t0 with its
// install naming its version.
var bothObserved = twoHarnesses(
	node.HarnessHealth{LastAttempt: t0, LastSuccess: t0, Path: "/opt/test/claude", Version: "2.1.304"},
	node.HarnessHealth{LastAttempt: t0, LastSuccess: t0, Path: "/opt/test/pi", Version: "0.9.0"},
)

// piFixture returns a fixture whose node runs Claude and pi and starts runs.
func piFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true, harnesses: []node.HarnessInfo{
		{ID: "claude", Name: "Claude Code", Capabilities: []string{"hooks", "restart", "move", "reply"}}, {ID: pi, Name: "Pi", Capabilities: []string{"restart", "reply"}},
	}}
	f.restart()
	return f
}

// An agent of another harness belongs to it for good, in attn.db, the API and
// every query; the board counts outdated agents per harness, and the status
// lists the node's harnesses.
func TestAnAgentOfAnotherHarness(t *testing.T) {
	f := piFixture(t)
	a, b := run("a", model.ActivityRunning, ""), ofPi(run("b", model.ActivityRunning, ""))
	a.Version, b.Version = "2.1.304", "0.8.0"
	f.Apply(node.Snapshot{Runs: []node.Run{a, b}, Health: bothObserved}, t0)
	id := AgentID("local", "b")
	if v := f.agent("b"); v.Harness != pi {
		t.Errorf("its view names %q, want pi", v.Harness)
	}
	if rec, err := f.rec.Agent(t.Context(), id); err != nil || rec.Harness != pi {
		t.Errorf("attn.db: %q, %v; want pi", rec.Harness, err)
	}
	if q, err := f.Transcript(id, ""); err != nil || q.Harness != pi {
		t.Errorf("its transcript: %+v, %v", q, err)
	}
	if q, _, err := f.Work(id); err != nil || q.Harness != pi {
		t.Errorf("its work: %+v, %v", q, err)
	}
	if q, err := f.Facts(id); err != nil || q.Harness != pi {
		t.Errorf("its facts: %+v, %v", q, err)
	}
	board := f.Board("")
	want := []model.HarnessVersions{{ID: "claude", Installed: "2.1.304"}, {ID: pi, Installed: "0.9.0", Behind: 1}}
	if !slices.Equal(board.Harnesses, want) || board.Installed != "2.1.304" || board.Behind != 0 {
		t.Errorf("the board: harnesses %+v, installed %q, behind %d; want %+v, Claude's alone in installed and behind",
			board.Harnesses, board.Installed, board.Behind, want)
	}
	st := f.Status(t0)
	if len(st.Harnesses) != 2 || st.Harnesses[1].ID != pi || st.Harnesses[1].Name != "Pi" || st.Harnesses[1].Default ||
		st.Harnesses[1].Path != "/opt/test/pi" || st.Harnesses[1].Version != "0.9.0" || !st.Harnesses[0].Default || st.Claude.Path != "/opt/test/claude" {
		t.Errorf("the status: harnesses %+v, claude %+v", st.Harnesses, st.Claude)
	}
}

// One harness gone quiet leaves the other's agents alone; its own show as
// unknown, don't end, and come back unchanged. The trust verdict names the
// failing harness.
func TestHealthPerHarness(t *testing.T) {
	f := piFixture(t)
	a, b := run("a", model.ActivityNeedsYou, model.BecauseTurnDone), ofPi(run("b", model.ActivityNeedsYou, model.BecauseTurnDone))
	f.Apply(node.Snapshot{Runs: []node.Run{a, b}, Health: bothObserved}, t0)

	quiet := twoHarnesses(
		node.HarnessHealth{LastAttempt: t0.Add(2 * time.Minute), LastSuccess: t0.Add(2 * time.Minute)},
		node.HarnessHealth{LastAttempt: t0.Add(2 * time.Minute), LastSuccess: t0, FailingSince: t0.Add(30 * time.Second), ConsecutiveFailures: 4, LastError: "boom", Stale: true},
	)
	unknown := b
	unknown.Activity, unknown.Because, unknown.Detail = model.ActivityUnknown, "", "unknown: boom"
	f.Apply(node.Snapshot{Runs: []node.Run{run("a", model.ActivityRunning, ""), unknown}, Health: quiet}, t0.Add(time.Minute))
	if len(f.rec.eventsOf(AgentID("local", "a"), store.EventActivity)) != 1 {
		t.Errorf("Claude's agent's turn: %+v; want it recorded", f.rec.eventsOf(AgentID("local", "a")))
	}
	if events := f.rec.eventsOf(AgentID("local", "b"), store.EventActivity); len(events) != 0 {
		t.Errorf("pi's agent, unknown: %+v; want nothing recorded", events)
	}
	if trust := f.Status(t0.Add(time.Minute)).Trust; trust.Level != model.TrustDegraded || trust.Summary != "pi agents failing since "+clock(t0.Add(30*time.Second))+": boom" {
		t.Errorf("trust %+v; want pi's failure named", trust)
	}

	// Both runs gone from what the node shows: Claude's ended, its agent off
	// the board; pi's, which the node can't see, not.
	f.Apply(node.Snapshot{Health: quiet}, t0.Add(2*time.Minute))
	if _, ok := f.find("a"); ok || len(f.rec.eventsOf(AgentID("local", "a"), store.EventRunEnded)) != 1 {
		t.Errorf("Claude's agent: followed %v, events %+v; want its run ended, the agent gone", ok, f.rec.eventsOf(AgentID("local", "a")))
	}
	if got, ok := f.find("b"); !ok || got.Activity == model.ActivityEnded || len(f.rec.eventsOf(AgentID("local", "b"), store.EventRunEnded)) != 0 {
		t.Errorf("pi's agent: %+v, %v; want it followed, not ended", got, ok)
	}

	// pi observed again with its run as it was: unchanged, since included.
	f.Apply(node.Snapshot{Runs: []node.Run{b}, Health: bothObserved}, t0.Add(3*time.Minute))
	if got := f.agent("b"); got.Activity != model.ActivityNeedsYou || !got.Since.Equal(t0) {
		t.Errorf("pi's agent back: %s since %v; want needing you since %v", got.Activity, got.Since, t0)
	}
	if events := f.rec.eventsOf(AgentID("local", "b"), store.EventActivity); len(events) != 0 {
		t.Errorf("pi's agent back as it was: %+v; want nothing recorded", events)
	}
}

// A run attn starts on another harness is recorded as that harness's; a run its
// runtime lost is resumed on the harness its record names, as is an agent whose
// process ended on its own; a restart starts it again on its harness.
func TestStartsOnAnotherHarness(t *testing.T) {
	f := piFixture(t)
	if err := f.BeginHosted(node.RunSpec{ID: "r-000000000001", Harness: pi, Dir: "/Users/test/projects/pid:42:1", Args: []string{"--fast"}}, t0); err != nil {
		t.Fatal(err)
	}
	if live := f.liveHosted(); len(live) != 1 || live[0].Harness != pi {
		t.Fatalf("recorded %+v, want pi's", live)
	}
	r := hosted(ofPi(run("pid:42:1", model.ActivityNeedsYou, model.BecauseTurnDone)), "r-000000000001")
	r.Version = "0.8.0"
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: bothObserved}, t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0)

	// A restart onto the installed pi, without saving first.
	if _, _, err := f.BeginRestart(AgentID("local", "pid:42:1"), model.RestartRequest{NoSave: true}, "k-restart", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: bothObserved}, t0.Add(time.Minute))
	steps := f.RestartSteps()
	if len(steps) != 1 || steps[0].Start == nil || steps[0].Start.Harness != pi || steps[0].Start.Op.Version != "0.9.0" {
		t.Fatalf("restart steps %+v; want its start, on pi, onto 0.9.0", steps)
	}
	if _, err := f.CancelRestart(AgentID("local", "pid:42:1"), t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	// The runtime loses it: resumed on pi, as its record says.
	f.Apply(node.Snapshot{Health: bothObserved}, t0.Add(2*time.Minute))
	j := f.JudgeHosting(node.Hosting{}, t0.Add(3*time.Minute))
	if len(j.Resumes) != 1 || j.Resumes[0].Harness != pi {
		t.Fatalf("judged %+v; want a resume on pi", j)
	}
	if live := f.liveHosted(); len(live) != 1 || live[0].Harness != pi {
		t.Errorf("the resume's run: %+v, want pi's", live)
	}
	f.ResumeFailed(j.Resumes[0].Op.ID, Reason{Text: "a test's"}, t0.Add(3*time.Minute))

	// Its process gone, you resume it: on pi, its agent's harness.
	res, ok, err := f.BeginResume(AgentID("local", "pid:42:1"), "k-u", t0.Add(4*time.Minute))
	if err != nil || !ok || res.Harness != pi {
		t.Errorf("resumed %+v, %v, %v; want on pi", res, ok, err)
	}
}

// An agent keeps its harness for good: its run is judged by the agent's own
// harness, whatever harness the node says the run is. With pi quiet, its
// agent's run reported as Claude's records nothing and comes back as it was.
func TestARunJudgedByItsAgentsHarness(t *testing.T) {
	f := piFixture(t)
	b := ofPi(run("b", model.ActivityNeedsYou, model.BecauseTurnDone))
	f.Apply(node.Snapshot{Runs: []node.Run{b}, Health: bothObserved}, t0)

	quiet := twoHarnesses(
		node.HarnessHealth{LastAttempt: t0.Add(time.Minute), LastSuccess: t0.Add(time.Minute)},
		node.HarnessHealth{LastAttempt: t0.Add(time.Minute), LastSuccess: t0, FailingSince: t0.Add(30 * time.Second), ConsecutiveFailures: 4, LastError: "boom", Stale: true},
	)
	claudes := run("b", model.ActivityUnknown, "")
	claudes.Detail = "unknown: boom"
	f.Apply(node.Snapshot{Runs: []node.Run{claudes}, Health: quiet}, t0.Add(time.Minute))
	if events := f.rec.eventsOf(AgentID("local", "b"), store.EventActivity); len(events) != 0 {
		t.Errorf("pi's agent, its run said to be Claude's: %+v; want nothing recorded, pi being quiet", events)
	}
	if got := f.agent("b"); got.Harness != pi {
		t.Errorf("its view names %q, want pi", got.Harness)
	}

	f.Apply(node.Snapshot{Runs: []node.Run{b}, Health: bothObserved}, t0.Add(3*time.Minute))
	if got := f.agent("b"); got.Activity != model.ActivityNeedsYou || !got.Since.Equal(t0) {
		t.Errorf("pi's agent back: %s since %v; want needing you since %v", got.Activity, got.Since, t0)
	}
}

// A run naming no harness the node runs is a node bug: it is skipped, logged
// once and counted, while every other run's writes go in, and its agent is left
// as it was.
func TestARunOfNoHarness(t *testing.T) {
	f := newFixture(t)
	a, nameless, unlisted := run("a", model.ActivityNeedsYou, model.BecauseTurnDone), run("b", model.ActivityRunning, ""), run("c", model.ActivityRunning, "")
	nameless.Harness, unlisted.Harness = "", pi
	f.Apply(snapshot(a, nameless, unlisted), t0)
	id := AgentID("local", "a")
	if rec, err := f.rec.Agent(t.Context(), id); err != nil || rec.Harness != "claude" || len(f.rec.eventsOf(id, store.EventAdopted)) != 1 {
		t.Errorf("the other agent: %+v, %v, events %+v; want it in attn.db, adopted", rec, err, f.rec.eventsOf(id))
	}
	for _, key := range []string{"b", "c"} {
		if _, err := f.rec.Agent(t.Context(), AgentID("local", key)); !isNotFound(err) {
			t.Errorf("%s: %v; want no agent of it", key, err)
		}
		if _, ok := f.find(key); ok {
			t.Errorf("%s: shown; want it skipped", key)
		}
	}
	if st := f.Status(t0); st.Trust.Level != model.TrustOK || st.Poll.SkippedEntries != 2 {
		t.Errorf("trust %+v, skipped entries %d; want ok, the two counted", st.Trust, st.Poll.SkippedEntries)
	}

	f.Apply(snapshot(a, nameless, unlisted), t0.Add(time.Second))
	logs := f.logs.String()
	for _, want := range []string{`"msg":"skipped a run of no harness the node runs","run":"b","harness":""`, `"msg":"skipped a run of no harness the node runs","run":"c","harness":"pi"`} {
		if n := strings.Count(logs, want); n != 1 {
			t.Errorf("%d lines %s; want one, at the first poll alone, in:\n%s", n, want, logs)
		}
	}
	if strings.Contains(logs, "title b") || strings.Contains(logs, "/Users/test/projects/b") {
		t.Errorf("the log names the run's title or folder:\n%s", logs)
	}

	// Its run reported as of no harness, the agent isn't ended.
	a.Harness = ""
	f.Apply(snapshot(a), t0.Add(2*time.Second))
	if got, ok := f.find("a"); !ok || got.Activity == model.ActivityEnded || len(f.rec.eventsOf(id, store.EventRunEnded)) != 0 {
		t.Errorf("its run naming none: %+v, %v, events %+v; want it as it was", got, ok, f.rec.eventsOf(id))
	}
	if st := f.Status(t0); st.Poll.SkippedEntries != 1 {
		t.Errorf("skipped entries %d, want its run alone", st.Poll.SkippedEntries)
	}
}

// Saving first, RestartAll takes each agent whose own harness runs attn's
// hooks, and, where that leaves none, refuses naming the hooks.
func TestRestartAllByEachAgentsHooks(t *testing.T) {
	f := piFixture(t)
	for _, spec := range []node.RunSpec{
		{ID: "r-000000000001", Harness: "claude", Dir: "/Users/test/projects/pid:42:1"},
		{ID: "r-000000000002", Harness: pi, Dir: "/Users/test/projects/pid:43:1"},
	} {
		if err := f.BeginHosted(spec, t0); err != nil {
			t.Fatal(err)
		}
	}
	a := hosted(run("pid:42:1", model.ActivityNeedsYou, model.BecauseTurnDone), "r-000000000001")
	b := hosted(ofPi(run("pid:43:1", model.ActivityNeedsYou, model.BecauseTurnDone)), "r-000000000002")
	a.Version, b.Version = "2.1.300", "0.8.0"
	piHooked := twoHarnesses(
		node.HarnessHealth{LastAttempt: t0, LastSuccess: t0, Version: "2.1.304"},
		node.HarnessHealth{LastAttempt: t0, LastSuccess: t0, Version: "0.9.0", Hooks: model.Hooks{Installed: true}},
	)
	f.Apply(node.Snapshot{Runs: []node.Run{a, b}, Health: piHooked}, t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001", "r-000000000002"}}, t0)

	ops, err := f.RestartAll(model.RestartRequest{}, nextKey(), t0.Add(time.Second))
	if err != nil || len(ops) != 1 || ops[0].Agent != AgentID("local", "pid:43:1") || !ops[0].Save {
		t.Fatalf("RestartAll = %+v, %v; want pi's agent alone, saving first", ops, err)
	}
	// Only Claude's agent left, its harness without attn's hooks.
	if _, err := f.RestartAll(model.RestartRequest{}, nextKey(), t0.Add(2*time.Second)); !errors.Is(err, ErrCantRestart) || err.Error() != claudes(whyNoHooks) {
		t.Errorf("Claude's alone left: %v; want %q", err, claudes(whyNoHooks))
	}
}

// Without a default, runs start on Claude; a default the node doesn't run is
// logged as an error.
func TestTheDefaultHarness(t *testing.T) {
	for _, tt := range []struct {
		def, want string
		logged    bool
	}{{"", "claude", false}, {"claude", "claude", false}, {pi, pi, true}} {
		var logs strings.Builder
		st, err := New(Options{
			Start: t0, NodeID: "local", Harnesses: []node.HarnessInfo{{ID: "claude", Name: "Claude Code"}}, DefaultHarness: tt.def,
			Store: sqlitetest.Open(t), Log: slog.New(slog.NewJSONHandler(&logs, nil)),
		})
		logged := strings.Contains(logs.String(), `"level":"ERROR","msg":"the default harness isn't one the node runs","harness":"`+tt.want+`","runs":["claude"]`)
		if err != nil || st.DefaultHarness() != tt.want || logged != tt.logged {
			t.Errorf("DefaultHarness %q: %v, %q, logged %v; want %q, logged %v\n%s", tt.def, err, st.DefaultHarness(), logged, tt.want, tt.logged, logs.String())
		}
	}
}

// With none named, runs start on the first harness that is installed, as it is
// installed, and stay on one that goes missing, as while it updates itself; with
// none installed at all, the summary says which attn runs.
func TestTheDefaultHarnessIsOneThatIsHere(t *testing.T) {
	st, err := New(Options{
		Start: t0, NodeID: "local", Harnesses: []node.HarnessInfo{{ID: "claude", Name: "Claude Code"}, {ID: "codex", Name: "Codex"}},
		Store: sqlitetest.Open(t), Log: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ claude, codex, want, summary string }{
		{"", "", "claude", "no coding agent found here: attn shows claude, codex once one is installed"},
		{"", "/opt/test/codex", "codex", "no agents running"},
		{"/opt/test/claude", "/opt/test/codex", "claude", "no agents running"},
		{"", "/opt/test/codex", "claude", "no agents running"},
	} {
		st.Apply(node.Snapshot{Health: node.Health{Harnesses: []node.HarnessHealth{
			{Harness: "claude", LastSuccess: t0, Path: tt.claude}, {Harness: "codex", LastSuccess: t0, Path: tt.codex},
		}}}, t0)
		status := st.Status(t0)
		if status.Trust.Level != model.TrustOK || status.Trust.Summary != tt.summary || status.NoneInstalled() != (tt.claude+tt.codex == "") {
			t.Errorf("claude %q, codex %q: %+v", tt.claude, tt.codex, status.Trust)
		}
		for _, hs := range status.Harnesses {
			if hs.Default != (hs.ID == tt.want) || hs.Missing != (hs.Path == "") {
				t.Errorf("claude %q, codex %q: %+v, want %s the default", tt.claude, tt.codex, hs, tt.want)
			}
		}
	}
}

// No spec or query the state hands a node names Claude: each names the agent's
// or hosted run's harness. HarnessClaude is only the default and the harness of
// the legacy single-harness fields.
func TestNoSpecOrQueryNamesClaude(t *testing.T) {
	fset := token.NewFileSet()
	checked := 0
	for _, dir := range []string{".", "../api"} {
		paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			name := filepath.Base(path)
			if strings.HasSuffix(name, "_test.go") || dir == "." && name == "status.go" {
				continue
			}
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.FuncDecl:
					return dir != "." || n.Recv == nil || n.Name.Name != "Board"
				case *ast.CompositeLit:
					typ, ok := specOrQuery(n.Type)
					if !ok {
						return true
					}
					checked++
					ast.Inspect(n, func(m ast.Node) bool {
						if namesClaude(m) {
							t.Errorf("%s: a %s names Claude; name the agent's harness, or the hosted run's", fset.Position(m.Pos()), typ)
						}
						return true
					})
					return false
				}
				return true
			})
		}
	}
	if checked == 0 {
		t.Fatal("no spec or query found to check")
	}
}

// specOrQuery returns the type e names when it is a node contract spec or query
// (node.RunSpec, node.RestartSpec, node.*Query).
func specOrQuery(e ast.Expr) (string, bool) {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	pkg, ok := sel.X.(*ast.Ident)
	name := sel.Sel.Name
	return "node." + name, ok && pkg.Name == "node" && (name == "RunSpec" || name == "RestartSpec" || strings.HasSuffix(name, "Query"))
}

// namesClaude reports whether n is HarnessClaude (the state's or model's) or
// Claude's id spelled out.
func namesClaude(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.Ident:
		return n.Name == "HarnessClaude"
	case *ast.BasicLit:
		return n.Kind == token.STRING && n.Value == `"claude"`
	}
	return false
}
