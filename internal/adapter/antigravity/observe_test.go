package antigravity

import (
	"cmp"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
)

// onTurn puts an agy on conversation A a minute after it started, its turn
// begun ten seconds ago, with last as the turn's last step.
func onTurn(w *world, last ...written) *proc {
	p := w.agy(100).holds(convA)
	w.pass(time.Minute)
	w.steps(convA, append([]written{at(w.now.Add(-10*time.Second), 0, stepPrompt, statusDone)}, last...)...)
	w.summary(convA, row{status: summaryRunning, busy: true, title: "Fix the tests"})
	return p
}

// An agent that waits, alone on its conversation, as another window starts: at a look before
// that one has a log, and at those while it is at its start screen.
func TestAnotherWindowStarts(t *testing.T) {
	const second, window = "unknown | " + unknownSecond, "unknown | " + unknownWindow
	for _, tt := range []struct {
		name, version           string
		args                    []string
		noLog, atOnce, atScreen string
	}{
		{"agy", "1.6.4", nil, saysApproval, saysApproval, saysApproval},
		{"agy, of a version that named no conversation yet", "1.7.0", nil, saysApproval, saysApproval, window},
		{"agy --conversation", "1.6.4", []string{"--conversation", convB}, saysApproval, saysApproval, saysApproval},
		{"agy --conversation with its own", "1.6.4", []string{"--conversation", convA}, second, saysApproval, saysApproval},
		{"agy --conversation, twice", "1.6.4", []string{"--conversation", convA, "--conversation", convB}, second, saysApproval, saysApproval},
		{"agy --conversation, one of them none", "1.6.4", []string{"--conversation", convB, "-r", "last"}, second, saysApproval, saysApproval},
		{"agy -c", "1.6.4", []string{"-c"}, saysApproval, saysApproval, saysApproval},
		{"agy -c --conversation", "1.6.4", []string{"-c", "--conversation", convB}, second, saysApproval, saysApproval},
		{"agy -p", "1.6.4", []string{"-p", "go on"}, saysApproval, saysApproval, saysApproval},
		{"agy -p --conversation", "1.6.4", []string{"-p", "go on", "--conversation", convB}, saysApproval, saysApproval, saysApproval},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			onTurn(w, approval(w.now, false))
			var first node.Run
			looks := func(when, want string) {
				w.pass(time.Second)
				runs := w.look().Runs
				i := slices.IndexFunc(runs, func(r node.Run) bool { return r.PID == 100 })
				if i < 0 {
					t.Fatalf("%s, %s: no such run", tt.name, when)
				}
				r := runs[i]
				if first.PID == 0 {
					first = r
				}
				if got := said(r); got != want {
					t.Errorf("%s, %s: %q, want %q", tt.name, when, got, want)
				}
				if want == saysApproval && (!r.ChangedAt.Equal(first.ChangedAt) || r.Pending.ID != first.Pending.ID) {
					t.Errorf("%s, %s: it is another request than before", tt.name, when)
				}
			}
			looks("before", saysApproval)
			p := w.agy(200, tt.args...)
			p.logsLate()
			looks("with no log yet", tt.noLog)
			p.unwritten = logText(w.now.Local(), tt.version)
			p.logComes()
			looks("its log just begun", tt.atOnce)
			w.pass(opensWithin)
			looks("at its start screen", tt.atScreen)
			p.holds(convB)
			looks("on a conversation of its own", saysApproval)
		})
	}
}

// A window at its start screen says in its log that it has no conversation, in whatever
// version. It can be on one again once anything says so, now or since.
func TestAWindowThatSaysItHasNoConversation(t *testing.T) {
	const second, window = "unknown | " + unknownSecond, "unknown | " + unknownWindow
	resumes := func(p *proc, id string) { p.closes(stepsEnd).opens(id).redraws(id) }
	for _, tt := range []struct {
		name  string
		names bool     // its log's line that names a conversation is in words attn knows
		args  []string // beside agy
		does  func(p *proc, look func())
		want  string
	}{
		{"it stays there", false, nil, func(*proc, func()) {}, saysApproval},
		{"for an hour, and attn starts anew", false, nil, func(p *proc, look func()) {
			p.w.pass(time.Hour)
			p.w.restart()
			look()
		}, saysApproval},
		{"it ends, and attn has started anew", false, nil, func(p *proc, look func()) {
			p.w.restart()
			look()
			p.w.end(200)
			look()
		}, saysApproval},
		{"it was told to go on with its last one", false, []string{"-c"}, func(*proc, func()) {}, window},
		{"it was told to open one", false, []string{"--conversation", convB}, func(*proc, func()) {}, window},
		{"its files can't be looked at any more", false, nil, func(p *proc, look func()) {
			p.openErr = errors.New("made up")
			look()
		}, second},
		{"it begins one of its own", false, nil, func(p *proc, _ func()) { p.holds(convB) }, saysApproval},
		{"it opens the agent's", false, nil, func(p *proc, _ func()) { resumes(p, convA) }, saysShared},
		{"its log alone says that it opens the agent's", false, nil, func(p *proc, _ func()) { p.redraws(convA) }, saysShared},
		{"it has the agent's open, and its log doesn't say so", false, nil, func(p *proc, _ func()) { p.opens(convA) }, saysShared},
		{"it has a subagent's lock, and its log doesn't say so", false, nil, func(p *proc, _ func()) { p.reopens(convC) }, saysShared},
		{"it was on the agent's between two looks", false, nil, func(p *proc, _ func()) {
			resumes(p, convA)
			p.w.pass(time.Second)
			resumes(p, convB)
		}, "unknown | " + unknownLeft},
		{"the same, in a line attn knows from before", true, nil, func(p *proc, _ func()) {
			p.shows(convA)
			p.w.pass(time.Second)
			p.shows(convB)
		}, "unknown | " + unknownLeft},
		{"it was on the agent's, and says since that it has none", false, nil, func(p *proc, _ func()) {
			resumes(p, convA)
			p.w.pass(time.Second)
			p.closes(stepsEnd).redraws("")
		}, saysShared},
		{"the same, in a line attn knows from before", true, nil, func(p *proc, _ func()) {
			p.shows(convA)
			p.w.pass(time.Second)
			p.redraws("")
		}, saysShared},
		{"it had another's open that its log didn't name, and says since that it has none", false, nil, func(p *proc, look func()) {
			p.opens(convD)
			look()
			p.closes(stepsEnd).redraws("")
		}, window},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			onTurn(w, approval(w.now, false)).opens(convC)
			w.steps(convC, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone))
			w.summary(convC, row{parent: convA})
			look := func() {
				w.pass(2 * time.Second)
				w.look()
			}
			look()
			p := w.agy(200, tt.args...)
			p.rewords(!tt.names, false, false)
			p.redraws("")
			w.pass(opensWithin)
			look()
			tt.does(p, look)
			w.pass(2 * time.Second)
			if got := w.saying()[100]; got != tt.want {
				t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
			}
		})
	}
}

// What to do about another is said only where a prompt there, or its end, helps, whichever
// of two that attn can't place it looks at first.
func TestWhatToDoAboutAnother(t *testing.T) {
	for _, tt := range []struct {
		name, want string
		others     func(w *world) (window, failing *proc)
	}{
		{"a window", unknownWindow, func(w *world) (*proc, *proc) { return w.agy(200), nil }},
		{"one that can't be looked at", unknownSecond, func(w *world) (*proc, *proc) { return nil, w.agy(300) }},
		{"both", unknownWindow, func(w *world) (*proc, *proc) { return w.agy(200), w.agy(300) }},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			onTurn(w, approval(w.now, false))
			window, failing := tt.others(w)
			for _, p := range []*proc{window, failing} {
				if p != nil {
					p.rewords(true, true, true)
				}
			}
			if failing != nil {
				failing.openErr = errors.New("made up")
			}
			w.pass(opensWithin)
			for range 40 { // the order it goes through them changes, most often a little
				w.look()
				w.pass(2 * time.Second)
				if got := w.saying()[100]; got != "unknown | "+tt.want {
					t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
				}
			}
			if window != nil && failing == nil {
				window.holds(convB)
				if got := w.saying()[100]; got != saysApproval {
					t.Errorf("%s, given its first prompt: %q", tt.name, got)
				}
			}
		})
	}
}

// Of one that has only just begun, and was told to open another conversation, whatever its
// files or its log say counts at once.
func TestAnotherBeginsElsewhere(t *testing.T) {
	const second = "unknown | " + unknownSecond
	for _, tt := range []struct {
		name, want string
		does       func(p *proc, look func())
	}{
		{"nothing says where it is", saysApproval, func(*proc, func()) {}},
		{"its log names the conversation", saysShared, func(p *proc, _ func()) {
			p.shows(convA)
			p.logComes()
		}},
		{"it has the database open", saysShared, func(p *proc, _ func()) { p.opens(convA) }},
		{"it has a subagent's lock", saysShared, func(p *proc, _ func()) { p.reopens(convC) }},
		{"it had another database open", second, func(p *proc, look func()) {
			p.opens(convD)
			look()
			p.closes(stepsEnd)
		}},
		{"its log is there, and says nothing attn knows", second, func(p *proc, _ func()) {
			p.unwritten = logText(p.w.now.Local(), "1.7.0")
			p.logComes()
		}},
	} {
		for _, args := range [][]string{{"--conversation", convB}, {"--conversation", convB, "--no-server"}} { // as you start one, and as attn does
			inWorld(t, func(t *testing.T, w *world) {
				onTurn(w, approval(w.now, false)).opens(convC)
				w.steps(convC, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone))
				w.summary(convC, row{parent: convA})
				w.look()
				w.pass(time.Second)
				p := w.agy(200, args...)
				p.logsLate()
				tt.does(p, func() { w.look() })
				w.pass(time.Second)
				if got := w.saying()[100]; got != tt.want {
					t.Errorf("%s, %q: %q, want %q", tt.name, args, got, tt.want)
				}
			})
		}
	}
}

// After a look that couldn't tell, an agent that does what it did says the same time and
// the same request as before.
func TestTheSameAfterALookThatCannotTell(t *testing.T) {
	for _, tt := range []struct {
		name, says string
		set        func(w *world)
	}{
		{"an approval", saysApproval, func(w *world) { onTurn(w, approval(w.now, false)) }},
		{"a question", saysQuestion, func(w *world) { onTurn(w, at(w.now, 1, stepTool, statusWaiting, 1, 2, 9).calls(toolQuestion)) }},
		{"a subagent's approval", saysApproval, func(w *world) {
			onTurn(w, at(w.now, 1, stepTool, statusRunning, 1, 2)).opens(convB)
			w.steps(convB, at(w.now, 0, stepPrompt, statusDone), approval(w.now, false))
			w.summary(convB, row{parent: convA, status: summaryRunning})
		}},
		{"a turn done", saysDone, func(w *world) { onTurn(w, at(w.now, 1, stepReply, statusDone)); w.summary(convA, row{}) }},
		{"work", saysBusy, func(w *world) { onTurn(w, at(w.now, 1, stepTool, statusRunning, 1, 2)) }},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			tt.set(w)
			w.agy(200) // on no conversation, so with no lock to say where it is
			w.pass(2 * time.Second)
			was := w.look().Runs[0]
			back := w.noLogs()
			w.pass(2 * time.Second)
			lost := w.look().Runs[0]
			back()
			w.pass(2 * time.Second)
			is := w.look().Runs[0]
			if said(was) != tt.says || lost.Activity != model.ActivityUnknown || said(is) != tt.says {
				t.Fatalf("%s: %q, %q, %q; want %q, unknown for one look, and the same", tt.name, said(was), said(lost), said(is), tt.says)
			}
			if was.ChangedAt.IsZero() || !is.ChangedAt.Equal(was.ChangedAt) || is.Pending.ID != was.Pending.ID || (was.Pending.ID == "") != (was.Because != model.BecauseApproval && was.Because != model.BecauseQuestion) {
				t.Errorf("%s: since %v, asks %q; then since %v, asks %q", tt.name, was.ChangedAt, was.Pending.ID, is.ChangedAt, is.Pending.ID)
			}
		})
	}
}

func TestWhatARunCarries(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := onTurn(w, at(w.now, 1, stepTool, statusWaiting, 1, 2, 9).calls("run_command"))
		since := w.now
		w.steps(convA, at(since.Add(-10*time.Second), 0, stepPrompt, statusDone), at(since, 1, stepTool, statusWaiting, 1, 2, 9).calls("run_command"))
		w.pass(time.Second)
		r := w.look().Runs[0]
		want := node.Run{
			Key: node.ProcessKey(100, p.Start), Harness: "antigravity", PID: 100, StartedAt: p.Start, Kind: model.KindInteractive,
			Cwd: "/work", TTY: "/dev/ttys100", Terminal: model.TerminalGhostty, Conversation: node.Conversation{SessionID: convA, Title: "Fix the tests"},
			Activity: model.ActivityNeedsYou, Because: model.BecauseApproval, Detail: "approve run_command", ChangedAt: r.ChangedAt, TurnAt: r.TurnAt, By: node.ByPoll, Version: "1.6.4",
			Pending: model.Pending{ID: r.Pending.ID, Kind: model.PendingApproval, Tool: "run_command", Since: r.ChangedAt},
		}
		if got, want := describe(r), describe(want); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
		if !r.ChangedAt.Equal(since) || !r.TurnAt.Equal(since.Add(-10*time.Second)) {
			t.Errorf("changed at %v in the turn of %v, want %v in that of ten seconds before", r.ChangedAt, r.TurnAt, since)
		}
		if id := r.Pending.ID; id == "" || strings.Contains(id, convA[:8]) {
			t.Errorf("pending id %q, want one that doesn't hold the conversation's", id)
		}
	})
}

// Before its first prompt an agy has no conversation, and waits for you. Its
// folder is the process's.
func TestBeforeTheFirstPrompt(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := w.agy(100)
		r := w.look().Runs[0]
		if said(r) != saysDone || r.Conversation.SessionID != "" || !r.ChangedAt.Equal(p.Start) || r.Cwd != "/work" || r.Version != "1.6.4" {
			t.Errorf("%s on %q since %v in %q, version %q", said(r), r.Conversation.SessionID, r.ChangedAt, r.Cwd, r.Version)
		}
	})
}

// With no log of its own in agy's home, an agy isn't known to wait for its
// first prompt: it may keep its files elsewhere.
func TestAnAgyWithAnotherHome(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := w.agy(100, "--gemini_dir", "/elsewhere")
		p.open = []platform.OpenFile{{Path: "/elsewhere/antigravity-cli/log/cli-20261224_1.log", Write: true}, {Path: "/elsewhere/antigravity-cli/presence/" + convA + ".lock", Write: true}}
		if got := w.says(); got != "unknown | "+unknownLog {
			t.Errorf("says %q", got)
		}
	})
}

// A folder of agy's reached by a link is still agy's.
func TestAHomeThroughALink(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		link := t.TempDir() + "/gemini"
		if err := os.Symlink(w.home, link); err != nil {
			t.Fatal(err)
		}
		w.cfg.Home = link
		w.restart()
		onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		if got := w.says(); got != saysBusy {
			t.Errorf("says %q, want %q", got, saysBusy)
		}
	})
}

// Told to go on with its last conversation, an agy isn't idle while it opens it.
func TestGoingOnWithTheLastConversation(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.agy(100, "-c")
		if got := w.says(); got != "unknown | "+unknownOpening {
			t.Errorf("as it starts it says %q", got)
		}
		w.pass(time.Minute)
		if got := w.says(); got != saysDone {
			t.Errorf("with none to go on with it says %q", got)
		}
	})
}

// A /clear moves an agy to a new conversation at once, which waits for its
// first prompt.
func TestClear(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		w.says()
		p.holds(convB)
		w.steps(convB)
		if got := w.says(); got != "unknown | "+unknownMaking {
			t.Errorf("before agy lists it: %q", got)
		}
		w.summary(convB, row{status: summaryIdle})
		r := w.look().Runs[0]
		if said(r) != saysDone || r.Conversation.SessionID != convB {
			t.Errorf("says %q on %q, want %q on B", said(r), r.Conversation.SessionID, saysDone)
		}
	})
}

// A file agy only reads isn't one it holds: another's lock, or another's log.
func TestFilesOnlyRead(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		lock, log := w.path(locksDir, convB+lockEnd), w.path(logDir, "cli-20261224_999999.log")
		w.write(lock, "")
		w.newLog(log, "1.6.3")
		p.open = append(p.open, platform.OpenFile{Path: lock}, platform.OpenFile{Path: log})
		r := w.look().Runs[0]
		if said(r) != saysBusy || r.Conversation.SessionID != convA || r.Version != "1.6.4" {
			t.Errorf("says %q on %q, version %q", said(r), r.Conversation.SessionID, r.Version)
		}
	})
}

// An agy can start itself anew in its own process, with other arguments.
func TestAnAgyStartedAnew(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := w.agy(100)
		w.look()
		p.argv = []string{"agy", "--conversation", convA}
		if got := w.says(); got != "unknown | "+unknownUnheld {
			t.Errorf("says %q", got)
		}
		p.argv = []string{"agy", "server", "run"}
		if obs := w.look(); len(obs.Runs) != 0 {
			t.Errorf("a server is a run: %q", said(obs.Runs[0]))
		}
	})
}

func TestTwoLocks(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.agy(100).holds(convA, convB)
		if got := w.says(); got != "unknown | "+unknownMany {
			t.Errorf("says %q", got)
		}
	})
}

// On the shared server, or while one runs, an agy without a lock is unknown.
// One that holds its own is read as ever, and the server is no run.
func TestASharedServer(t *testing.T) {
	for _, tt := range []struct {
		name   string
		server func(w *world)
	}{
		{"started as one", func(w *world) { w.agy(200, "server", "run").TTY = "" }},
		{"started as one in a terminal", func(w *world) { w.agy(200, "server", "run").holds(convC) }},
		{"one agy starts by itself", func(w *world) { w.agy(200).holds(convC).TTY = "" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				onTurn(w, at(w.now, 1, stepReply, statusGenerating))
				w.agy(101).shows(convC)
				w.agy(102)
				tt.server(w)
				got := w.saying()
				unknown := "unknown | " + unknownServer
				if len(got) != 3 || got[100] != saysBusy || got[101] != unknown || got[102] != unknown {
					t.Errorf("%v", got)
				}
				w.end(200)
				w.look()
				if got := w.saying(); got[102] != saysDone {
					t.Errorf("once the server has gone, a new agy says %q", got[102])
				}
			})
		})
	}
	inWorld(t, func(t *testing.T, w *world) {
		w.agy(100, "--server")
		if got := w.says(); got != "unknown | "+unknownServer {
			t.Errorf("one told to use a server says %q", got)
		}
	})
}

// One told not to use the shared server, as each that attn starts, is never in doubt for
// one that runs. Nor is it taken for that server as its terminal goes before it does.
func TestAnAgyToldNotToUseTheServer(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.agy(100, "--no-server")
		w.agy(101)
		w.agy(200, "server", "run").TTY = ""
		if got := w.saying(); got[100] != saysDone || got[101] != "unknown | "+unknownServer {
			t.Errorf("beside a server: %v", got)
		}
	})
	inWorld(t, func(t *testing.T, w *world) {
		w.agy(100, "--no-server").TTY = ""
		w.agy(101)
		if got := w.saying(); len(got) != 1 || got[101] != saysDone {
			t.Errorf("beside one whose terminal has gone: %v", got)
		}
	})
}

// What a look says is gone counts at the second look in a row that says so. One
// that failed says neither.
func TestTwoLooksInARow(t *testing.T) {
	type step struct {
		do   func(w *world, p *proc)
		want string
	}
	nothing := func(_ *world, p *proc) { p.closes(convA) }
	again := func(_ *world, p *proc) { p.openErr = nil; p.reopens(convA) }
	fails := func(_ *world, p *proc) { p.openErr = errors.New("no such luck") }
	works := func(_ *world, p *proc) { p.openErr = nil }
	gone := func(w *world, _ *proc) { w.end(100) }
	back := func(w *world, p *proc) { w.procs[100] = p }
	unread := func(w *world, _ *proc) { w.infoErr = errors.New("no such luck") }
	read := func(w *world, _ *proc) { w.infoErr = nil }
	unlisted := func(w *world, _ *proc) { w.listErr = errors.New("no such luck") }
	listed := func(w *world, _ *proc) { w.listErr = nil }
	dead := func(p *proc) {
		p.Dead, p.argv, p.openErr, p.exeErr = true, nil, platform.ErrNoProcess, platform.ErrNoProcess
	}
	collected := func(w *world, p *proc) { dead(p); w.onListed = func() { w.end(100) } }
	deadUnread := func(w *world, p *proc) { dead(p); unread(w, p) }
	stays := func(*world, *proc) {}
	const ended, failed = "ended", "failed"
	unheld := "unknown | " + unknownUnheld
	for _, tt := range []struct {
		name  string
		steps []step
	}{
		{"nothing open once", []step{{nothing, saysBusy}, {again, saysBusy}, {nothing, saysBusy}, {again, saysBusy}}},
		{"nothing open twice", []step{{nothing, saysBusy}, {nothing, unheld}}},
		{"nothing open, a failed look, nothing open", []step{{nothing, saysBusy}, {fails, saysBusy}, {works, saysBusy}, {works, unheld}}},
		{"no such process once", []step{{gone, saysBusy}, {back, saysBusy}, {gone, saysBusy}, {back, saysBusy}}},
		{"no such process twice", []step{{gone, saysBusy}, {gone, ended}}},
		{"no such process, one that can't be asked about, no such process", []step{{gone, saysBusy}, {unread, saysBusy}, {read, saysBusy}, {read, ended}}},
		{"no such process, no list at all, no such process", []step{{gone, saysBusy}, {unlisted, failed}, {listed, saysBusy}, {listed, ended}}},
		{"dead, and collected before it is asked about", []step{{collected, saysBusy}, {stays, ended}}},
		{"dead, and one that can't be asked about", []step{{deadUnread, saysBusy}, {read, ended}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				p := onTurn(w, at(w.now, 1, stepReply, statusGenerating))
				if got := w.says(); got != saysBusy {
					t.Fatalf("at first it says %q", got)
				}
				for i, s := range tt.steps {
					s.do(w, p)
					obs, err := w.a.Observe(t.Context())
					got := failed
					switch {
					case err != nil:
					case len(obs.Runs) == 0:
						got = ended
						if _, ok := obs.Exits[node.ProcessKey(100, p.Start)]; !ok {
							t.Errorf("look %d says nothing of how it ended", i)
						}
					default:
						got = said(obs.Runs[0])
						if id := obs.Runs[0].Conversation.SessionID; id != convA {
							t.Errorf("look %d: on %q, want A", i, id)
						}
					}
					if got != s.want {
						t.Errorf("look %d says %q, want %q", i, got, s.want)
					}
				}
			})
		})
	}
}

// Where a look no longer finds an agy that attn may have started, it asks for another soon,
// which says that it has ended. Of one you started yourself it waits for the next.
func TestAnEndIsLookedForSoon(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		soon bool
	}{
		{"as attn starts one", []string{"--no-server"}, true},
		{"as attn resumes one", []string{"--conversation", convA, "--no-server"}, true},
		{"as you start one", nil, false},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			p := w.agy(100, tt.args...)
			due := func(when string, runs int, soon bool) {
				t.Helper()
				obs := w.look()
				want := time.Time{}
				if soon {
					want = w.now.Add(goneAgain)
				}
				if len(obs.Runs) != runs || !obs.Due.Equal(want) {
					t.Errorf("%s, %s: %d runs, the next look due at %s, want %d and %s", tt.name, when, len(obs.Runs), obs.Due, runs, want)
				}
			}
			due("there", 1, false)
			w.end(100)
			due("missed", 1, tt.soon)
			w.procs[100] = p
			due("there again", 1, false)
			w.end(100)
			due("gone", 1, tt.soon)
			w.pass(goneAgain)
			due("gone still", 0, false)
			due("after that", 0, false)
		})
	}
}

// It asks for one look soon, not for one after another while none can tell: neither
// where the processes can't be listed, nor where the one missing can't be asked about.
func TestAnEndThatCantBeTold(t *testing.T) {
	no := errors.New("no such luck")
	for _, tt := range []struct {
		name  string
		fails func(w *world, err error)
	}{
		{"no list of processes", func(w *world, err error) { w.listErr = err }},
		{"no word of that one", func(w *world, err error) { w.infoErr = err }},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			w.agy(100, "--no-server")
			soon := func(when string, want bool) {
				t.Helper()
				w.pass(goneAgain)
				if obs, _ := w.a.Observe(t.Context()); obs.Due.IsZero() == want {
					t.Errorf("%s, %s: the next look is due at %s, soon %t", tt.name, when, obs.Due, want)
				}
			}
			soon("there", false)
			w.end(100)
			soon("missed", true)
			tt.fails(w, no)
			for range 3 {
				soon("a look that can't tell", false)
			}
			tt.fails(w, nil)
			soon("missed again", true)
			soon("gone", false)
			soon("after that", false)
		})
	}
}

// One look finds no such process, and from the next on it is there again, but nothing
// of it can be read. It hasn't gone: neither for itself nor for one it shares with.
func TestMissedByOneLook(t *testing.T) {
	for _, tt := range []struct {
		name string
		of   int
		// want is what each says as it is missed, as it is there again, and after that.
		want [3]map[int]string
	}{
		{"the agent", 100, [3]map[int]string{{100: saysApproval}, {100: saysApproval}, {100: "unknown"}}},
		{"another on its conversation", 200, [3]map[int]string{{100: "unknown", 200: "unknown"}, {100: "unknown", 200: "unknown"}, {100: "unknown", 200: "unknown"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				first := onTurn(w, approval(w.now.Add(time.Second), false))
				w.pass(2 * time.Second)
				w.look()
				if tt.of == 200 {
					w.pass(time.Second)
					w.agy(200, "--conversation", convA).opens(convA).shows(convA)
					w.look()
				}
				p := w.procs[tt.of]
				says := func(when string, want map[int]string) {
					t.Helper()
					w.pass(2 * time.Second)
					got := w.saying()
					for pid := range got {
						if want[pid] == "unknown" && strings.HasPrefix(got[pid], "unknown | ") {
							got[pid] = "unknown"
						}
					}
					if !maps.Equal(got, want) {
						t.Errorf("%s: %v, want %v", when, got, want)
					}
				}
				w.end(tt.of)
				says("missed", tt.want[0])
				w.procs[tt.of] = p
				p.argsErr, p.placeErr, p.openErr = errors.New("made up"), errors.New("made up"), errors.New("made up")
				says("there again", tt.want[1])
				if tt.of == 200 { // the first's reply, or the other's
					w.steps(convA, at(begins, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone))
					first.logs("step.go:1", "a step")
				}
				says("the look after", tt.want[2])
				p.argsErr, p.placeErr, p.openErr = nil, nil, nil
				if tt.of == 100 {
					says("read again", map[int]string{100: saysApproval})
				} else {
					says("read again", tt.want[2])
				}
			})
		})
	}
}

// An agy that a look missed, and that the next one finds but can't read, is the
// agent it was, until it is read again or has gone: what is known of it goes by its
// pid and start. Another process under its pid is another agent, or none that can
// be read yet, and the agy has ended.
func TestAMissedAgyThatCantBeRead(t *testing.T) {
	no := errors.New("no such luck")
	for name, fail := range map[string]func(p *proc, err error){
		"its arguments":  func(p *proc, err error) { p.argsErr = err },
		"its terminal":   func(p *proc, err error) { p.placeErr = err },
		"its open files": func(p *proc, err error) { p.openErr = err },
		"its program":    func(p *proc, err error) { p.Comm, p.exeErr = "gravity", err },
		"all of it":      func(p *proc, err error) { p.argsErr, p.placeErr, p.openErr, p.exeErr = err, err, err, err },
	} {
		// missed is an agy at work, which the last look missed.
		missed := func(t *testing.T, w *world) (*proc, node.Run) {
			p := onTurn(w, at(w.now, 1, stepReply, statusGenerating))
			was := w.look().Runs[0]
			if said(was) != saysBusy || was.TTY != p.TTY || was.Conversation.SessionID != convA {
				t.Fatalf("at first: %q in %s on %q", said(was), was.TTY, was.Conversation.SessionID)
			}
			w.end(p.PID)
			w.pass(2 * time.Second)
			isStill(t, "missed", w.look(), was, saysBusy)
			w.pass(2 * time.Second)
			return p, was
		}
		t.Run(name+", for a while", func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				p, was := missed(t, w)
				seen := w.now.Add(-4 * time.Second)
				w.procs[p.PID] = p
				fail(p, no)
				unread := saysBusy
				if p.openErr != nil {
					unread = "unknown | " + lastSeen(unknownFiles, seen)
				}
				isStill(t, "unread", w.look(), was, saysBusy)
				for range 10 {
					w.pass(2 * time.Second)
					isStill(t, "still unread", w.look(), was, unread)
				}
				w.end(p.PID)
				isStill(t, "missed again", w.look(), was, unread)
				w.procs[p.PID] = p
				isStill(t, "unread again", w.look(), was, unread)
				fail(p, nil)
				isStill(t, "read again", w.look(), was, saysBusy)
				w.end(p.PID)
				w.look()
				if obs := w.look(); len(obs.Runs) != 0 || len(obs.Exits) != 1 {
					t.Errorf("gone: %d runs, exits %v", len(obs.Runs), obs.Exits)
				}
			})
		})
		t.Run(name+", its pid another's", func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				p, was := missed(t, w)
				fail(w.agy(p.PID), no)
				obs := w.look()
				if len(obs.Exits) != 1 || obs.Exits[was.Key] == "" {
					t.Errorf("the agy that was there: exits %v", obs.Exits)
				}
				for _, r := range obs.Runs {
					if r.Key == was.Key || r.Conversation.SessionID == convA {
						t.Errorf("the other is taken for it: %s on %q", r.Key, r.Conversation.SessionID)
					}
				}
			})
		})
	}
}

// isStill fails t unless obs has one agent, was, in its terminal and on its
// conversation, that says so, and none that ended.
func isStill(t *testing.T, when string, obs harness.Observation, was node.Run, says string) {
	t.Helper()
	if len(obs.Runs) != 1 || len(obs.Exits) != 0 {
		t.Fatalf("%s: %d runs, exits %v", when, len(obs.Runs), obs.Exits)
	}
	r := obs.Runs[0]
	if r.Key != was.Key || !r.StartedAt.Equal(was.StartedAt) || r.TTY != was.TTY || r.Conversation.SessionID != was.Conversation.SessionID || said(r) != says {
		t.Errorf("%s: %s in %s on %q says %q; want %s in %s on %q, %q", when, r.Key, r.TTY, r.Conversation.SessionID, said(r), was.Key, was.TTY, was.Conversation.SessionID, says)
	}
}

// A lock lost for good, with nothing to say which conversation the agy is on,
// leaves it with none: unknown, not waiting for a first prompt.
func TestALockLost(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		w.newLog(p.log, "1.6.4")
		w.look()
		p.closes(convA)
		w.look()
		r := w.look().Runs[0]
		if said(r) != "unknown | "+unknownLock || r.Conversation.SessionID != "" {
			t.Errorf("says %q on %q", said(r), r.Conversation.SessionID)
		}
	})
}

// Another process under its pid, or another program in its place, is seen, not
// missed: the agy has ended at that look.
func TestAnEndSeenAtOnce(t *testing.T) {
	for _, tt := range []struct {
		name string
		do   func(w *world, p *proc)
	}{
		{"its pid is another agy's", func(w *world, _ *proc) { w.agy(100, "-p", "hi").TTY = "" }},
		{"its pid is another program's", func(w *world, _ *proc) { p := w.agy(100); p.Comm, p.exe = "vim", "/usr/bin/vim" }},
		{"it runs another program", func(_ *world, p *proc) { p.Comm, p.exe = "zsh", "/bin/zsh" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				p := onTurn(w, at(w.now, 1, stepReply, statusGenerating))
				key := node.ProcessKey(100, p.Start)
				w.look()
				w.pass(time.Minute)
				tt.do(w, p)
				obs := w.look()
				if len(obs.Runs) != 0 || obs.Exits[key] == "" {
					t.Errorf("%d runs, exits %v", len(obs.Runs), obs.Exits)
				}
			})
		})
	}
}

// An agy that died leaves its database's WAL and no word of its end, but another
// agy on the conversation takes the WAL away. One that ended in order says so,
// on a quit and a closed terminal alike, and leaves the WAL only where another
// had the database open just then, as attn's reads do.
func TestHowAnAgyEnded(t *testing.T) {
	ends := func(w *world) map[string]model.Exit {
		w.end(100)
		w.look()
		return w.look().Exits
	}
	for _, tt := range []struct {
		name string
		do   func(w *world)
		want model.Exit
	}{
		{"killed", func(*world) {}, model.ExitVanished},
		{"closed", func(w *world) { w.closeDB(convA) }, model.ExitClosed},
		{"closed, its database open elsewhere", func(w *world) {
			p := w.procs[100]
			w.write(p.log, strings.Repeat("before\n", 200<<10))
			p.ends()
			w.write(p.log, strings.Repeat("after\n", 10<<10))
		}, model.ExitClosed},
		{"killed, the same words in a prompt", func(w *world) { w.write(w.procs[100].log, "say ] Language server shutting down\n") }, model.ExitVanished},
		{"killed, a line of agy's that says more", func(w *world) { w.procs[100].logs("server.go:1", "Language server shutting down idle workers") }, model.ExitVanished},
		{"killed, its log gone", func(w *world) {
			w.look()
			if err := os.Remove(w.procs[100].log); err != nil {
				w.t.Fatal(err)
			}
		}, ""},
		{"killed, another agy on its conversation", func(w *world) {
			w.agy(101, "--conversation", convA).opens(convA)
			w.closeDB(convA) // it takes the WAL away
		}, model.ExitVanished},
		{"closed, another agy on its conversation", func(w *world) {
			w.agy(101, "--conversation", convA).opens(convA)
			w.procs[100].ends()
		}, model.ExitClosed},
		{"its database can't be looked at", func(w *world) { w.look(); w.statErr = errors.New("no such luck") }, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				p := onTurn(w, at(w.now, 1, stepReply, statusGenerating))
				w.look()
				tt.do(w)
				if got := ends(w)[node.ProcessKey(100, p.Start)]; got != tt.want {
					t.Errorf("exit %q, want %q", got, tt.want)
				}
			})
		})
	}
	inWorld(t, func(t *testing.T, w *world) {
		w.agy(100)
		w.look()
		if got := ends(w); len(got) != 0 {
			t.Errorf("one that never had a conversation: %v, want nothing said", got)
		}
	})
}

// A title is agy's own. The folder is the process's, else the one agy lists.
func TestTheFolder(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		w.summary(convA, row{status: summaryRunning, folders: `["file:///projects/a%20b","file:///other"]`})
		p.dir = ""
		if got := w.look().Runs[0].Cwd; got != "/projects/a b" {
			t.Errorf("in %q, want the folder agy lists", got)
		}
		p.dir = "/moved"
		if got := w.look().Runs[0].Cwd; got != "/moved" {
			t.Errorf("in %q, want the process's", got)
		}
		p.dir = ""
		if got := w.look().Runs[0].Cwd; got != "/moved" {
			t.Errorf("in %q, want the process's as last seen", got)
		}
	})
}

// The version is the one the agy runs, as its log says, whatever is installed
// since.
func TestTheVersionAnAgyRuns(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		p.exe = "/opt/agy.1798086561585268000.old"
		w.newLog(p.log, "1.6.3")
		if got := w.look().Runs[0].Version; got != "1.6.3" {
			t.Errorf("version %q, want 1.6.3", got)
		}
	})
}

// A subagent's waits, work and unreadable steps are its agent's.
func TestSubagents(t *testing.T) {
	reply := func(w *world) written { return at(w.now.Add(-5*time.Second), 1, stepReply, statusDone, 8, 3) }
	for _, tt := range []struct {
		name string
		set  func(w *world)
		want string
		work int
		left bool
	}{
		{"one waits for approval", func(w *world) {
			w.steps(convB, at(w.now, 0, stepSystem, statusDone), at(w.now, 1, stepTool, statusWaiting).calls("run_command"))
			w.summary(convB, row{parent: convA, status: summaryRunning})
		}, saysApproval, 0, false},
		{"one's approval gave up unanswered, and it goes on", func(w *world) {
			w.steps(convB, at(w.now.Add(-time.Second), 1, stepTool, statusError, 1, 2, 9, 2, 7).calls("run_command"), at(w.now, 2, stepReply, statusGenerating))
			w.summary(convB, row{parent: convA, status: summaryRunning})
		}, "running | " + detailBackground, 1, false},
		{"the same, just given up", func(w *world) {
			w.steps(convB, at(w.now, 1, stepTool, statusError, 1, 2, 9, 2, 7).calls("run_command"))
			w.summary(convB, row{parent: convA, status: summaryRunning})
		}, "running | " + detailBackground, 1, false},
		{"one waits beside its agent's own failed reply", func(w *world) {
			w.steps(convA, at(w.now, 0, stepPrompt, statusDone), blocked(w.now, 1))
			w.steps(convB, at(w.now, 0, stepSystem, statusDone), at(w.now, 1, stepTool, statusWaiting).calls("run_command"))
			w.summary(convB, row{parent: convA, status: summaryRunning})
		}, saysApproval, 0, false},
		{"one's own reply was blocked just now", func(w *world) {
			w.steps(convB, at(w.now, 0, stepSystem, statusDone), blocked(w.now, 1))
			w.summary(convB, row{parent: convA, status: summaryRunning})
		}, "running | " + detailBackground, 1, false},
		{"the same, and no more came", func(w *world) {
			w.steps(convB, at(w.now.Add(-5*time.Second), 0, stepSystem, statusDone), blocked(w.now.Add(-5*time.Second), 1))
			w.summary(convB, row{parent: convA, status: summaryIdle})
		}, saysDone, 0, false},
		{"one's own subagent asks", func(w *world) {
			w.steps(convB, at(w.now, 0, stepSystem, statusDone), at(w.now, 1, stepTool, statusDone))
			w.summary(convB, row{parent: convA, status: summaryRunning})
			w.steps(convC, at(w.now, 0, stepSystem, statusDone), at(w.now, 1, stepTool, statusWaiting).calls("ask_question"))
			w.summary(convC, row{parent: convB, status: summaryRunning})
		}, saysQuestion, 1, false},
		{"one listed as idle waits, its database open", func(w *world) {
			w.steps(convB, at(w.now, 1, stepTool, statusWaiting).calls("run_command"))
			w.summary(convB, row{parent: convA, status: summaryIdle})
			w.procs[100].opens(convB)
		}, saysApproval, 0, false},
		{"two work on after the turn", func(w *world) {
			for _, id := range []string{convB, convC} {
				w.steps(id, at(w.now, 0, stepSystem, statusDone), at(w.now, 1, stepReply, statusGenerating))
				w.summary(id, row{parent: convA, status: summaryRunning})
			}
		}, "running | " + detailBackground, 2, false},
		{"one is about to begin", func(w *world) { w.summary(convB, row{parent: convA, status: summaryRunning}) }, "running | " + detailBackground, 1, false},
		{"one has finished", func(w *world) {
			w.steps(convB, at(w.now.Add(-5*time.Second), 0, stepReply, statusDone, 8, 3))
			w.summary(convB, row{parent: convA, status: summaryIdle})
			w.procs[100].opens(convB)
		}, saysDone, 0, false},
		{"a command runs on, and no subagent", func(w *world) {
			w.summary(convA, row{status: summaryIdle, busy: true})
		}, saysDone, 0, true},
		{"a turn just over, agy's list behind", func(w *world) {
			w.steps(convA, at(w.now, 1, stepReply, statusDone, 8, 3))
			w.summary(convA, row{status: summaryRunning, busy: true})
		}, saysBusy, 0, false},
		{"one can't be read", func(w *world) {
			w.steps(convB, at(w.now, 0, stepReply, statusGenerating))
			w.exec(stepsName(convB), "PRAGMA user_version = 9")
			w.summary(convB, row{parent: convA, status: summaryRunning})
		}, "unknown | " + unknownAgent, 0, false},
		{"one has a status attn doesn't know", func(w *world) {
			w.steps(convB, at(w.now, 0, stepTool, 10))
			w.summary(convB, row{parent: convA, status: summaryRunning})
		}, "unknown | " + unknownAgent, 0, false},
		{"an earlier process left one waiting", func(w *world) {
			w.steps(convB, at(w.now.Add(-time.Hour), 0, stepTool, statusWaiting).calls("run_command"))
			w.summary(convB, row{parent: convA, status: summaryRunning})
		}, saysDone, 0, false},
		{"another conversation's waits", func(w *world) {
			w.steps(convB, at(w.now, 0, stepTool, statusWaiting).calls("run_command"))
			w.summary(convB, row{parent: convD, status: summaryRunning})
		}, saysDone, 0, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				onTurn(w)
				w.steps(convA, at(w.now.Add(-10*time.Second), 0, stepPrompt, statusDone), reply(w))
				w.summary(convA, row{status: summaryIdle})
				tt.set(w)
				r := w.look().Runs[0]
				if said(r) != tt.want || r.Work.Subagents != tt.work || r.ShellLeft != tt.left || r.Background != (tt.want == "running | "+detailBackground) {
					t.Errorf("says %q, %d subagents, a command left: %v, background: %v", said(r), r.Work.Subagents, r.ShellLeft, r.Background)
				}
			})
		})
	}
}

// While an agent waits on you itself, what its subagents do doesn't hide it,
// and a subagent that can't be read doesn't either.
func TestAnAgentsOwnWaitComesFirst(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, at(w.now, 1, stepTool, statusWaiting).calls("ask_question"))
		w.steps(convB, at(w.now, 0, stepTool, 10))
		w.summary(convB, row{parent: convA, status: summaryRunning})
		if got := w.says(); got != saysQuestion {
			t.Errorf("says %q", got)
		}
	})
}

// Two agys were in one conversation, and the other's turn, which was longer, ended in an
// error. The agent's own next turn is done and leaves that as the last step. Beside a
// subagent in doubt it isn't the agent's error, but one of its own is.
func TestTheOthersErrorBesideASubagentInDoubt(t *testing.T) {
	const doubt = "unknown | " + unknownAgent
	for name, tt := range map[string]struct {
		theirs func(at time.Time, idx int) written
		own    bool
		want   string
	}{
		"its error for good": {func(at time.Time, idx int) written {
			return final(written{idx: idx, kind: stepError, status: statusDone, at: at})
		}, false, doubt},
		"its failed reply":   {blocked, false, doubt},
		"one of the agent's": {blocked, true, "needs_you | error | error"},
	} {
		t.Run(name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				w.agy(100).holds(convA)
				w.pass(time.Minute)
				turn := func(idx int) []written {
					return []written{at(w.now, idx, stepPrompt, statusDone), at(w.now, idx+1, stepReply, statusDone)}
				}
				first := turn(0)
				w.steps(convA, first...)
				w.summary(convA, row{})
				w.pass(time.Minute)
				w.look()
				b := w.agy(200, "--conversation", convA).opens(convA).shows(convA)
				w.pass(time.Second)
				w.look()
				last := tt.theirs(w.now, 4)
				w.steps(convA, slices.Concat(first, turn(2), []written{last})...)
				w.pass(5 * time.Second)
				b.ends()
				w.end(200)
				w.look()
				w.pass(time.Minute)
				w.look()
				if tt.own {
					last = blocked(w.now, 4)
				}
				w.steps(convA, slices.Concat(first, turn(2), []written{last})...)
				w.steps(convB, at(w.now, 0, stepSystem, statusDone), blocked(w.now, 1))
				w.summary(convB, row{parent: convA, status: summaryRunning})
				w.pass(retryLag + time.Second)
				w.look()
				wantSaying(t, w, "after its own turn", map[int]string{100: tt.want})
			})
		})
	}
}

// An agent whose own turn failed for good needs you, whatever a subagent is doing
// that attn can't tell. Any other word of its own may hide that the subagent waits.
func TestASubagentInDoubtBesideAnError(t *testing.T) {
	const failed, unsure = "needs_you | error | error", "unknown | " + unknownAgent
	for _, tt := range []struct {
		name string
		last func(w *world) written // the agent's own last step
		list string                 // what agy's list says of the agent
		want string
		work int
	}{
		{"it failed for good", func(w *world) written { return final(at(w.now, 1, stepError, statusDone)) }, summaryRunning, failed, 1},
		{"it failed, and agy's list is at idle", func(w *world) written { return blocked(w.now.Add(-5*time.Second), 1) }, summaryIdle, failed, 1},
		{"it failed, and agy tries again", func(w *world) written { return blocked(w.now, 1) }, summaryRunning, unsure, 0},
		{"its turn is done", func(w *world) written { return at(w.now.Add(-5*time.Second), 1, stepReply, statusDone) }, summaryIdle, unsure, 0},
		{"it works", func(w *world) written { return at(w.now, 1, stepReply, statusGenerating) }, summaryRunning, unsure, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				w.agy(100).holds(convA)
				w.pass(time.Hour)
				w.steps(convA, at(w.now.Add(-10*time.Second), 0, stepPrompt, statusDone), tt.last(w))
				w.summary(convA, row{status: tt.list})
				w.steps(convB, at(w.now.Add(-2*retryLag), 0, stepSystem, statusDone), blocked(w.now.Add(-2*retryLag), 1))
				w.steps(convC, at(w.now, 0, stepSystem, statusDone), at(w.now, 1, stepReply, statusGenerating))
				for _, id := range []string{convB, convC} {
					w.summary(id, row{parent: convA, status: summaryRunning})
				}
				if r := w.look().Runs[0]; said(r) != tt.want || r.Work.Subagents != tt.work || r.Background {
					t.Errorf("%q, %d subagents, background %v; want %q, %d", said(r), r.Work.Subagents, r.Background, tt.want, tt.work)
				}
				w.steps(convC, at(w.now, 1, stepTool, statusWaiting).calls("run_command"))
				if got := w.says(); got != saysApproval {
					t.Errorf("with another that asks it says %q", got)
				}
			})
		})
	}
}

func TestMoreSubagentsThanAreRead(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, at(w.now, 1, stepReply, statusDone))
		for i := range maxChildren + 1 {
			w.summary(strings.Replace(convB, "0000000b", "f"+string(rune('a'+i%26))+string(rune('a'+i/26))+"00000", 1), row{parent: convA, status: summaryRunning})
		}
		if got := w.says(); got != "unknown | "+unknownAgents {
			t.Errorf("says %q", got)
		}
	})
}

// Only the agy whose files or databases can't be read is unknown, and says why.
// Its conversation stays, and nothing of it goes into the log.
func TestWhatCantBeRead(t *testing.T) {
	const luck = "no such luck"
	for _, tt := range []struct {
		name string
		do   func(w *world, p *proc)
		// first and second are what the next two looks say.
		first, second string
	}{
		{"its open files", func(_ *world, p *proc) { p.openErr = errors.New(luck) }, saysBusy, "unknown | " + unknownFiles + " (last seen at "},
		{"its database is locked", func(w *world, _ *proc) { w.lockDB(convA) }, "unknown | " + unknownLocked, ""},
		{"its database is another version's", func(w *world, _ *proc) { w.exec(stepsName(convA), "PRAGMA user_version = 2") }, "unknown | " + mayWait + "agy keeps it in a way attn doesn't know: version 2 of steps, where attn knows 1", ""},
		{"its database has no status", func(w *world, _ *proc) {
			w.exec(stepsName(convA), "DROP INDEX idx_steps_status")
			w.exec(stepsName(convA), "ALTER TABLE steps RENAME COLUMN status TO state")
		}, "unknown | " + mayWait + "agy keeps it in a way attn doesn't know: steps has no status", ""},
		{"its database has gone", func(w *world, _ *proc) { w.dropDB(convA) }, "unknown | " + unknownMaking, ""},
		{"its database is being made", func(w *world, _ *proc) {
			w.dropDB(convA)
			w.write(w.path(stepsName(convA)), "")
		}, "unknown | " + unknownMaking, ""},
		{"its database is no database", func(w *world, _ *proc) {
			w.dropDB(convA)
			w.write(w.path(stepsName(convA)), strings.Repeat("not a database ", 100))
		}, "unknown | " + unknownRead, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				p := onTurn(w, at(w.now, 1, stepReply, statusGenerating))
				w.agy(101)
				w.look()
				tt.do(w, p)
				for i, want := range []string{tt.first, cmp.Or(tt.second, tt.first)} {
					obs := w.look()
					if len(obs.Runs) != 2 || said(obs.Runs[1]) != saysDone {
						t.Fatalf("look %d: %d runs, the other says %q", i, len(obs.Runs), said(obs.Runs[1]))
					}
					r := obs.Runs[0]
					if got := said(r); !strings.HasPrefix(got, want) || r.Conversation.SessionID != convA {
						t.Errorf("look %d says %q on %q, want %q on A", i, got, r.Conversation.SessionID, want)
					}
				}
				if log := w.log.String(); strings.Contains(log, convA) || strings.Contains(log, w.home) {
					t.Errorf("the log names the conversation:\n%s", log)
				}
			})
		})
	}
}

// Without the summaries only what waits on you is sure: they say whether a turn
// or a subagent runs.
func TestWithoutTheSummaries(t *testing.T) {
	for _, tt := range []struct {
		name string
		do   func(w *world)
	}{
		{"locked", func(w *world) { w.lockDB(summaries) }},
		{"of another version", func(w *world) { w.exec(summaries, "PRAGMA user_version = 4") }},
		{"not made", func(w *world) { w.dropDB(summaries) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				onTurn(w, at(w.now, 1, stepReply, statusDone))
				tt.do(w)
				if got := w.says(); got != "unknown | "+unknownList {
					t.Errorf("a finished turn says %q", got)
				}
				w.steps(convA, at(w.now, 1, stepTool, statusWaiting).calls("run_command"))
				if got := w.says(); got != saysApproval {
					t.Errorf("a wait says %q", got)
				}
			})
		})
	}
}

// Nothing agy or its user wrote comes out of an observation but the title.
func TestNothingElseComesOut(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := onTurn(w, at(w.now, 1, stepTool, statusWaiting).calls("run_command"), at(w.now, 2, stepError, statusDone))
		p.argv = append(p.argv, "-i", "PLANTED-prompt")
		p.logs("x.go:1", "PLANTED-log")
		w.steps(convB, at(w.now, 0, stepTool, 10))
		w.summary(convB, row{parent: convA, status: summaryRunning})
		out := describe(w.look().Runs[0]) + w.log.String()
		if strings.Contains(out, "PLANTED") {
			t.Errorf("a planted word came out:\n%s", out)
		}
	})
}
