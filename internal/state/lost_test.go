package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// cantTell is r as a harness lists it that can't tell what it does.
func cantTell(r node.Run) node.Run {
	r.Activity, r.Because, r.Background, r.Pending = model.ActivityUnknown, "", false, model.Pending{}
	r.Detail, r.ChangedAt = "unknown: can't tell yet", time.Time{}
	return r
}

// requesting is r waiting on you to approve request id, asked at at.
func requesting(r node.Run, id string, at time.Time) node.Run {
	r.Activity, r.Because, r.ChangedAt = model.ActivityNeedsYou, model.BecauseApproval, at
	r.Pending = model.Pending{ID: id, Kind: model.PendingApproval, Tool: "Bash", Since: at}
	return r
}

// antigravityFixture is a fixture whose node runs Claude and Antigravity.
func antigravityFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, harnesses: []node.HarnessInfo{
		{ID: "claude", Name: "Claude Code", Capabilities: []string{"hooks", "transcripts", "restart", "move", "reply"}},
		{ID: model.HarnessAntigravity, Name: "Antigravity", Capabilities: []string{}},
	}}
	f.restart()
	return f
}

// antigravityObserved is the health of a node observing Claude and Antigravity.
var antigravityObserved = node.Health{Interval: 15 * time.Second, Harnesses: []node.HarnessHealth{
	{Harness: "claude", LastAttempt: t0, LastSuccess: t0, Version: "2.1.304"},
	{Harness: model.HarnessAntigravity, LastAttempt: t0, LastSuccess: t0, Version: "1.6.4"},
}}

// wantAttention checks how many agents the board sums up as needing you and as
// unknown.
func (f *fixture) wantAttention(when string, needYou, unknown int) {
	f.t.Helper()
	if got := f.Board("").Attends(); got != (model.Attention{NeedsYou: needYou, Unknown: unknown}) {
		f.t.Errorf("%s: %+v, want %d needing you, %d unknown", when, got, needYou, unknown)
	}
}

// A look or two that can't tell leaves the counts alone: what the agent waits on
// you for counts on, since when it did, and its card alone says that attn can't
// tell. So does it across a daemon's start, but since the time of the event that
// told of it, where the harness said an earlier one. Going and coming back are
// news each; a daemon's first look is none.
func TestAShortLossOfSight(t *testing.T) {
	const request = "r-1"
	for _, h := range []struct {
		name    string
		fixture func(*testing.T) *fixture
		run     node.Run
		health  node.Health
	}{
		{"Claude", newFixture, requesting(run("a", "", ""), request, time.Time{}), healthy},
		{"OpenCode", openCodeFixture, requesting(openCodeRun("ses_a", "", ""), request, time.Time{}), openCodeObserved},
		{"Codex", codexFixture, requesting(inHarness(model.HarnessCodex), request, time.Time{}), codexObserved},
		{"Antigravity", antigravityFixture, requesting(inHarness(model.HarnessAntigravity), request, time.Time{}), antigravityObserved},
	} {
		for _, dated := range []bool{true, false} {
			for _, restart := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, dated %v, restarted %v", h.name, dated, restart), func(t *testing.T) {
					f, asks := h.fixture(t), h.run
					if dated {
						asks = withHint(asks, t0.Add(-time.Minute))
					}
					look := func(r node.Run, at time.Time) {
						f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: h.health}, at)
						f.Expire(at)
					}
					look(asks, t0)
					f.act(asks.Key, model.ActionSeen, model.ActionRequest{}, t0.Add(time.Second))
					since := f.agent(asks.Key).Since
					if restart {
						since = t0
						f.restartAt(t0.Add(10 * time.Second))
						f.wantAttention("before the first look", 1, 0)
					}
					for _, at := range []time.Time{t0.Add(15 * time.Second), t0.Add(30 * time.Second)} {
						look(cantTell(asks), at)
						f.wantAttention("while attn can't tell", 1, 0)
						a := f.agent(asks.Key)
						if a.State != model.StateUnknown || a.Unread == restart {
							t.Errorf("its card: %s, unread %v; want unknown, unread %v", a.State, a.Unread, !restart)
						}
						if !a.CountedSince().Equal(since) {
							t.Errorf("counts as waiting since %s, want %s", a.CountedSince(), since)
						}
					}
					look(asks, t0.Add(45*time.Second))
					f.wantAttention("told again", 1, 0)
					after := f.agent(asks.Key)
					if after.State != model.StateNeedsYou || !after.Unread || after.Lost != nil {
						t.Errorf("told again: %s, unread %v, lost %+v; want needs you, unread, none", after.State, after.Unread, after.Lost)
					}
				})
			}
		}
	}
}

// A run that this daemon's looks have shown is seen, though none could tell what it
// does and its harness has some it can't see: it is unknown since the first look,
// attn.db writable or not, and ends once it is gone. One that no look has shown goes
// on as the last daemon knew it.
func TestARunSeenAsUnknownAlone(t *testing.T) {
	for _, h := range []struct {
		name    string
		fixture func(*testing.T) *fixture
		run     node.Run
		health  node.Health
	}{
		{"Codex", codexFixture, inHarness(model.HarnessCodex), codexObserved},
		{"Antigravity", antigravityFixture, inHarness(model.HarnessAntigravity), antigravityObserved},
	} {
		for _, broken := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, attn.db failing %v", h.name, broken), func(t *testing.T) {
				f, shown, unshown := h.fixture(t), h.run, h.run
				shown.Activity, unshown.Activity = model.ActivityRunning, model.ActivityRunning
				unshown.Key, unshown.PID, unshown.Conversation.SessionID = shown.Key+"9", shown.PID+1, shown.Conversation.SessionID+"-b"
				f.Apply(node.Snapshot{Runs: []node.Run{shown, unshown}, Health: h.health}, t0)
				id, kept := f.agent(shown.Key).ID, f.agent(unshown.Key).ID
				f.restartAt(t0.Add(10 * time.Second))

				unseen := h.health
				unseen.Harnesses = slices.Clone(unseen.Harnesses)
				unseen.Harnesses[1].Unseen = true
				if broken {
					f.rec.fail(errors.New("disk full"))
				}
				first := t0.Add(15 * time.Second)
				for i := range 3 {
					r := cantTell(shown)
					r.Conversation.Title = fmt.Sprintf("look %d", i+1) // which attn.db is to take
					f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: unseen}, first.Add(time.Duration(i)*15*time.Second))
					if a := f.byID(id); a.State != model.StateUnknown || !a.Since.Equal(first) {
						t.Errorf("look %d: %s since %s; want it unknown since the first, %s", i+1, a.State, a.Since, first)
					}
				}
				f.rec.fail(nil)
				f.Apply(node.Snapshot{Health: unseen}, first.Add(time.Minute))
				if _, live := f.find(shown.Key); live || len(f.rec.eventsOf(id, store.EventRunEnded)) != 1 {
					t.Errorf("gone, it is on the board: %v, with %d ends in the log; want it ended", live, len(f.rec.eventsOf(id, store.EventRunEnded)))
				}
				if a := f.byID(kept); a.Activity != model.ActivityUnknown || a.Detail != detailNotSeen || len(f.rec.eventsOf(kept, store.EventRunEnded)) != 0 {
					t.Errorf("one no look has shown: %s, %q; want it unknown still", a.Activity, a.Detail)
				}
			})
		}
	}
}

// A look that can't tell what a run does may name nothing of it either, as a daemon's
// first at an agy whose files it can't read. The agent goes on as on record: the next
// look that can tell has it as that says, and one whose run ends first is resumed
// from its card, on its conversation and in its folder.
func TestALookThatNamesNothing(t *testing.T) {
	for _, harness := range []string{model.HarnessClaude, model.HarnessCodex} {
		for _, restart := range []bool{false, true} {
			for _, named := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, restarted %v, its conversation named %v", harness, restart, named), func(t *testing.T) {
					f, r := codexFixture(t), recorded(harness)
					look := func(r node.Run, at time.Duration) {
						f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: codexObserved}, t0.Add(at))
					}
					look(r, 0)
					id := f.agent(r.Key).ID
					if restart {
						f.restartAt(t0.Add(10 * time.Second))
					}
					blank := namesNothing(r)
					if named {
						blank.Conversation.SessionID = r.Conversation.SessionID
					}
					for i := range 2 {
						look(blank, time.Duration(15+15*i)*time.Second)
						if a := f.byID(id); a.State != model.StateUnknown || a.SessionID != r.Conversation.SessionID || a.Title != r.Conversation.Title || a.Cwd != r.Cwd {
							t.Errorf("look %d: %s, conversation %q, %q in %q; want it unknown, and as on record", i+1, a.State, a.SessionID, a.Title, a.Cwd)
						}
					}

					told := r
					told.Cwd, told.Conversation = "/Users/test/projects/y", node.Conversation{SessionID: "s-next", Title: "another"}
					look(told, 45*time.Second)
					if a := f.byID(id); a.State != model.StateRunning || a.SessionID != "s-next" || a.Title != "another" || a.Cwd != told.Cwd {
						t.Errorf("told again: %s, conversation %q, %q in %q; want it as the look says", a.State, a.SessionID, a.Title, a.Cwd)
					}

					look(r, time.Minute)
					look(blank, 75*time.Second)
					f.Apply(node.Snapshot{Exits: map[string]model.Exit{r.Key: model.ExitClosed}, Health: codexObserved}, t0.Add(90*time.Second))
					res, started, err := f.BeginResume(id, nextKey(), t0.Add(100*time.Second))
					if err != nil || !started || res.Session != r.Conversation.SessionID || res.Dir != r.Cwd || !res.Begun {
						t.Fatalf("resumed on %q in %q, begun %v: %v, %v; want its conversation in its folder", res.Session, res.Dir, res.Begun, started, err)
					}

					// The run attn starts for it is another: it keeps nothing by that.
					f.ResumeStarted(res.Op.ID, t0.Add(101*time.Second))
					next := namesNothing(r)
					next.Key, next.PID, next.RunID = "pid:8:1", 8, res.Op.Run
					look(next, 105*time.Second)
					if rec := f.agents[id].rec; f.agents[id].run != next.Key || rec.SessionID != "" || rec.Begun || rec.Cwd != "" || rec.Title != "?" {
						t.Errorf("in a new run: conversation %q, begun %v, %q in %q; want none of it kept", rec.SessionID, rec.Begun, rec.Title, rec.Cwd)
					}
				})
			}
		}
	}
}

// Of what a look names, each has its own: the conversation, the title, which another
// conversation doesn't take over, and the folder. A look that can tell what the run
// does is taken at its word, also for what it doesn't name. A daemon's first look is no
// other. An agy is listed without all three, or its folder alone, while its open
// files can't be read; without conversation and title once another serves this home
// and it holds no lock; and without its title while agy's own list can't be read.
func TestWhatAnUnknownLookNames(t *testing.T) {
	const own, other = "s-own", "s-other"
	type names struct {
		session, title, name, cwd string
	}
	type record struct {
		session string
		begun   bool
		title   string
		source  model.TitleSource
		cwd     string
	}
	const x, y = "/Users/test/projects/x", "/Users/test/projects/y"
	was := record{own, true, "a title", model.TitleFromAITitle, x}
	for _, tt := range []struct {
		name  string
		look  names
		tells bool
		want  record
	}{
		{"nothing", names{}, false, was},
		{"all but its folder", names{session: own, title: was.title}, false, was},
		{"its folder alone", names{cwd: x}, false, was},
		{"all but its title", names{session: own, cwd: x}, false, was},
		{"its conversation alone", names{session: own}, false, was},
		{"another folder", names{session: own, cwd: y}, false, record{own, true, "a title", model.TitleFromAITitle, y}},
		{"a title alone", names{title: "new"}, false, record{own, true, "new", model.TitleFromAITitle, x}},
		{"a name alone", names{name: "called"}, false, record{own, true, "called", model.TitleFromName, x}},
		{"another conversation", names{session: other}, false, record{other, false, "x", model.TitleFromFolder, x}},
		{"another conversation and folder", names{session: other, cwd: y}, false, record{other, false, "y", model.TitleFromFolder, y}},
		{"nothing, and can tell", names{}, true, record{title: "?", source: model.TitleFromFolder}},
		{"its folder, and can tell", names{cwd: x}, true, record{title: "x", source: model.TitleFromFolder, cwd: x}},
	} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, restarted %v", tt.name, restart), func(t *testing.T) {
				f, r := antigravityFixture(t), recorded(model.HarnessAntigravity)
				r.Conversation = node.Conversation{SessionID: own, Title: was.title}
				f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: antigravityObserved}, t0)
				id := f.agent(r.Key).ID
				if restart {
					f.restartAt(t0.Add(10 * time.Second))
				}
				look := namesNothing(r)
				if tt.tells {
					look.Activity, look.Because, look.Detail = model.ActivityNeedsYou, model.BecauseTurnDone, "turn done"
				}
				look.Conversation, look.Name, look.Cwd = node.Conversation{SessionID: tt.look.session, Title: tt.look.title}, tt.look.name, tt.look.cwd
				f.Apply(node.Snapshot{Runs: []node.Run{look}, Health: antigravityObserved}, t0.Add(15*time.Second))
				rec, err := f.rec.Agent(t.Context(), id) // as attn.db has it
				if err != nil {
					t.Fatal(err)
				}
				if got := (record{rec.SessionID, rec.Begun, rec.Title, rec.TitleSource, rec.Cwd}); got != tt.want {
					t.Errorf("on record %+v, want %+v", got, tt.want)
				}
			})
		}
	}
}

// recorded is a run of harness at work, all of which it names.
func recorded(harness string) node.Run {
	r := inHarness(harness)
	r.Activity, r.Cwd = model.ActivityRunning, "/Users/test/projects/x"
	r.Conversation = node.Conversation{SessionID: "01a19caf-0000-7000-8000-000000000001", Title: "a title"}
	return r
}

// namesNothing is r as a harness lists it that can't tell what it does, nor what it
// runs or where.
func namesNothing(r node.Run) node.Run {
	r = cantTell(r)
	r.Name, r.Cwd, r.Conversation = "", "", node.Conversation{}
	return r
}

// An agent that waits on you is in one of the board's two counts at every moment,
// among those that need you or the unknown, whatever attn lost sight of first. A
// daemon that starts believes the event log where it says that the agent waits;
// that it works, only until its first look, since a request may have come with no
// event; and where neither tells, the agent is unknown at once.
func TestAWaitingAgentIsCounted(t *testing.T) {
	const (
		works   = "works"
		asks    = "asks"
		unknown = "unknown" // listed so
		unseen  = "unseen"  // not listed, its harness having some it can't see
		fails   = "fails"   // each look has, since the daemon's start
		notYet  = "not yet" // no look was made since
		starts  = "starts"  // a daemon does
	)
	needsYou, cant, none := model.Attention{NeedsYou: 1}, model.Attention{Unknown: 1}, model.Attention{}
	for _, tt := range []struct {
		name  string
		steps []string // 5 s apart
		// gap is what it counts as from the last step on, until 40 s after attn lost
		// sight of it, or after this daemon's start if that is later.
		gap model.Attention
	}{
		{"seen asking once", []string{asks, unknown}, needsYou},
		{"seen asking once, at work before", []string{works, asks, unknown}, needsYou},
		{"unknown for two looks", []string{asks, unknown, unknown}, needsYou},
		{"a start, its first look unknown", []string{asks, starts, unknown}, needsYou},
		{"a start, its first look can't see it", []string{asks, starts, unseen}, needsYou},
		{"a start, its looks failing", []string{asks, starts, fails}, needsYou},
		{"asked while no daemon ran, seen once", []string{works, starts, asks, unknown}, needsYou},
		{"unknown, a start, still unknown", []string{asks, unknown, starts, unknown}, cant},
		{"unknown, a start, its looks failing", []string{asks, unknown, starts, fails}, cant},
		{"the first look at it unknown", []string{unknown}, cant},
		{"asked while no daemon ran, seen once, a start", []string{works, starts, asks, starts, unknown}, cant},
		{"asked while no daemon ran, seen once, a start, its looks failing", []string{works, starts, asks, starts, fails}, cant},
		{"asked while no daemon ran, seen once, a start that can't see it", []string{works, starts, asks, starts, unseen}, cant},
		// attn never saw this one wait, and hasn't looked at that one.
		{"at work, then unknown", []string{works, unknown}, none},
		{"at work, a start, no look yet", []string{works, starts, notYet}, none},
	} {
		for _, h := range []struct {
			name    string
			fixture func(*testing.T) *fixture
			run     node.Run
			health  node.Health
		}{
			{"Claude", newFixture, run("a", "", ""), healthy},
			{"OpenCode", openCodeFixture, openCodeRun("ses_a", "", ""), openCodeObserved},
			{"Codex", codexFixture, inHarness(model.HarnessCodex), codexObserved},
			{"Antigravity", antigravityFixture, inHarness(model.HarnessAntigravity), antigravityObserved},
		} {
			t.Run(tt.name+", "+h.name, func(t *testing.T) {
				f, now, lost := h.fixture(t), t0, time.Time{}
				look := func(step string) node.Snapshot {
					s := node.Snapshot{Runs: []node.Run{h.run}, Health: h.health}
					switch r := &s.Runs[0]; step {
					case works:
						*r = withHint(*r, t0.Add(-time.Minute))
						r.Activity = model.ActivityRunning
					case asks:
						*r = requesting(*r, "r-1", now)
					case unknown:
						*r = cantTell(*r)
					case unseen, fails, notYet:
						s.Runs, s.Health.Harnesses = nil, slices.Clone(s.Health.Harnesses)
						for i := range s.Health.Harnesses {
							s.Health.Harnesses[i].Unseen, s.Health.Harnesses[i].Stale = step == unseen, step == fails
							if step != unseen {
								s.Health.Harnesses[i].LastSuccess = time.Time{}
							}
						}
					}
					return s
				}
				for _, step := range tt.steps {
					now = now.Add(5 * time.Second)
					switch step {
					case starts:
						f.restartAt(now)
						lost = now
						continue
					case works, asks:
						lost = time.Time{}
					default:
						if lost.IsZero() {
							lost = now
						}
					}
					f.Apply(look(step), now)
				}
				wantAt := func(when string, want model.Attention) {
					t.Helper()
					f.wantAttention(when, want.NeedsYou, want.Unknown)
					// The board's own columns, and the chief's tools with them, show it.
					if c := f.Board("").Counts; c.Unknown != 1 || c.Total != 1 {
						t.Errorf("%s: the columns count %+v, want it unknown", when, c)
					}
				}
				wantAt("at once", tt.gap)
				f.Expire(lost.Add(model.LostAfter - time.Millisecond))
				wantAt("just before 40 s", tt.gap)
				f.Expire(lost.Add(model.LostAfter))
				wantAt("at 40 s", cant)
				f.Expire(lost.Add(model.LostAfter + time.Millisecond))
				wantAt("just after", cant)
				// The next look that can tell ends it at once.
				f.Apply(look(asks), lost.Add(time.Minute))
				f.wantAttention("told again", 1, 0)
			})
		}
	}
}

// So is one on a host that stops answering, and on one that hasn't answered since
// the daemon started, which goes by the event log for no longer than 40 s.
func TestAWaitingAgentOnASilentHost(t *testing.T) {
	for _, tt := range []struct {
		name    string
		does    model.Activity
		restart bool
		gap     model.Attention
	}{
		{"it stops answering", model.ActivityNeedsYou, false, model.Attention{NeedsYou: 1}},
		{"silent since a start", model.ActivityNeedsYou, true, model.Attention{NeedsYou: 1}},
		{"at work, silent since a start", model.ActivityRunning, true, model.Attention{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			r := boxRun("pid:7:7", tt.does, "")
			if tt.does == model.ActivityNeedsYou {
				r.Because = model.BecauseApproval
			}
			f.Apply(onBox(answering, r), t0)
			lost := t0.Add(5 * time.Second)
			if tt.restart {
				f.restartAt(lost)
				f.wantAttention("before a look", tt.gap.NeedsYou, tt.gap.Unknown)
			}
			// It says nothing, look after look.
			for _, at := range []time.Duration{0, 15 * time.Second, model.LostAfter - time.Millisecond} {
				now := lost.Add(at)
				f.Apply(onBox(notAnsweringSince(lost)), now)
				f.Expire(now)
				f.wantAttention(at.String()+" on", tt.gap.NeedsYou, tt.gap.Unknown)
			}
			for _, at := range []time.Duration{model.LostAfter, time.Hour} {
				f.Apply(onBox(notAnsweringSince(lost)), lost.Add(at))
				f.Expire(lost.Add(at))
				f.wantAttention(at.String()+" on", 0, 1)
			}
			r.Activity, r.Because = model.ActivityNeedsYou, model.BecauseApproval
			f.Apply(onBox(answering, r), lost.Add(2*time.Hour))
			f.wantAttention("answering again", 1, 0)
		})
	}
}

// The 40 s count from the daemon's start, however late the host is first asked, and
// go on as it fails again and again: with another reason and time each, at once or
// after it answered without a view of its agents.
func TestAHostThatKeepsFailing(t *testing.T) {
	for _, tt := range []struct {
		does    model.Activity
		because model.Because
		gap     model.Attention
	}{
		{model.ActivityNeedsYou, model.BecauseApproval, model.Attention{NeedsYou: 1}},
		{model.ActivityRunning, "", model.Attention{}},
	} {
		for _, first := range []time.Duration{0, 25 * time.Second} {
			t.Run(fmt.Sprintf("%s, first asked %s after the start", tt.does, first), func(t *testing.T) {
				f := newFixture(t)
				f.Apply(onBox(answering, boxRun("pid:7:7", tt.does, tt.because)), t0)
				start := t0.Add(time.Hour)
				f.restartAt(start)
				over := start.Add(model.LostAfter)
				n := 0
				for now := start.Add(first); now.Before(start.Add(2 * model.LostAfter)); now = now.Add(2500 * time.Millisecond) {
					host := notAnsweringSince(now)
					if n++; n%3 == 0 {
						host = node.Host{Answering: true, Since: now, Stale: true}
					}
					host.Why = fmt.Sprintf("failure %d", n)
					f.Apply(onBox(host), now)
					want := tt.gap
					if now.Before(over) {
						if next := f.NextTimer(); !next.Equal(over) {
							t.Fatalf("%s after the start the next timer is at %s, want %s", now.Sub(start), next, over)
						}
					} else {
						want = model.Attention{Unknown: 1}
					}
					f.Expire(now)
					f.wantAttention(now.Sub(start).String()+" after the start", want.NeedsYou, want.Unknown)
				}
			})
		}
	}
}

// The board is told anew where nothing but its counts changes, and once: Claude
// fails already after a start as Codex does too at its first look, whose agent
// counts as unknown from then on. Neither a card nor the trust line says more.
func TestACountAloneIsToldOnce(t *testing.T) {
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, harnesses: []node.HarnessInfo{
		{ID: "claude", Name: "Claude Code"}, {ID: model.HarnessCodex, Name: "Codex"},
	}}
	f.restart()
	of := func(claude, codex node.HarnessHealth, runs ...node.Run) node.Snapshot {
		claude.Harness, codex.Harness = "claude", model.HarnessCodex
		s := snapshot(runs...)
		s.Health = node.Health{Interval: 15 * time.Second, Harnesses: []node.HarnessHealth{claude, codex}}
		return s
	}
	works := func(key, harness string) node.Run {
		r := run(key, model.ActivityRunning, "")
		r.Harness = harness
		return r
	}
	seen, fails, none := node.HarnessHealth{LastAttempt: t0, LastSuccess: t0}, node.HarnessHealth{LastAttempt: t0, ConsecutiveFailures: 1, Stale: true}, node.HarnessHealth{}
	f.Apply(of(seen, seen, works("pid:1:1", "claude"), works("pid:2:2", model.HarnessCodex)), t0)
	f.restartAt(t0.Add(time.Minute))
	f.Apply(of(fails, none), t0.Add(61*time.Second))
	f.wantAttention("Claude's look failed", 0, 1)
	seq, trust, agents := f.Board("").Seq, f.Status(t0).Trust, f.Agents().Agents
	for i := range 3 {
		if told := f.Apply(of(fails, fails), t0.Add(time.Duration(62+i)*time.Second)); told != (i == 0) {
			t.Errorf("look %d that both fail: told anew %v", i+1, told)
		}
		if got := f.Board("").Seq; got != seq+1 {
			t.Errorf("look %d that both fail: at %d, want %d", i+1, got, seq+1)
		}
		f.wantAttention("both failed", 0, 2)
	}
	if got := f.Status(t0).Trust; got != trust {
		t.Errorf("trust %+v, want it as it was, %+v", got, trust)
	}
	for i, a := range f.Agents().Agents {
		was := agents[i]
		was.Lost, a.Lost = nil, nil
		if !reflect.DeepEqual(a, was) {
			t.Errorf("an agent: %+v; want it as it was, %+v", a, was)
		}
	}
}

// inHarness is a run of harness, doing nothing yet.
func inHarness(harness string) node.Run {
	r := run("pid:7:1", "", "")
	r.Harness = harness
	return r
}

// That attn lost sight of an agent is news of it, so while it can't tell, the agent
// also says whether it was unread before: what the chief's desk is judged by
// (model.Chief.WaitsOnYou). To look at it meanwhile reads both.
func TestUnreadBeforeAGap(t *testing.T) {
	for _, restart := range []bool{false, true} {
		for _, read := range []bool{false, true} {
			t.Run(fmt.Sprintf("read %v, restarted %v", read, restart), func(t *testing.T) {
				f, asks := newFixture(t), requesting(run("a", "", ""), "r-1", t0)
				f.Apply(snapshot(asks), t0)
				if read {
					f.act("a", model.ActionSeen, model.ActionRequest{}, t0)
				}
				if restart {
					f.restartAt(t0.Add(5 * time.Second))
				}
				f.Apply(snapshot(cantTell(asks)), t0.Add(10*time.Second))
				if a := f.agent("a"); a.Lost == nil || a.Lost.Unread == read || a.Unread != (!read || !restart) {
					t.Errorf("unread %v, lost %+v; want it to have been unread %v", a.Unread, a.Lost, !read)
				}
				f.act("a", model.ActionSeen, model.ActionRequest{}, t0.Add(11*time.Second))
				if a := f.agent("a"); a.Lost == nil || a.Lost.Unread || a.Unread {
					t.Errorf("looked at: unread %v, lost %+v; want it read", a.Unread, a.Lost)
				}
			})
		}
	}
}

// An event attn can't read, as one a later attn wrote, says nothing of what its
// agent did, which is unknown then: the daemon starts, says so in its log, and
// knows the others.
func TestAnEventThatCantBeRead(t *testing.T) {
	f := newFixture(t)
	a, b := run("a", model.ActivityNeedsYou, model.BecauseApproval), run("b", model.ActivityNeedsYou, model.BecauseApproval)
	f.Apply(snapshot(a, b), t0)
	broken := store.Event{At: t0, Source: store.SourcePoll, Type: store.EventActivity, AgentID: AgentID("local", "a"), Payload: json.RawMessage(`{"activity":"needs_you","because":7}`)}
	if err := f.rec.Write(t.Context(), func(tx store.Tx) error { _, err := tx.Append(broken); return err }); err != nil {
		t.Fatal(err)
	}
	f.restartAt(t0.Add(time.Minute))
	f.wantAttention("before the first look", 1, 1)
	if logs := f.logs.String(); !strings.Contains(logs, "couldn't read what an agent was last seen doing") {
		t.Errorf("the log doesn't say so: %s", logs)
	}
	f.Apply(snapshot(a, b), t0.Add(61*time.Second))
	f.wantAttention("at the first look", 2, 0)
}

// What an agent was last seen doing counts for model.LostAfter and no longer,
// with no look at it needed: a timer ends it. So one settled out of attn's sight
// counts as waiting no longer than that.
func TestALongLossOfSight(t *testing.T) {
	f := newFixture(t)
	asked := run("a", model.ActivityNeedsYou, model.BecauseApproval)
	f.Apply(snapshot(asked), t0)
	lost := t0.Add(15 * time.Second)
	f.Apply(snapshot(cantTell(asked)), lost)
	select {
	case <-f.Timers():
	default:
		t.Error("whoever waits for the next timer isn't told of the new one")
	}
	over := lost.Add(model.LostAfter)
	if next := f.NextTimer(); !next.Equal(over) {
		t.Errorf("the next timer is due at %s, want %s", next, over)
	}
	if f.Expire(over.Add(-time.Millisecond)) {
		t.Error("changed before its time")
	}
	f.wantAttention("just before", 1, 0)
	seq := f.Seq()
	if !f.Expire(over) || f.Seq() == seq {
		t.Error("no change told once its time is over")
	}
	f.wantAttention("over", 0, 1)
	if next := f.NextTimer(); !next.IsZero() {
		t.Errorf("a timer still due at %s", next)
	}
	// A daemon that starts since says so at once, from the event log.
	f.restartAt(over.Add(time.Hour))
	f.Expire(over.Add(time.Hour))
	f.wantAttention("after a start", 0, 1)
}

// An agent that comes to need you as attn can tell again counts at once, and is
// news, as does one found needing you for something else.
func TestNeedingYouIsNeverLate(t *testing.T) {
	for _, tt := range []struct {
		name string
		was  node.Run
	}{
		{"running before", run("a", model.ActivityRunning, "")},
		{"needing you for another reason", run("a", model.ActivityNeedsYou, model.BecauseTurnDone)},
		{"asked the same before", withHint(run("a", model.ActivityNeedsYou, model.BecauseApproval), t0.Add(-time.Minute))},
		{"never seen", cantTell(run("a", "", ""))},
	} {
		for _, gap := range []time.Duration{2 * time.Second, time.Hour} {
			f := newFixture(t)
			f.Apply(snapshot(tt.was), t0)
			f.act("a", model.ActionSeen, model.ActionRequest{}, t0)
			f.Apply(snapshot(cantTell(tt.was)), t0.Add(time.Second))
			back := t0.Add(time.Second + gap)
			f.Expire(back)
			f.Apply(snapshot(withHint(run("a", model.ActivityNeedsYou, model.BecauseApproval), back)), back)
			f.wantAttention(tt.name+", after "+gap.String(), 1, 0)
			if a := f.agent("a"); a.State != model.StateNeedsYou || !a.Unread || !a.Since.Equal(back) {
				t.Errorf("%s, after %s: %s, unread %v, since %s; want needs you, unread, since %s", tt.name, gap, a.State, a.Unread, a.Since, back)
			}
		}
	}
}
