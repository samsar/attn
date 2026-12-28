package state

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/nodelog"
	"github.com/samsar/attn/internal/store"
)

const (
	boxNode  = "n-0123456789ab"
	boxEpoch = "0a1b2c3d"
)

// boxRecord returns record seq of the box's log, taken at at, with the box's
// runs after it as the fleet hands them.
func boxRecord(seq uint64, at time.Time, runs ...node.Run) node.HostRecord {
	return node.HostRecord{
		Host: "box", Harnesses: []string{"claude"}, Position: node.Position{Node: boxNode, Epoch: boxEpoch, Seq: seq, At: at},
		Runs: runs, Exits: map[string]model.Exit{},
	}
}

// onBoxAt returns a snapshot of the box answering, with the runs of record seq
// of its log.
func onBoxAt(seq uint64, runs ...node.Run) node.Snapshot {
	s := onBox(answering, runs...)
	s.Hosts[0].Log = node.Position{Node: boxNode, Epoch: boxEpoch, Seq: seq}
	return s
}

// take has the fixture take rec at now, failing the test on error.
func (f *fixture) take(rec node.HostRecord, now time.Time) {
	f.t.Helper()
	if _, err := f.ApplyHost(rec, now); err != nil {
		f.t.Fatalf("ApplyHost(%d): %v", rec.Position.Seq, err)
	}
}

// activities returns agent id's activity events, each as activity and
// reason, with their times.
func (f *fixture) activities(id string) ([]string, []time.Time) {
	events := f.rec.eventsOf(id, store.EventActivity)
	doing, at := make([]string, 0, len(events)), make([]time.Time, 0, len(events))
	for _, e := range events {
		var p activityPayload
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			f.t.Fatal(err)
		}
		doing, at = append(doing, string(p.Activity)+" "+string(p.Because)), append(at, e.At)
	}
	return doing, at
}

// approving returns a box run needing you for a tool's approval.
func approving(key string) node.Run {
	r := boxRun(key, model.ActivityNeedsYou, model.BecauseApproval)
	r.Pending = model.Pending{ID: "p1", Kind: model.PendingApproval, Tool: "Bash"}
	return r
}

// Records taken across a drop become activity events once each, in order, dated
// by their records; the snapshot after them writes nothing, and a record at or
// before the committed position is skipped.
func TestRecordsTakenAcrossADrop(t *testing.T) {
	f := newFixture(t)
	f.Apply(onBoxAt(1, boxRun("pid:7:7", model.ActivityRunning, "")), t0)
	id := boxed("pid:7:7")
	if pos := f.Positions()["box"]; pos != (node.Position{Node: boxNode, Epoch: boxEpoch, Seq: 1, At: t0}) {
		t.Fatalf("a node new to this machine: its position %+v, want its present's with its first snapshot", pos)
	}
	if _, err := f.Act(id, model.ActionSeen, model.ActionRequest{}, nextKey(), t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	f.Apply(onBox(notAnsweringSince(t0.Add(time.Minute))), t0.Add(time.Minute))
	if a, _ := f.agentByID(id); a.State != model.StateUnknown || !strings.HasPrefix(a.Detail, "unknown: box offline since") {
		t.Errorf("while the box is offline: %+v", a)
	}

	now := t0.Add(10 * time.Minute)
	f.take(boxRecord(2, t0.Add(-time.Hour), approving("pid:7:7")), now)
	f.take(boxRecord(3, t0.Add(3*time.Minute), boxRun("pid:7:7", model.ActivityRunning, "")), now)
	turnDone := boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone)
	f.take(boxRecord(4, t0.Add(time.Hour), turnDone), now)
	f.take(boxRecord(3, t0.Add(3*time.Minute), boxRun("pid:7:7", model.ActivityRunning, "")), now)
	f.Apply(onBoxAt(4, turnDone), now.Add(time.Second))

	doing, at := f.activities(id)
	if want := []string{"needs_you approval", "running ", "needs_you turn_done"}; !reflect.DeepEqual(doing, want) {
		t.Errorf("activity events %q, want %q", doing, want)
	}
	if want := []time.Time{t0, t0.Add(3 * time.Minute), now}; !reflect.DeepEqual(at, want) {
		t.Errorf("dated %v, want %v: each by its record, kept between the last record's time and now", at, want)
	}
	if a, _ := f.agentByID(id); a.State != model.StateNeedsYou || a.Because != model.BecauseTurnDone || !a.Unread {
		t.Errorf("after the catch-up: %+v, want unread, its turn done", a)
	}
	if pos := f.Positions()["box"]; pos.Seq != 4 || !pos.At.Equal(now) {
		t.Errorf("position %+v, want record 4's", pos)
	}
}

// A session begun and ended during a drop is adopted and ended once, dated by
// its records; one ended on purpose, as its hooks said, is done.
func TestASessionBegunAndEndedInADrop(t *testing.T) {
	f := newFixture(t)
	f.Apply(onBoxAt(1, boxRun("pid:7:7", model.ActivityRunning, "")), t0)
	f.Apply(onBox(notAnsweringSince(t0.Add(time.Minute))), t0.Add(time.Minute))
	now := t0.Add(10 * time.Minute)
	f.take(boxRecord(2, t0.Add(2*time.Minute), boxRun("pid:7:7", model.ActivityRunning, ""), boxRun("pid:8:8", model.ActivityRunning, "")), now)
	ended := boxRecord(3, t0.Add(3*time.Minute), boxRun("pid:7:7", model.ActivityRunning, ""))
	ended.Exits[node.OnHost("box", "pid:8:8")] = model.ExitOnPurpose
	f.take(ended, now)
	f.Apply(onBoxAt(3, boxRun("pid:7:7", model.ActivityRunning, "")), now)
	second := boxed("pid:8:8")
	adopted, gone := f.rec.eventsOf(second, store.EventAdopted), f.rec.eventsOf(second, store.EventRunEnded)
	if len(adopted) != 1 || len(gone) != 1 || !adopted[0].At.Equal(t0.Add(2*time.Minute)) || !gone[0].At.Equal(t0.Add(3*time.Minute)) {
		t.Errorf("the second session: adopted %+v, ended %+v", adopted, gone)
	}
	rec, err := f.rec.Agent(t.Context(), second)
	if err != nil || rec.Intent.Kind != model.IntentDone || !rec.Intent.At.Equal(t0.Add(3*time.Minute)) {
		t.Errorf("ended on purpose: %+v, %v; want done as it ended", rec.Intent, err)
	}
}

// An agent archived before a drop whose session began a turn during it is
// active again; one archived during the drop, after its turn there, stays
// archived whatever the records say of before.
func TestArchivedAndADrop(t *testing.T) {
	for _, c := range []struct {
		name     string
		archived time.Time
		want     model.Intent
	}{
		{"before the drop", t0.Add(30 * time.Second), model.IntentActive},
		{"during it, after its turn there", t0.Add(5 * time.Minute), model.IntentDone},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.Apply(onBoxAt(1, boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
			id := boxed("pid:7:7")
			f.Apply(onBox(notAnsweringSince(t0.Add(time.Minute))), t0.Add(time.Minute))
			if _, err := f.Act(id, model.ActionDone, model.ActionRequest{}, nextKey(), c.archived); err != nil {
				t.Fatal(err)
			}
			now := t0.Add(10 * time.Minute)
			f.take(boxRecord(2, t0.Add(2*time.Minute), boxRun("pid:7:7", model.ActivityRunning, "")), now)
			f.take(boxRecord(3, t0.Add(3*time.Minute), boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone)), now)
			f.Apply(onBoxAt(3, boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone)), now)
			if rec, err := f.rec.Agent(t.Context(), id); err != nil || rec.Intent.Kind != c.want {
				t.Errorf("its intent %+v, %v; want %s", rec.Intent, err, c.want)
			}
		})
	}
}

// A commit that fails leaves neither events nor position, and the record is
// taken again once writes work; a record naming no node is refused as
// invalid.
func TestARecordThatCantBeCommitted(t *testing.T) {
	f := newFixture(t)
	f.Apply(onBoxAt(1, boxRun("pid:7:7", model.ActivityRunning, "")), t0)
	id := boxed("pid:7:7")
	rec := boxRecord(2, t0.Add(time.Minute), boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone))
	f.rec.fail(errDiskFull)
	if _, err := f.ApplyHost(rec, t0.Add(2*time.Minute)); !errors.Is(err, errDiskFull) || errors.Is(err, node.ErrBadRecord) {
		t.Errorf("a commit that fails: %v", err)
	}
	if doing, _ := f.activities(id); len(doing) != 0 || f.Positions()["box"].Seq != 1 {
		t.Errorf("after it failed: events %q, position %+v", doing, f.Positions()["box"])
	}
	f.rec.fail(nil)
	f.take(rec, t0.Add(3*time.Minute))
	if doing, _ := f.activities(id); len(doing) != 1 || f.Positions()["box"].Seq != 2 {
		t.Errorf("taken again: events %q, position %+v", doing, f.Positions()["box"])
	}
	nameless := boxRecord(3, t0.Add(time.Minute))
	nameless.Position.Node = ""
	if _, err := f.ApplyHost(nameless, t0.Add(4*time.Minute)); !errors.Is(err, node.ErrBadRecord) {
		t.Errorf("a record of no node: %v", err)
	}
}

// A record of the box's leaves this Mac's agents and another host's alone.
func TestARecordLeavesOtherHostsAlone(t *testing.T) {
	f := newFixture(t)
	other := run("pid:9:9", model.ActivityRunning, "")
	other.Key, other.Host = node.OnHost("lab", "pid:9:9"), "lab"
	snap := onBoxAt(1, run("pid:1:1", model.ActivityRunning, ""), boxRun("pid:7:7", model.ActivityRunning, ""), other)
	snap.Hosts = append(snap.Hosts, node.Host{Name: "lab", Answering: true, Harnesses: []string{"claude"}})
	f.Apply(snap, t0)
	labID := AgentID("lab", other.Key)
	f.take(boxRecord(2, t0.Add(time.Minute)), t0.Add(2*time.Minute))
	if a := f.agent("pid:1:1"); a.State != model.StateRunning {
		t.Errorf("this machine's agent: %+v", a)
	}
	if a, ok := f.agentByID(labID); !ok || a.State != model.StateRunning || len(f.rec.eventsOf(labID, store.EventRunEnded)) != 0 {
		t.Errorf("the lab's agent: %+v (found %v)", a, ok)
	}
	if len(f.rec.eventsOf(boxed("pid:7:7"), store.EventRunEnded)) != 1 {
		t.Error("the box's run gone in its record didn't end")
	}
}

// Across a gap the state takes the view after it: what ran on and changed
// back meanwhile writes nothing; what began or ended writes once.
func TestAcrossAGap(t *testing.T) {
	f := newFixture(t)
	f.Apply(onBoxAt(1, boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	f.take(boxRecord(40, t0.Add(time.Minute), boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone),
		boxRun("pid:8:8", model.ActivityRunning, "")), t0.Add(2*time.Minute))
	if doing, _ := f.activities(boxed("pid:7:7")); len(doing) != 0 {
		t.Errorf("an agent back as it was across a gap: %q", doing)
	}
	if adopted := f.rec.eventsOf(boxed("pid:8:8"), store.EventAdopted); len(adopted) != 1 {
		t.Errorf("a session begun across it: %d adopted", len(adopted))
	}
}

// After a daemon restart the base (the view at the committed position) writes
// nothing, and the records after it are judged against it: a turn ended in the
// drop is one activity event.
func TestABaseAfterARestart(t *testing.T) {
	f := newFixture(t)
	f.Apply(onBoxAt(1, boxRun("pid:7:7", model.ActivityRunning, "")), t0)
	id := boxed("pid:7:7")
	events := len(f.rec.eventsOf(id))
	f.restart()
	if pos := f.Positions()["box"]; pos.Seq != 1 {
		t.Fatalf("positions after a restart: %+v", f.Positions())
	}
	f.Apply(onBox(notAnsweringSince(t0)), t0.Add(time.Minute))
	base := boxRecord(1, t0, boxRun("pid:7:7", model.ActivityRunning, ""))
	base.Base = true
	f.take(base, t0.Add(2*time.Minute))
	if got := len(f.rec.eventsOf(id)); got != events {
		t.Errorf("the base wrote %d events", got-events)
	}
	f.take(boxRecord(2, t0.Add(time.Minute), boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(2*time.Minute))
	if doing, _ := f.activities(id); len(doing) != 1 || doing[0] != "needs_you turn_done" {
		t.Errorf("after the base: %q", doing)
	}
	stale := base
	if changed, err := f.ApplyHost(stale, t0.Add(3*time.Minute)); err != nil || changed {
		t.Errorf("a base behind the position: %v, %v; want passed over", changed, err)
	}
}

// A record of a log that hasn't seen a harness yet, as one begun anew while
// its node can't read OpenCode, ends none of that harness's agents; the
// first that has seen it does.
func TestARecordThatHasntSeenAHarness(t *testing.T) {
	f := newFixture(t)
	its, other := ofPi(boxRun("pid:7:7", model.ActivityRunning, "")), boxRun("pid:8:8", model.ActivityRunning, "")
	first := onBoxAt(5, its, other)
	first.Hosts[0].Harnesses = []string{"claude", pi}
	f.Apply(first, t0)
	id, beside := boxed("pid:7:7"), boxed("pid:8:8")
	ended := func(id string) int { return len(f.rec.eventsOf(id, store.EventRunEnded)) }
	rec := boxRecord(1, t0.Add(time.Minute))
	rec.Harnesses, rec.StaleIn, rec.Position.Epoch = []string{"claude", pi}, []string{pi}, "ffffffff"
	f.take(rec, t0.Add(time.Minute))
	if ended(id) != 0 || ended(beside) != 1 {
		t.Errorf("unseen: %d run ended events, the other harness's %d; want 0 and 1", ended(id), ended(beside))
	}
	rec.StaleIn, rec.Position.Seq = nil, 2
	f.take(rec, t0.Add(2*time.Minute))
	if ended(id) != 1 {
		t.Errorf("seen, and gone: %d run ended events, want 1", ended(id))
	}
}

// A record saying the host's log went back behind the committed position in
// its epoch replaces that position, its view taken as across a gap; the
// records after it are taken instead of being skipped up to the old position.
func TestALogThatWentBack(t *testing.T) {
	f := newFixture(t)
	f.Apply(onBoxAt(40, boxRun("pid:7:7", model.ActivityRunning, "")), t0)
	id := boxed("pid:7:7")
	back := boxRecord(2, t0.Add(time.Minute), boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone))
	if changed, err := f.ApplyHost(back, t0.Add(2*time.Minute)); err != nil || changed {
		t.Fatalf("a record behind the position, not said to have gone back: %v, %v; want passed over", changed, err)
	}
	back.Rewound = true
	f.take(back, t0.Add(2*time.Minute))
	if pos := f.Positions()["box"]; pos.Epoch != boxEpoch || pos.Seq != 2 {
		t.Errorf("its position %+v, want record 2's", pos)
	}
	f.take(boxRecord(3, t0.Add(90*time.Second), boxRun("pid:7:7", model.ActivityRunning, "")), t0.Add(2*time.Minute))
	if doing, _ := f.activities(id); !reflect.DeepEqual(doing, []string{"needs_you turn_done", "running "}) {
		t.Errorf("activity events %q, want the view it went back to, then the record after", doing)
	}
}

// A host removed from config.yaml loses its position as its agents end; a
// host's node with a new id, or a restarted log, has its position taken again
// from its first snapshot or record.
func TestPositionsComeAndGo(t *testing.T) {
	f := newFixture(t)
	f.Apply(onBoxAt(1, boxRun("pid:7:7", model.ActivityRunning, "")), t0)
	anew := onBoxAt(5, boxRun("pid:7:7", model.ActivityRunning, ""))
	anew.Hosts[0].Log.Epoch = "ffffffff"
	f.Apply(anew, t0.Add(time.Minute))
	if pos := f.Positions()["box"]; pos.Epoch != "ffffffff" || pos.Seq != 5 {
		t.Errorf("a new epoch's first snapshot: %+v", pos)
	}
	f.Apply(snapshot(), t0.Add(2*time.Minute))
	if _, ok := f.Positions()["box"]; ok || len(f.rec.eventsOf(boxed("pid:7:7"), store.EventRunEnded)) != 1 {
		t.Errorf("a host no longer held: positions %+v", f.Positions())
	}
	if logs, err := f.rec.HostLogs(t.Context()); err != nil || len(logs) != 0 {
		t.Errorf("attn.db's: %+v, %v", logs, err)
	}
}

// A run changed in any field other than those a node's log records changes
// of (nodelog.Changed) writes no event and changes no intent in Apply: what
// the log leaves for the next record or snapshot is nothing the state judges
// a change by.
func TestTheLogsFieldsAndTheState(t *testing.T) {
	base := boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone)
	for _, field := range runFields(reflect.TypeFor[node.Run](), "") {
		changed := base
		setRunField(reflect.ValueOf(&changed).Elem(), field)
		// Another key is another run, and another host another host's.
		if field == "Key" || field == "Host" || nodelog.Changed(base, changed) {
			continue
		}
		t.Run(field, func(t *testing.T) {
			f := newFixture(t)
			f.Apply(onBoxAt(1, base), t0)
			id := boxed("pid:7:7")
			events, intent := len(f.rec.eventsOf(id)), f.mustAgent(id).Intent
			f.Apply(onBoxAt(1, changed), t0.Add(time.Minute))
			if got := f.rec.eventsOf(id); len(got) != events || f.mustAgent(id).Intent != intent {
				t.Errorf("a change of %s wrote %d events, intent %+v", field, len(got)-events, f.mustAgent(id).Intent)
			}
		})
	}
}

// runFields returns the path of every leaf field of typ, a struct, below
// prefix.
func runFields(typ reflect.Type, prefix string) []string {
	var out []string
	for f := range typ.Fields() {
		path := prefix + f.Name
		if f.Type.Kind() == reflect.Struct && f.Type != reflect.TypeFor[time.Time]() {
			out = append(out, runFields(f.Type, path+".")...)
			continue
		}
		out = append(out, path)
	}
	return out
}

// mustAgent returns agent id as attn.db keeps it.
func (f *fixture) mustAgent(id string) store.Agent {
	f.t.Helper()
	rec, err := f.rec.Agent(f.t.Context(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return rec
}

// setRunField changes the field at path in v to a value it doesn't hold.
func setRunField(v reflect.Value, path string) {
	name, rest, nested := strings.Cut(path, ".")
	f := v.FieldByName(name)
	if nested {
		setRunField(f, rest)
		return
	}
	switch k := f.Kind(); {
	case k == reflect.String:
		f.SetString(f.String() + "x")
	case k == reflect.Bool:
		f.SetBool(!f.Bool())
	case k == reflect.Int || k == reflect.Int64:
		f.SetInt(f.Int() + 7)
	case k == reflect.Pointer && f.IsNil():
		f.Set(reflect.New(f.Type().Elem()))
	case k == reflect.Slice:
		f.Set(reflect.Append(f, reflect.New(f.Type().Elem()).Elem()))
	case f.Type() == reflect.TypeFor[time.Time]():
		f.Set(reflect.ValueOf(t0.Add(-time.Hour)))
	default:
		panic("a field of a kind setRunField doesn't change: " + path)
	}
}
