package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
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
