package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/provider/builtins"
	"github.com/samsar/attn/internal/provider/providertest"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// testFleet holds the fixture's node, as local, and the box's.
type testFleet struct {
	local, box node.Node
}

func (f testFleet) For(host string) (node.Node, bool) {
	switch host {
	case model.HostLocal:
		return f.local, true
	case "box":
		return f.box, true
	}
	return nil, false
}

func (testFleet) Hosts() []model.Host {
	return []model.Host{
		{Name: model.HostLocal, Kind: model.HostKindLocal, State: model.HostConnected, Node: &model.HostNode{ID: "local", Machine: "test-mac"}},
		{Name: "box", Kind: model.HostKindExec, State: model.HostConnected, Node: &model.HostNode{ID: "n-0123456789ab", Machine: "box-machine"}},
	}
}

// answeringHosts has o's node report, as a fleet does, that each of hosts
// answers, its handshake listing Claude, the harness by which the state
// places their runs.
func answeringHosts(o *Options, hosts ...string) {
	n := o.Node.(*fakeNode)
	for _, h := range hosts {
		n.snap.Hosts = append(n.snap.Hosts, node.Host{Name: h, Answering: true, Harnesses: []string{"claude"}})
	}
}

// onHost is a run on host, as the fleet shows it.
func onHost(host, key string) node.Run {
	r := testRun(node.OnHost(host, key), model.ActivityNeedsYou, model.BecauseTurnDone)
	r.Host = host
	r.Conversation.SessionID = "00000000-0000-4000-8000-00000000b0c5"
	return r
}

// Without hosts, GET /v1/hosts is just this Mac's node.
func TestHostsAlone(t *testing.T) {
	f := newFixture(t, nil)
	got := decode[model.Hosts](t, f.do(t, http.MethodGet, "/v1/hosts", nil), "application/json")
	if len(got.Hosts) != 1 || got.Hosts[0].Name != model.HostLocal || got.Hosts[0].Kind != model.HostKindLocal ||
		got.Hosts[0].State != model.HostConnected || got.Hosts[0].Node == nil || *got.Hosts[0].Node != (model.HostNode{ID: "local", Machine: "test-mac"}) {
		t.Errorf("hosts %+v", got)
	}
}

// The machines attn made that no host holds are served beside the hosts,
// and the key is absent where there is none.
func TestKeptMachines(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.Hosts, o.Machines = specHosts{}, specMachines{} })
	got := decode[model.Hosts](t, f.do(t, http.MethodGet, "/v1/hosts", nil), "application/json")
	if len(got.Kept) != 2 || got.Kept[0] != (model.KeptMachine{Provider: "exe", Machine: "sb3-3fa9c2", Name: "sb3", State: model.MachineAsleep,
		Location: "sb3-3fa9c2 (lon)", Kind: "standalone"}) || got.Kept[1].Name != "" {
		t.Errorf("kept %+v", got.Kept)
	}
	for name, machines := range map[string]Machines{"no provider hosts": nil, "none kept": noneKept{}} {
		f := newFixture(t, func(o *Options) { o.Hosts, o.Machines = specHosts{}, machines })
		if rec := f.do(t, http.MethodGet, "/v1/hosts", nil); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "\"kept\":[") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
}

// noneKept is provider hosts beside which attn keeps no machine.
type noneKept struct{ specMachines }

func (noneKept) Kept() []model.KeptMachine { return nil }

// GET /v1/providers is each provider built in, in the server's order: what
// it can do, the ceiling where it makes machines, and the options a form
// offers; it lists no machine. A provider that can't say what it is is
// left out, and a server of none answers an empty list.
func TestProviders(t *testing.T) {
	lame := &providertest.Fake{Faults: map[provider.Verb]providertest.Fault{provider.VerbInfo: {Malformed: true}}}
	made := &providertest.Fake{About: provider.Info{Name: "made", Capabilities: []provider.Verb{provider.VerbCreate, provider.VerbDestroy}}}
	log := slog.New(slog.DiscardHandler)
	f := newFixture(t, func(o *Options) {
		o.Providers = append(specProviders(), provider.NewCalls("lame", lame, log), provider.NewCalls("made", made, log))
	})
	rec := f.do(t, http.MethodGet, "/v1/providers", nil)
	want := `{"providers":[` +
		`{"name":"exe","capabilities":["create","start","pause","destroy"],"max_created":3,"options":[{"name":"standalone","kind":"flag",` +
		`"words":"billed by the second while it runs, not for CPU and memory while paused; your plan must allow it"}]},` +
		`{"name":"fx","capabilities":["stop"]},{"name":"made","capabilities":["create","destroy"],"max_created":3}]}`
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || got != want {
		t.Errorf("providers: %d\n%s\nwant\n%s", rec.Code, got, want)
	}
	if asked := made.Asked(); slices.Contains(asked, provider.VerbList) {
		t.Errorf("the route asked %q", asked)
	}
	if rec := newFixture(t, nil).do(t, http.MethodGet, "/v1/providers", nil); strings.TrimSpace(rec.Body.String()) != `{"providers":[]}` {
		t.Errorf("none built in: %s", rec.Body)
	}
}

// GET /v1/providers serves the providers of this build, asking none a
// call that runs a process.
func TestProvidersBuiltIn(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	set := provider.ForHosts(nil, config.Providers{}, builtins.All(builtins.Options{Log: log}), log)
	f := newFixture(t, func(o *Options) { o.Providers = set.BuiltIn() })
	got := decode[model.Providers](t, f.do(t, http.MethodGet, "/v1/providers", nil), "application/json")
	names := make([]string, 0, len(got.Providers))
	for _, p := range got.Providers {
		names = append(names, p.Name)
		if !p.Creates() || p.MaxCreated != provider.MaxCreated {
			t.Errorf("%+v", p)
		}
	}
	if !slices.Equal(names, builtIn) {
		t.Errorf("served %q, want %q", names, builtIn)
	}
}

// A host's agent belongs to its run's host: its host_name is that node's
// machine, and its transcript, work and facts are read from that node (a
// local agent's from the local node); an agent of a host config.yaml no
// longer names has nothing to read.
func TestAHostsAgent(t *testing.T) {
	box := newFakeNode()
	f := newFixture(t, func(o *Options) { o.Hosts = testFleet{local: o.Node, box: box}; answeringHosts(o, "box", "gone") },
		onHost("box", "pid:7:7"), onHost("gone", "pid:8:8"), testRun("pid:1:1", model.ActivityRunning, ""))
	boxed := state.AgentID("box", "box/pid:7:7")
	d := decode[model.AgentDetail](t, f.do(t, http.MethodGet, "/v1/agents/"+boxed, nil), "application/json")
	if d.Agent.Host != "box" || d.HostName != "box-machine" || !d.Agent.Remote() {
		t.Errorf("the box's agent: host %q, host_name %q", d.Agent.Host, d.HostName)
	}
	for _, tab := range []string{"/transcript", "/work", "/facts"} {
		if rec := f.do(t, http.MethodGet, "/v1/agents/"+boxed+tab, nil); rec.Code != http.StatusOK {
			t.Errorf("%s: %d %s", tab, rec.Code, rec.Body)
		}
	}
	box.mu.Lock()
	asked := len(box.queries) == 1 && len(box.workQueries) == 1 && len(box.factQueries) == 1 && box.queries[0].SessionID == "00000000-0000-4000-8000-00000000b0c5"
	box.mu.Unlock()
	f.node.mu.Lock()
	local := len(f.node.queries) + len(f.node.workQueries) + len(f.node.factQueries)
	f.node.mu.Unlock()
	if !asked || local != 0 {
		t.Errorf("the box's node was asked %+v, %+v, %+v; the local node %d times", box.queries, box.workQueries, box.factQueries, local)
	}
	mine := state.AgentID(model.HostLocal, "pid:1:1")
	if d := decode[model.AgentDetail](t, f.do(t, http.MethodGet, "/v1/agents/"+mine, nil), "application/json"); d.HostName != "test-mac" || d.Agent.Remote() {
		t.Errorf("the local agent: host %q, host_name %q", d.Agent.Host, d.HostName)
	}
	if rec := f.do(t, http.MethodGet, "/v1/agents/"+mine+"/transcript", nil); rec.Code != http.StatusOK || len(f.node.queries) != 1 {
		t.Errorf("the local agent's transcript: %d, the local node asked %d times", rec.Code, len(f.node.queries))
	}
	gone := state.AgentID("gone", "gone/pid:8:8")
	rec := f.do(t, http.MethodGet, "/v1/agents/"+gone+"/transcript", nil)
	if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusNotFound || !strings.Contains(p.Detail, "ran on gone, which config.yaml no longer names") {
		t.Errorf("an agent of a host no longer held: %d %+v", rec.Code, p)
	}
}

// errBoxDown is the box's node not answering, as a Remote reports it.
var errBoxDown = fmt.Errorf("box offline since 12:39:02 (docker exited (exit status 1)): %w", node.ErrNotAnswering)

// unanswering reads nothing from a host that isn't answering.
type unanswering struct{}

func (unanswering) Read(context.Context, node.TranscriptQuery) (model.Transcript, error) {
	return model.Transcript{}, errBoxDown
}
func (unanswering) Work(context.Context, node.WorkQuery) (model.Work, error) {
	return model.Work{}, errBoxDown
}
func (unanswering) Facts(context.Context, node.FactsQuery) (model.Facts, error) {
	return model.Facts{}, errBoxDown
}

// withBoxDown is a fixture whose box holds runs, its node not answering.
func withBoxDown(t *testing.T, runs ...node.Run) *fixture {
	t.Helper()
	box := newFakeNode()
	box.transcripts, box.works, box.facts = unanswering{}, unanswering{}, unanswering{}
	f := newFixture(t, func(o *Options) { o.Hosts = testFleet{local: o.Node, box: box}; answeringHosts(o, "box") }, runs...)
	f.node.readErr = errBoxDown // the fleet's Process goes to the box's node
	return f
}

// A read of an agent whose host isn't answering is its own 503, worded as
// its card is, to retry a few seconds later: not a daemon failure, so logged
// at debug, never as an error.
func TestAHostNotAnswering(t *testing.T) {
	f := withBoxDown(t, onHost("box", "pid:7:7"))
	boxed := state.AgentID("box", "box/pid:7:7")
	for _, tab := range []string{"/process", "/transcript", "/work", "/facts"} {
		rec := f.do(t, http.MethodGet, "/v1/agents/"+boxed+tab, nil)
		p := decode[model.Problem](t, rec, "application/problem+json")
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "5" || p.Type != problemHostNotAnswering ||
			!strings.HasPrefix(p.Detail, "box offline since 12:39:02") {
			t.Errorf("%s: %d, Retry-After %q, %+v", tab, rec.Code, rec.Header().Get("Retry-After"), p)
		}
	}
	if logs := f.log.String(); strings.Contains(logs, `"level":"ERROR"`) {
		t.Errorf("a host not answering logged an error: %s", logs)
	}
}

// loggingNode is the fixture's node holding hosts whose logs it reads: the
// records it holds, which Sync takes or refuses, and the state's position,
// as Sync reports it.
type loggingNode struct {
	*fakeNode
	mu        sync.Mutex
	pending   []node.HostRecord
	took      []string
	refused   []string
	committed []map[string]node.Position
}

func (n *loggingNode) hold(recs ...node.HostRecord) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.pending = append(n.pending, recs...)
}

func (n *loggingNode) Pending() []node.HostRecord {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.pending)
}

func (n *loggingNode) Took(host string, seq uint64) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.took = append(n.took, fmt.Sprintf("%s %d", host, seq))
	n.pending = slices.DeleteFunc(n.pending, func(r node.HostRecord) bool { return r.Host == host && r.Position.Seq == seq })
}

func (n *loggingNode) Refused(host string, seq uint64, _ error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.refused = append(n.refused, fmt.Sprintf("%s %d", host, seq))
}

func (n *loggingNode) Committed(p map[string]node.Position) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.committed = append(n.committed, p)
}

// boxAt is the box's record seq, taken at at, with its runs after it.
func boxAt(host string, seq uint64, at time.Time, runs ...node.Run) node.HostRecord {
	return node.HostRecord{Host: host, Harnesses: []string{"claude"}, Position: node.Position{Node: "n-0123456789ab", Epoch: "0a1b2c3d", Seq: seq, At: at},
		Runs: runs, Exits: map[string]model.Exit{}}
}

// Sync takes each host's records before its snapshot, in order, each dated
// by its record; one the state refuses holds back that host's later ones
// until the next sync; and it tells the node what was committed, which it
// acknowledges.
func TestSyncTakesRecordsFirst(t *testing.T) {
	var n *loggingNode
	running := onHost("box", "pid:7:7")
	running.Activity, running.Because = model.ActivityRunning, ""
	now := testNow.Add(-10 * time.Minute)
	f := newFixture(t, func(o *Options) {
		o.Now = func() time.Time { return now }
		n = &loggingNode{fakeNode: o.Node.(*fakeNode)}
		o.Node = n
		n.snap.Runs = []node.Run{running}
		n.snap.Hosts = []node.Host{{Name: "box", Answering: true, Harnesses: []string{"claude"},
			Log: node.Position{Node: "n-0123456789ab", Epoch: "0a1b2c3d", Seq: 1}}}
	})
	id := state.AgentID("box", "box/pid:7:7")
	turnDone := onHost("box", "pid:7:7")
	invalid := boxAt("lab", 5, testNow)
	invalid.Position.Node = ""
	n.hold(boxAt("box", 2, testNow.Add(-2*time.Minute), turnDone), boxAt("box", 3, testNow.Add(-time.Minute), running),
		invalid, boxAt("lab", 6, testNow))
	n.mu.Lock()
	n.snap.Hosts[0].Log.Seq = 3
	n.mu.Unlock()
	now = testNow
	f.srv.Sync()

	n.mu.Lock()
	took, refused, committed := slices.Clone(n.took), slices.Clone(n.refused), slices.Clone(n.committed)
	n.mu.Unlock()
	if !slices.Equal(took, []string{"box 2", "box 3"}) || !slices.Equal(refused, []string{"lab 5"}) {
		t.Errorf("took %q, refused %q; want the box's in order, lab's first refused and its next held", took, refused)
	}
	if last := committed[len(committed)-1]; last["box"].Seq != 3 {
		t.Errorf("committed %+v, want the box at record 3", committed)
	}
	page := decode[model.AgentEvents](t, f.do(t, http.MethodGet, "/v1/agents/"+id+"/events", nil), "application/json")
	var doing []string
	for _, e := range page.Events {
		if e.Type != store.EventActivity {
			continue
		}
		var p struct{ Activity, Because string }
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		doing = append(doing, p.Activity+" "+p.Because+" "+e.At.Format(time.TimeOnly))
	}
	want := []string{"running  " + testNow.Add(-time.Minute).Local().Format(time.TimeOnly), "needs_you turn_done " + testNow.Add(-2*time.Minute).Local().Format(time.TimeOnly)}
	if !slices.Equal(doing, want) {
		t.Errorf("activity events, newest first: %q, want %q", doing, want)
	}
}

// boxHosts is the fixture's node as local, and box as status says, its
// node box.
type boxHosts struct {
	local, box node.Node
	status     *model.Host
}

func (h boxHosts) For(host string) (node.Node, bool) {
	switch host {
	case model.HostLocal:
		return h.local, true
	case "box":
		return h.box, true
	}
	return nil, false
}

func (h boxHosts) Hosts() []model.Host {
	return []model.Host{{Name: model.HostLocal, Kind: model.HostKindLocal, State: model.HostConnected}, *h.status}
}

// signedIn is box connected, its Claude signed in as signed says (nil for
// can't tell).
func signedIn(signed *bool) *model.Host {
	return &model.Host{Name: "box", Kind: model.HostKindSSH, State: model.HostConnected, SSH: "dev@box",
		Harnesses: []model.HostHarness{{ID: "claude", Name: "Claude Code", SignedIn: signed}}}
}

// A host whose Claude is signed in or out, or that comes to need a login or
// needs it no more, tells the watch streams, as Hosts shows it: nothing of
// the agents changed. A sync that finds it as it was tells them nothing.
func TestLoginsArePublished(t *testing.T) {
	box := signedIn(new(false))
	f := newFixture(t, func(o *Options) { o.Hosts = boxHosts{local: o.Node, box: newFakeNode(), status: box} })
	f.srv.Sync()
	for _, tt := range []struct {
		name   string
		signed *bool
		needs  model.Host
		tells  bool
	}{
		{"as it was", new(false), model.Host{}, false},
		{"signed in", new(true), model.Host{}, true},
		{"still signed in", new(true), model.Host{}, false},
		{"can't tell", nil, model.Host{}, true},
		{"needing a login", nil, model.Host{NeedsLogin: true}, true},
		{"still needing one", nil, model.Host{NeedsLogin: true}, false},
		{"one that offers no key", nil, model.Host{NeedsLogin: true, TooManyKeys: true}, true},
		{"its key changed", nil, model.Host{KeyChanged: true}, true},
		{"logged in", nil, model.Host{}, true},
		{"signed out", new(false), model.Host{}, true},
	} {
		*box = *signedIn(tt.signed)
		box.NeedsLogin, box.TooManyKeys, box.KeyChanged = tt.needs.NeedsLogin, tt.needs.TooManyKeys, tt.needs.KeyChanged
		was := f.srv.hub.seq
		f.srv.Sync()
		if got := f.srv.hub.seq; (got > was) != tt.tells || got != f.srv.opts.State.Seq() {
			t.Errorf("%s: published %d after %d, the state at %d; want it told: %v", tt.name, got, was, f.srv.opts.State.Seq(), tt.tells)
		}
	}
}

// listedHosts are the hosts as the test lists them.
type listedHosts struct {
	boxHosts
	list []model.Host
}

func (l *listedHosts) Hosts() []model.Host { return l.list }

// A host added, taken off or reached elsewhere tells the watch streams, even one
// that never answered: nothing of it is in the state, or in its logins.
func TestHeldHostsArePublished(t *testing.T) {
	local := model.Host{Name: model.HostLocal, Kind: model.HostKindLocal, State: model.HostConnected}
	box := model.Host{Name: "box", Kind: model.HostKindSSH, SSH: "box", State: model.HostOffline}
	moved := box
	moved.SSH = "dev@box"
	hosts := &listedHosts{list: []model.Host{local}}
	f := newFixture(t, func(o *Options) { hosts.boxHosts = boxHosts{local: o.Node}; o.Hosts = hosts })
	f.srv.Sync()
	for _, tt := range []struct {
		name  string
		list  []model.Host
		tells bool
	}{
		{"as it was", []model.Host{local}, false},
		{"added", []model.Host{local, box}, true},
		{"still there", []model.Host{local, box}, false},
		{"reached elsewhere", []model.Host{local, moved}, true},
		{"taken off", []model.Host{local}, true},
	} {
		hosts.list = tt.list
		was := f.srv.hub.seq
		f.srv.Sync()
		if got := f.srv.hub.seq; (got > was) != tt.tells || got != f.srv.opts.State.Seq() {
			t.Errorf("%s: published %d after %d, the state at %d; want it told: %v", tt.name, got, was, f.srv.opts.State.Seq(), tt.tells)
		}
	}
}

// reasked is a node that counts how often it was asked for a sign-in now, and does
// says as it is.
type reasked struct {
	*fakeNode
	says func(ctx context.Context, harness string) error
	asks int
}

func (r *reasked) AskSignIn(ctx context.Context, harness string) error {
	r.asks++
	return r.says(ctx, harness)
}

// Before attn refuses to start an agent on a host, or to resume one there, for
// want of a sign-in, it has the host ask the harness again: one you signed in
// there since starts; one still out, or that can't be asked, is refused. A host
// that says it is signed in isn't asked.
func TestSignedInSinceOnAHost(t *testing.T) {
	box := signedIn(new(true))
	n := &reasked{fakeNode: newFakeNode()}
	n.transcripts = present{}
	f := newFixture(t, func(o *Options) {
		o.State = newTestState(t, sqlitetest.Open(t), func(so *state.Options) { so.Hosts = true })
		o.Hosts = boxHosts{local: o.Node, box: n, status: box}
	})
	since := func(context.Context, string) error { *box = *signedIn(new(true)); return nil }
	for i, tt := range []struct {
		name   string
		before *bool
		says   func(context.Context, string) error
		asks   int
		starts bool
	}{
		{"signed in", new(true), since, 0, true},
		{"it can't tell", nil, since, 0, true},
		{"signed in since", new(false), since, 1, true},
		{"it can't tell any more", new(false), func(context.Context, string) error { *box = *signedIn(nil); return nil }, 1, true},
		{"still out", new(false), func(context.Context, string) error { return nil }, 1, false},
		{"it can't be asked", new(false), func(context.Context, string) error { return node.ErrNotAnswering }, 1, false},
		{"it answers too late", new(false), func(ctx context.Context, _ string) error {
			if by, ok := ctx.Deadline(); !ok || time.Until(by) > signInAsk {
				t.Errorf("asked with no end in %v", signInAsk)
			}
			return context.DeadlineExceeded
		}, 1, false},
	} {
		*box, n.says, n.asks = *signedIn(tt.before), tt.says, 0
		had := len(f.node.Starts())
		rec := f.send(t, http.MethodPost, "/v1/runs", http.Header{"Idempotency-Key": {fmt.Sprintf("k-%d", i)}, "Content-Type": {"application/json"}}, `{"host":"box","dir":"/home/dev/keep"}`)
		if started := len(f.node.Starts()) > had; (rec.Code == http.StatusCreated) != tt.starts || started != tt.starts || n.asks != tt.asks {
			t.Errorf("%s: %d %s, asked %d times, want %d", tt.name, rec.Code, rec.Body, n.asks, tt.asks)
		}
		if !tt.starts {
			if p := decode[model.Problem](t, rec, "application/problem+json"); p.Type != problemSignedOut || !strings.Contains(p.Detail, "attn host signin box") {
				t.Errorf("%s: refused as %s %q", tt.name, p.Type, p.Detail)
			}
		}
	}

	r := onHost("box", "pid:7:7")
	r.Cwd = "/home/dev/keep"
	look := func(runs ...node.Run) {
		f.node.mu.Lock()
		f.node.snap.Runs, f.node.snap.Hosts = runs, []node.Host{{Name: "box", Answering: true, Harnesses: []string{"claude"}}}
		f.node.mu.Unlock()
		f.srv.Sync()
	}
	look(r)
	id := state.AgentID("box", r.Key)
	if _, err := f.srv.opts.State.Act(id, model.ActionPark, model.ActionRequest{}, "k-park", testNow); err != nil {
		t.Fatal(err)
	}
	look()
	resume := func(key string) *httptest.ResponseRecorder {
		return f.send(t, http.MethodPost, "/v1/agents/"+id+"/actions/resume", http.Header{"Idempotency-Key": {key}}, "")
	}
	had := len(f.node.Starts())
	*box, n.says, n.asks = *signedIn(new(false)), func(context.Context, string) error { return nil }, 0
	if rec := resume("k-out"); rec.Code != http.StatusConflict || n.asks != 1 || len(f.node.Starts()) != had {
		t.Errorf("resumed, still out: %d %s, asked %d times", rec.Code, rec.Body, n.asks)
	}
	n.says = since
	if rec := resume("k-in"); n.asks != 2 || len(f.node.Starts()) != had+1 {
		t.Errorf("resumed, signed in since: %d %s, asked %d times", rec.Code, rec.Body, n.asks)
	}
}

// The tmux on a host gone while an agent is being resumed there: the daemon's recovery
// starts nothing on this Mac, whose folder of that name is another, and u resumes the
// agent there again, once.
func TestAResumeLostOnAHostStaysThere(t *testing.T) {
	box := newFakeNode()
	box.transcripts = present{}
	f := newFixture(t, func(o *Options) {
		o.State = newTestState(t, sqlitetest.Open(t), func(so *state.Options) { so.Hosts = true })
		o.Hosts = boxHosts{local: o.Node, box: box, status: signedIn(new(true))}
		o.LoginEnv = func(context.Context) ([]string, error) { return loginEnv, nil }
	})
	look := func(runs ...node.Run) {
		f.node.mu.Lock()
		f.node.snap.Runs, f.node.snap.Hosts = runs, []node.Host{{Name: "box", Answering: true, Harnesses: []string{"claude"}}}
		f.node.mu.Unlock()
		f.srv.Sync()
	}
	// Your first prompt there hadn't come, so no transcript is missed here.
	r := onHost("box", "pid:7:7")
	r.Cwd, r.Conversation.Title = t.TempDir(), ""
	look(r)
	id := state.AgentID("box", r.Key)
	if _, err := f.srv.opts.State.Act(id, model.ActionPark, model.ActionRequest{}, "k-park", testNow); err != nil {
		t.Fatal(err)
	}
	look()
	u := func(key string, starts int) string {
		t.Helper()
		f.send(t, http.MethodPost, "/v1/agents/"+id+"/actions/resume", http.Header{"Idempotency-Key": {key}}, "")
		all := f.node.Starts()
		if len(all) != starts || runHost(all[len(all)-1].ID) != "box" {
			t.Fatalf("u: started %+v, want %d, the last on box", all, starts)
		}
		return all[len(all)-1].ID
	}
	u("k-1", 1)
	f.srv.recover(t.Context())

	look()
	f.srv.recover(t.Context())
	f.srv.recover(t.Context())
	if all := f.node.Starts(); len(all) != 1 {
		t.Errorf("its tmux gone: started %+v too, want nothing", all[1:])
	}
	if a, err := f.srv.opts.State.Agent(id); err != nil || a.Agent.Detail != "lost with attn's tmux on box: u resumes it there" {
		t.Errorf("its card: %+v", a.Agent)
	}
	u("k-2", 2)
}

// redialed is a node that counts the dials asked of it.
type redialed struct {
	*fakeNode
	asks int
}

func (r *redialed) Redial() { r.asks++ }

// Dialing a host asks its node to be dialed now; this Mac's is never dialed,
// and a host attn doesn't hold is none.
func TestDialHost(t *testing.T) {
	box := &redialed{fakeNode: newFakeNode()}
	f := newFixture(t, func(o *Options) {
		o.Hosts = boxHosts{local: o.Node, box: box, status: &model.Host{Name: "box", Kind: model.HostKindSSH, State: model.HostOffline, NeedsLogin: true}}
	})
	for _, c := range []struct {
		host       string
		code, asks int
	}{{"box", http.StatusAccepted, 1}, {model.HostLocal, http.StatusAccepted, 1}, {"nosuch", http.StatusNotFound, 1}, {"box", http.StatusAccepted, 2}} {
		if rec := f.do(t, http.MethodPost, "/v1/hosts/"+c.host+"/dial", nil); rec.Code != c.code || box.asks != c.asks {
			t.Errorf("dialing %s: %d, %d asked; want %d, %d: %s", c.host, rec.Code, box.asks, c.code, c.asks, rec.Body)
		}
	}
	if rec := f.do(t, http.MethodGet, "/v1/hosts", nil); !strings.Contains(rec.Body.String(), `"needs_login":true`) {
		t.Errorf("the hosts don't say box needs a login: %s", rec.Body)
	}
}

// A start on a host goes to that host under a run id naming it, its folder
// left for the host to check (none of the Mac's stat), with no environment
// of the Mac's: one sent is refused. A host that isn't answering, a Claude
// there that says it isn't signed in, a harness it doesn't run and a host
// attn doesn't hold are refused at once, starting nothing; a folder the host
// doesn't have is a bad request.
func TestStartOnAHost(t *testing.T) {
	box := signedIn(new(true))
	f := newFixture(t, func(o *Options) { o.Hosts = boxHosts{local: o.Node, box: newFakeNode(), status: box} })
	start := func(key, body string) *httptest.ResponseRecorder {
		return f.send(t, http.MethodPost, "/v1/runs", http.Header{"Idempotency-Key": {key}, "Content-Type": {"application/json"}}, body)
	}
	const folder = "/home/dev/projects/keep"
	rec := start("k-1", `{"host":"box","dir":"`+folder+`","args":["--model","opus"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("start on box: %d %s", rec.Code, rec.Body)
	}
	res := decode[model.RunResult](t, rec, "application/json")
	starts := f.node.Starts()
	if len(starts) != 1 || starts[0].ID != "box/"+state.RunID("k-1") || starts[0].Dir != folder || starts[0].Env != nil || res.Run.ID != starts[0].ID {
		t.Errorf("started %+v, answered %+v", starts, res)
	}
	if rec := start("k-1c", `{"host":"box","dir":"/home/dev/new","create":true}`); rec.Code != http.StatusCreated {
		t.Errorf("start in a folder to make: %d %s", rec.Code, rec.Body)
	}
	if starts := f.node.Starts(); len(starts) != 2 || starts[0].Create || !starts[1].Create {
		t.Errorf("started %+v; want the second's folder the node's to make", starts)
	}
	refused := func(name, key, body string, status int, typ, says string) {
		t.Helper()
		rec := start(key, body)
		p := decode[model.Problem](t, rec, "application/problem+json")
		if rec.Code != status || p.Type != typ || !strings.Contains(p.Detail, says) {
			t.Errorf("%s: %d %s %q", name, rec.Code, p.Type, p.Detail)
		}
	}
	refused("an environment", "k-2", `{"host":"box","dir":"`+folder+`","env":["MAC=1"]}`, http.StatusBadRequest, problemBadRequest, "send no env")
	refused("a relative folder", "k-3", `{"host":"box","dir":"projects"}`, http.StatusBadRequest, problemBadRequest, "absolute")
	refused("a host attn doesn't hold", "k-4", `{"host":"lab","dir":"`+folder+`"}`, http.StatusNotFound, problemNotFound, "attn holds no host lab")
	refused("a harness it doesn't run", "k-5", `{"host":"box","harness":"opencode","dir":"`+folder+`"}`, http.StatusConflict, problemNoHarness, `"opencode" on box`)
	*box = *signedIn(new(false))
	refused("signed out", "k-6", `{"host":"box","dir":"`+folder+`"}`, http.StatusConflict, problemSignedOut, "attn host signin box")
	*box = model.Host{Name: "box", Kind: model.HostKindSSH, State: model.HostOffline, Since: testNow, Why: "ssh couldn't reach box"}
	refused("offline", "k-7", `{"host":"box","dir":"`+folder+`"}`, http.StatusServiceUnavailable, problemHostNotAnswering, "box offline since")
	if starts := f.node.Starts(); len(starts) != 2 {
		t.Errorf("refusals started %+v", starts[2:])
	}

	*box = *signedIn(new(true))
	var wait time.Duration
	f.node.start = func(ctx context.Context, spec node.RunSpec) (node.Started, error) {
		by, _ := ctx.Deadline()
		wait = time.Until(by)
		return node.Started{ID: spec.ID}, nil
	}
	refused("an answer lost", "k-9", `{"host":"box","dir":"`+folder+`"}`, http.StatusServiceUnavailable, problemHostNotAnswering,
		"box didn't say within 13s whether the agent started; the board shows it if it did")
	if wait <= startWait || wait > hostStartWait {
		t.Errorf("the start waited up to %v, want at most %v", wait, hostStartWait)
	}

	*box = *signedIn(nil)
	f.node.start = func(context.Context, node.RunSpec) (node.Started, error) {
		return node.Started{}, fmt.Errorf("%w: /home/dev/gone isn't there", node.ErrNoFolder)
	}
	refused("a folder the box doesn't have", "k-8", `{"host":"box","dir":"/home/dev/gone"}`, http.StatusBadRequest, problemBadRequest, "dir isn't a folder on box")
}

// A host's agents get no hints: only this Mac's runs show them.
func TestHintsLeaveHostsOut(t *testing.T) {
	f, runs := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
	box := onHost("box", "pid:7:7")
	box.RunID = "box/r-000000000007"
	f.node.mu.Lock()
	f.node.snap.Runs = append(f.node.snap.Runs, box)
	f.node.snap.Hosts = []node.Host{{Name: "box", Answering: true, Harnesses: []string{"claude"}}}
	f.node.mu.Unlock()
	f.srv.Sync()
	if a, ok := f.srv.opts.State.AgentOfRun(box.Key); !ok || !a.Hosted() || !a.Remote() {
		t.Fatalf("the box's agent: %+v, %v", a, ok)
	}
	if got := f.srv.hints(); len(got) != 1 || got[runs["pid:1:1"].RunID] == "" {
		t.Errorf("hints %v, want this machine's run alone", got)
	}
}

// u on an agent that ran on a host resumes it there, under a run id naming
// the host, with no environment of the Mac's (whose login shell isn't
// read), its transcript read on the host; while the host isn't answering,
// or its Claude says it isn't signed in, it is refused at once, starting
// nothing. Where its node can't start Claude, the refusal says how to pick
// it up on that host.
func TestResumeOnAHost(t *testing.T) {
	status := signedIn(new(true))
	box := newFakeNode()
	box.transcripts = present{}
	var logins atomic.Int32
	f := newFixture(t, func(o *Options) {
		o.State = newTestState(t, sqlitetest.Open(t), func(so *state.Options) { so.Hosts = true })
		o.Hosts = boxHosts{local: o.Node, box: box, status: status}
		o.LoginEnv = func(context.Context) ([]string, error) {
			logins.Add(1)
			return loginEnv, nil
		}
	})
	r := onHost("box", "pid:7:7")
	r.Cwd = "/home/dev/projects/keep"
	f.node.mu.Lock()
	f.node.snap.Runs = []node.Run{r}
	f.node.snap.Hosts = []node.Host{{Name: "box", Answering: true, Harnesses: []string{"claude"}}}
	f.node.mu.Unlock()
	f.srv.Sync()
	id := state.AgentID("box", r.Key)
	if _, err := f.srv.opts.State.Act(id, model.ActionPark, model.ActionRequest{}, "k-park", testNow); err != nil {
		t.Fatal(err)
	}
	f.node.mu.Lock()
	f.node.snap.Runs = nil
	f.node.mu.Unlock()
	f.srv.Sync()
	resume := func(key string) *httptest.ResponseRecorder {
		return f.send(t, http.MethodPost, "/v1/agents/"+id+"/actions/resume", http.Header{"Idempotency-Key": {key}}, "")
	}
	*status = *signedIn(new(false))
	if rec := resume("k-1"); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "attn host signin box") {
		t.Errorf("signed out: %d %s", rec.Code, rec.Body)
	}
	*status = model.Host{Name: "box", Kind: model.HostKindSSH, State: model.HostOffline, Since: testNow, Why: "ssh couldn't reach box"}
	if rec := resume("k-2"); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "box offline since") {
		t.Errorf("offline: %d %s", rec.Code, rec.Body)
	}
	if starts := f.node.Starts(); len(starts) != 0 {
		t.Fatalf("refusals started %+v", starts)
	}
	*status = *signedIn(new(true))
	f.node.start = func(context.Context, node.RunSpec) (node.Started, error) {
		return node.Started{}, fmt.Errorf("%w: tmux is too old: /usr/bin/tmux is tmux 3.4", node.ErrCantStart)
	}
	rec := resume("k-3")
	p := decode[model.Problem](t, rec, "application/problem+json")
	if want := "attn can't start Claude on box (tmux is too old: /usr/bin/tmux is tmux 3.4); to pick it up, run this in a terminal on box: cd " + r.Cwd; rec.Code != http.StatusConflict ||
		p.Type != problemProcessEnded || !strings.Contains(p.Detail, want) {
		t.Errorf("tmux too old there: %d %s %q\nwant %q", rec.Code, p.Type, p.Detail, want)
	}
	f.node.start = nil
	resume("k-4")
	starts := f.node.Starts()
	if len(starts) != 2 || !strings.HasPrefix(starts[1].ID, "box/r-") || starts[1].Env != nil || starts[1].Dir != r.Cwd ||
		starts[1].Resume != r.Conversation.SessionID {
		t.Errorf("started %+v", starts)
	}
	if len(box.queries) != 2 || box.queries[1].SessionID != r.Conversation.SessionID || len(f.node.queries) != 0 {
		t.Errorf("transcripts read on the box %+v, here %+v", box.queries, f.node.queries)
	}
	if n := logins.Load(); n != 0 {
		t.Errorf("this machine's login shell read %d times for a host's resumes", n)
	}
}

// withOpenCode is box as signedIn has it, with hh its OpenCode.
func withOpenCode(hh model.HostHarness) *model.Host {
	box := signedIn(new(true))
	hh.ID, hh.Name = "opencode", "OpenCode"
	box.Harnesses = append(box.Harnesses, hh)
	return box
}

// A start of OpenCode on a host goes to that host's node, with the hooks it
// is to put in first where the request says; what OpenCode lacks there is
// said in words that name the host and what puts it right; and one that
// replaces its running server says so.
func TestStartOpenCodeOnAHost(t *testing.T) {
	box := withOpenCode(model.HostHarness{Version: "2.6.7", ServerVersion: "2.6.7"})
	f := newFixture(t, func(o *Options) {
		o.Hosts = boxHosts{local: o.Node, box: newFakeNode(), status: box}
		o.State = newTestState(t, sqlitetest.Open(t), func(so *state.Options) { so.Harnesses = openCodeHarnesses() })
	})
	f.node.harnesses = openCodeHarnesses()
	start := func(key string, req model.RunRequest) *httptest.ResponseRecorder {
		req.Host, req.Harness, req.Dir = cmp.Or(req.Host, "box"), "opencode", "/home/dev/projects/keep"
		return f.startRun(t, key, runBody(t, req))
	}
	refused := func(name string, rec *httptest.ResponseRecorder, status int, typ, says string) {
		t.Helper()
		if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != status || p.Type != typ || p.Detail != says {
			t.Errorf("%s: %d %s %q; want %d %s %q", name, rec.Code, p.Type, p.Detail, status, typ, says)
		}
	}

	var err error
	f.node.start = func(_ context.Context, spec node.RunSpec) (node.Started, error) {
		return node.Started{ID: spec.ID, Server: server1}, err
	}
	err = fmt.Errorf("the node's words: %w", node.ErrNoHooks)
	refused("no plugin", start("k-1", model.RunRequest{}), http.StatusConflict, problemNoHooks,
		"attn's plugin isn't in OpenCode on box, so attn wouldn't see its agents: attn new --host box --harness opencode --dir /home/dev/projects/keep --hooks puts it in")
	err = fmt.Errorf("the node's words: %w", node.ErrNotInstalled)
	refused("not installed", start("k-2", model.RunRequest{}), http.StatusServiceUnavailable, problemCantStart,
		"OpenCode isn't on box's login PATH: install it there (https://opencode.ai)")
	err = nil
	rec := start("k-3", model.RunRequest{Hooks: true})
	if res := decode[model.RunResult](t, rec, "application/json"); rec.Code != http.StatusCreated || res.Harness != "opencode" || res.Replaces != nil {
		t.Errorf("started: %d %+v", rec.Code, res)
	}
	starts := f.node.Starts()
	if len(starts) != 3 || starts[0].Hooks || !starts[2].Hooks || starts[2].Harness != "opencode" || starts[2].ID != "box/"+state.RunID("k-3") {
		t.Errorf("the node was asked for %+v", starts)
	}

	box.Harnesses[1].ServerVersion = "2.6.6"
	rec = start("k-4", model.RunRequest{})
	if res := decode[model.RunResult](t, rec, "application/json"); res.Replaces == nil || *res.Replaces != (model.ServerReplaced{From: "2.6.6", To: "2.6.7"}) {
		t.Errorf("over another version's server: %d %+v", rec.Code, res.Replaces)
	}

	box.Harnesses[1].SignedIn, box.Harnesses[1].Accounts = new(false), &model.HostAccounts{}
	refused("no model", start("k-5", model.RunRequest{}), http.StatusConflict, problemSignedOut,
		"OpenCode on box has no account connected, and no model to run: attn host signin box --harness opencode connects one")
	box.Harnesses = box.Harnesses[:1]
	if rec := start("k-6", model.RunRequest{}); rec.Code != http.StatusConflict || decode[model.Problem](t, rec, "application/problem+json").Type != problemNoHarness {
		t.Errorf("a host that runs none: %d %s", rec.Code, rec.Body)
	}

	rec = f.startRun(t, "k-7", runBody(t, model.RunRequest{Harness: "opencode", Dir: t.TempDir(), Hooks: true}))
	if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusBadRequest || !strings.Contains(p.Detail, "on this machine, attn install hooks does") {
		t.Errorf("hooks on this machine: %d %q", rec.Code, p.Detail)
	}
}

// What a host's OpenCode says that a start turns on tells the watch streams.
func TestAHostsOpenCodeIsPublished(t *testing.T) {
	box := withOpenCode(model.HostHarness{Missing: true})
	f := newFixture(t, func(o *Options) { o.Hosts = boxHosts{local: o.Node, box: newFakeNode(), status: box} })
	f.srv.Sync()
	for _, now := range []model.HostHarness{
		{Version: "2.6.6"},
		{Version: "2.6.7"},
		{Version: "2.6.7", SignedIn: new(true), Accounts: &model.HostAccounts{}},
		{Version: "2.6.7", SignedIn: new(true), Accounts: &model.HostAccounts{Count: 1, To: []string{"anthropic"}}},
		{Version: "2.6.7", SignedIn: new(true), Accounts: &model.HostAccounts{Count: 1, To: []string{"anthropic"}}, Hooks: true},
		{Version: "2.6.7", ServerVersion: "2.6.6", SignedIn: new(true), Accounts: &model.HostAccounts{Count: 1, To: []string{"anthropic"}}, Hooks: true},
	} {
		*box = *withOpenCode(now)
		was := f.srv.hub.seq
		f.srv.Sync()
		if f.srv.hub.seq == was {
			t.Errorf("%+v: not told", now)
		}
		was = f.srv.hub.seq
		f.srv.Sync()
		if f.srv.hub.seq != was {
			t.Errorf("%+v: told again as it was", now)
		}
	}
}
