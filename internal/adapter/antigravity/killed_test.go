package antigravity

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
)

// An agy that is killed leaves its unfinished steps as they are. Another agy,
// open since before that, can go on with the conversation (/resume), and has
// left nothing unfinished there itself.
func TestAKilledAgysConversationInAnother(t *testing.T) {
	const older = "unknown | " + unknownOlder
	command := func(status int, hist ...int) func(t time.Time) written {
		return func(t time.Time) written { return at(t, 1, stepTool, status, hist...).calls("run_command") }
	}
	waits, runs := command(statusWaiting, 1, 2, 9), command(statusRunning, 1, 2)
	marked, markedRunning := command(statusCanceled, 1, 2, 9), command(statusCanceled, 1, 2)
	replies := func(t time.Time) written { return at(t, 1, stepReply, statusGenerating) }
	for _, tt := range []struct {
		name string
		left func(t time.Time) written
		// restarts says the daemon has seen none of it.
		restarts bool
		do       func(w *world, p *proc)
		want     string
	}{
		{"an approval", waits, false, nil, older},
		{"an approval, the daemon restarted", waits, true, nil, older},
		{"a command", runs, false, nil, older},
		{"a command, the daemon restarted", runs, true, nil, older},
		{"a reply", replies, true, nil, older},
		{"an approval, marked as it was opened", marked, true, nil, "needs_you | turn_done | turn done · interrupted"},
		{"a command, marked as it was opened", markedRunning, true, nil, "needs_you | turn_done | turn done · interrupted"},
		{"an approval, the log in other words", waits, false, func(w *world, p *proc) { w.newLog(p.log, "1.6.4") }, older},
		// By the logs the one before can have been there after this one came.
		{"the same, the daemon restarted", waits, true, func(w *world, p *proc) { w.newLog(p.log, "1.6.4") }, saysLeft},
		{"a command, the same", runs, true, func(w *world, p *proc) { w.newLog(p.log, "1.6.4") }, saysLeft},
		{"a mark, the same", marked, true, func(w *world, p *proc) { w.newLog(p.log, "1.6.4") }, saysLeft},
		{"an approval, the log's last lines with no time", waits, true, func(w *world, p *proc) {
			w.write(p.log, strings.Repeat("words\n", clockWithin))
		}, older},
		{"an approval, opened there before too", waits, true, func(w *world, p *proc) {
			w.newLog(p.log, "1.6.4")
			now := w.now
			w.now = now.Add(-time.Hour)
			p.shows(convA)
			w.now = now
			p.shows(convA)
		}, saysLeft},
		{"an approval, its log gone", waits, true, func(w *world, p *proc) {
			if err := os.Remove(p.log); err != nil {
				w.t.Fatal(err)
			}
		}, saysLeft},
	} {
		for _, subagents := range []bool{false, true} {
			name := tt.name
			if subagents {
				name += ", a subagent's"
			}
			t.Run(name, func(t *testing.T) {
				inWorld(t, func(t *testing.T, w *world) {
					other := w.agy(200).holds(convB)
					w.steps(convB)
					w.summary(convB, row{})
					w.pass(2 * time.Hour)
					onTurn(w)
					write := func(s written) {
						prompt := at(w.now.Add(-10*time.Second), 0, stepPrompt, statusDone)
						if !subagents {
							w.steps(convA, prompt, s)
							return
						}
						w.steps(convA, prompt, at(s.at, 1, stepReply, statusDone))
						w.steps(convC, at(prompt.at, 0, stepSystem, statusDone), s)
						w.summary(convC, row{parent: convA, status: summaryRunning})
					}
					left := tt.left(w.now)
					write(left)
					if !tt.restarts {
						w.look()
						w.pass(2 * time.Second)
						w.look()
					}
					w.end(100)
					w.pass(10 * time.Second)
					if !tt.restarts {
						w.look()
						w.look()
						w.pass(2 * time.Second)
					}
					other.holds(convA)
					w.summary(convA, row{})
					if tt.do != nil {
						tt.do(w, other)
					}
					if tt.restarts {
						w.restart()
					}
					// What a subagent left there says nothing of this agy.
					want := tt.want
					if subagents && want != saysLeft {
						want = saysDone
					}
					for i := range 3 {
						if got := w.saying()[200]; !strings.HasPrefix(got, want) || strings.HasPrefix(got, saysApproval) {
							t.Errorf("look %d: %q, want %q", i, got, want)
						}
						w.pass(5 * time.Second)
					}
				})
			})
		}
	}
}

// A subagent that a killed agy had begun, still listed as at work and with no steps
// to say when, doesn't keep the agy resumed after it at work. One that this agy
// begins does, before it has steps too. Where the row doesn't say when it was
// written, it can be either's.
func TestAKilledAgysSubagentWithNoSteps(t *testing.T) {
	for _, tt := range []struct {
		name string
		made func(w *world)
	}{
		{"no database", func(*world) {}},
		{"an empty one", func(w *world) { w.write(w.path(stepsName(convB)), "") }},
		{"one with no steps", func(w *world) { w.steps(convB) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				began := w.now
				w.agy(100).holds(convA)
				w.steps(convA, at(began, 0, stepPrompt, statusDone), at(began, 1, stepReply, statusGenerating))
				w.summary(convA, row{status: summaryRunning, busy: true})
				w.summary(convB, row{parent: convA, status: summaryRunning})
				tt.made(w)
				w.look()
				w.end(100)
				w.pass(time.Minute)
				w.look()

				w.agy(200).holds(convA)
				w.pass(time.Minute)
				w.steps(convA, at(began, 0, stepPrompt, statusDone), at(began, 1, stepReply, statusCanceled, 8, 6),
					at(w.now, 2, stepPrompt, statusDone), at(w.now, 3, stepReply, statusDone, 8, 3))
				w.summary(convA, row{})
				w.pass(10 * time.Second)
				if got := w.says(); got != saysDone {
					t.Errorf("its turn over: %q, want %q", got, saysDone)
				}

				w.summary(convB, row{parent: convA, status: summaryRunning})
				if got, want := w.says(), "running | "+detailBackground; got != want {
					t.Errorf("a subagent of its own about to begin: %q, want %q", got, want)
				}
				for _, changed := range []string{"0001-01-01 00:00:00+00:00", "", "soon"} {
					w.exec(summaries, "UPDATE conversation_summaries SET last_modified_time = ? WHERE conversation_id = ?", changed, convB)
					if got, want := w.says(), "unknown | "+unknownAgent; got != want {
						t.Errorf("one listed at %q: %q, want %q", changed, got, want)
					}
				}
			})
		})
	}
}

// That attn can't tell whose a subagent with no steps is doesn't hide what its agent
// does itself: only once the turn is over does it matter. One that can't be read may
// be waiting for you, and does.
func TestASubagentWithNoStepsWhileItsAgentWorks(t *testing.T) {
	for _, tt := range []struct {
		name string
		made func(w *world)
		want string
	}{
		{"no database", func(*world) {}, saysBusy},
		{"an empty one", func(w *world) { w.write(w.path(stepsName(convB)), "") }, saysBusy},
		{"one with no steps", func(w *world) { w.steps(convB) }, saysBusy},
		{"one that can't be read", func(w *world) { w.write(w.path(stepsName(convB)), "some other file, long enough to be read") }, "unknown | " + unknownAgent},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				w.agy(100).holds(convA)
				w.pass(time.Minute)
				prompt := at(w.now, 0, stepPrompt, statusDone)
				w.steps(convA, prompt, at(w.now, 1, stepReply, statusGenerating))
				w.summary(convA, row{status: summaryRunning, busy: true})
				w.summary(convB, row{parent: convA, status: summaryRunning})
				w.exec(summaries, "UPDATE conversation_summaries SET last_modified_time = '0001-01-01 00:00:00+00:00' WHERE conversation_id = ?", convB)
				tt.made(w)
				if got := w.says(); got != tt.want {
					t.Errorf("while its agent works: %q, want %q", got, tt.want)
				}
				w.steps(convA, prompt, at(w.now, 1, stepReply, statusDone, 8, 3))
				w.summary(convA, row{})
				w.pass(10 * time.Second)
				if got, want := w.says(), "unknown | "+unknownAgent; got != want {
					t.Errorf("once its turn is over: %q, want %q", got, want)
				}
			})
		})
	}
}

// What a killed agy left unmarked doesn't hide that the one resumed after it waits
// for you now, though attn can't read when that was. A wait from before that one
// came is still not told as its own.
func TestItsOwnWaitBesideWhatAKilledAgyLeft(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.agy(100).holds(convA)
		w.summary(convA, row{status: summaryRunning, busy: true})
		w.pass(time.Minute)
		before, ago := w.now.Add(-time.Hour), w.now.Add(-5*time.Second)
		prompt := at(ago, 3, stepPrompt, statusDone)
		older := at(before, 2, stepTool, statusWaiting).calls("write_file")
		own := at(w.now, 4, stepTool, statusWaiting).calls("run_command")
		for _, odd := range []written{
			at(before, 1, stepTool, statusPending), at(before, 1, stepTool, statusGenerating), at(before, 1, stepTool, statusWaiting), at(before, 1, stepTool, 13),
			{idx: 1, kind: stepTool, status: statusWaiting, raw: []byte{0xff, 0xff}},
		} {
			for _, tt := range []struct {
				name  string
				steps []written
				want  string
			}{
				{"its own wait", []written{odd, prompt, own}, saysApproval},
				{"its own wait, and one from before it came", []written{odd, older, prompt, own}, saysApproval},
				{"one from before it came", []written{odd, older, prompt}, "unknown | "},
				{"no wait", []written{odd, prompt}, "unknown | "},
			} {
				w.steps(convA, tt.steps...)
				w.restart() // what the last steps said says nothing of these
				if got := w.says(); !strings.HasPrefix(got, tt.want) {
					t.Errorf("%s, beside a step left at %d in %d bytes: %q, want %q", tt.name, odd.status, len(odd.payload()), got, tt.want)
				}
			}
		}
		// One it has begun itself at a status attn doesn't know hides it no more.
		w.steps(convA, prompt, own, at(w.now, 5, stepTool, 13))
		w.restart()
		if got := w.says(); got != saysApproval {
			t.Errorf("beside a step of its own at 13: %q", got)
		}
		// Nor does one with more in it than is read; once, since it fills the disk.
		w.steps(convA, written{idx: 1, kind: stepTool, status: statusWaiting, raw: append(message(2, bytes.Repeat([]byte("x"), maxPayload)), at(before, 1, stepTool, statusWaiting).payload()...)}, prompt, own)
		w.restart()
		if got := w.says(); got != saysApproval {
			t.Errorf("beside a step too large to read: %q", got)
		}
	})
}

// Once it is on the conversation, what the agy itself leaves unfinished counts.
func TestWhatTheAgyThatWentOnDoes(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := w.agy(200).holds(convB)
		w.pass(time.Hour)
		old := at(w.now, 1, stepTool, statusWaiting).calls("write_file")
		w.pass(time.Minute)
		p.holds(convA)
		w.pass(20 * time.Millisecond)
		w.steps(convA, old, at(w.now, 2, stepPrompt, statusDone), at(w.now, 3, stepReply, statusGenerating))
		w.summary(convA, row{status: summaryRunning, busy: true})
		if got := w.says(); got != saysBusy {
			t.Errorf("at work: %q", got)
		}
		w.steps(convA, old, at(w.now, 2, stepPrompt, statusDone), at(w.now, 3, stepReply, statusDone), at(w.now, 4, stepTool, statusWaiting).calls("run_command"))
		if got := w.says(); got != saysApproval {
			t.Errorf("waiting: %q", got)
		}
	})
}

// Where its log doesn't say when an agy came to a conversation, the looks do,
// from the last without it to the first with it: a step from in between can be
// another's, one from after isn't.
func TestAnAgyWhoseLogIsInOtherWords(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := w.agy(100).holds(convB)
		w.steps(convB)
		w.summary(convB, row{})
		w.look()
		before := w.now
		w.pass(5 * time.Second)
		between := w.now
		w.steps(convA, approval(between, false))
		w.summary(convA, row{status: summaryRunning})
		w.pass(5 * time.Second)
		p.reopens(convA)
		w.newLog(p.log, "1.6.4") // one that never named B either
		for i := range 2 {
			if got := w.says(); got != "unknown | "+unknownWhose {
				t.Errorf("look %d: %q", i, got)
			}
			w.pass(time.Second)
		}
		// The same of a turn that broke off between two steps, which agy's list
		// has go on, and of a command left after one that ended.
		w.steps(convA, at(between, 0, stepPrompt, statusDone), at(between, 1, stepTool, statusDone))
		if got := w.says(); got != "unknown | "+unknownWhose {
			t.Errorf("a turn that broke off: %q", got)
		}
		w.steps(convA, at(between, 0, stepPrompt, statusDone), at(between, 1, stepReply, statusDone))
		w.summary(convA, row{busy: true})
		if r := w.look().Runs[0]; said(r) != saysDone || r.ShellLeft {
			t.Errorf("a turn that ended: %q, a command left: %v", said(r), r.ShellLeft)
		}

		w.steps(convA, at(before.Add(-time.Minute), 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusGenerating))
		if r := w.look().Runs[0]; said(r) != saysBusy || !r.ChangedAt.Equal(before) {
			t.Errorf("at work since: %q since %v, want since %v", said(r), r.ChangedAt, before)
		}
		w.steps(convA, approval(w.now, false))
		if got := w.says(); got != saysApproval {
			t.Errorf("a step since: %q", got)
		}
	})
}

// What a log says of a conversation counts only while the agy shows that one:
// it can have left it, and come back to it with no word attn knows.
func TestAConversationComeBackTo(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := w.agy(100).holds(convA)
		w.summary(convA, row{status: summaryRunning})
		w.summary(convB, row{})
		w.steps(convB)
		w.pass(time.Minute)
		p.holds(convB)
		w.look()
		w.pass(time.Minute)
		w.steps(convA, approval(w.now, false)) // another agy's, killed since
		w.pass(time.Minute)
		w.look()
		w.pass(time.Minute)
		p.reopens(convA)
		if got := w.says(); got != "unknown | "+unknownOlder {
			t.Errorf("says %q", got)
		}
	})
}

// A log too long for one look says nothing of when its agy came to a conversation
// until it is read to its end: it can have come to it again since.
func TestALogReadInPart(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := w.agy(100).holds(convA)
		w.summary(convA, row{status: summaryRunning})
		w.write(p.log, strings.Repeat(strings.Repeat("words ", 1<<10)+"\n", maxLogRead/(6<<10)+1))
		w.pass(time.Minute)
		p.holds(convB)
		w.pass(time.Minute)
		w.steps(convA, approval(w.now, false)) // another agy's, killed since
		w.pass(time.Minute)
		p.holds(convA)
		w.pass(time.Minute)
		w.cfg.searchLimit = -1 // one read a look
		w.restart()
		for i, want := range []string{unknownMaybe, unknownOlder, unknownOlder} {
			if got := w.says(); got != "unknown | "+want {
				t.Errorf("look %d: %q", i, got)
			}
		}
	})
}

// A step from just before an agy says it opens the conversation can be its own.
func TestAStepJustBeforeAnAgyCame(t *testing.T) {
	for _, tt := range []struct {
		before time.Duration
		want   string
	}{
		{0, saysApproval},
		{100 * time.Millisecond, "unknown | " + unknownWhose},
		{openSlack + time.Millisecond, "unknown | " + unknownOlder},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			p := w.agy(100)
			w.pass(time.Minute)
			w.steps(convA, approval(w.now.Add(-tt.before), false))
			w.summary(convA, row{status: summaryRunning})
			p.holds(convA)
			if got := w.says(); got != tt.want {
				t.Errorf("%v before: %q, want %q", tt.before, got, tt.want)
			}
		})
	}
}

// An agy that goes from one conversation to another holds no lock for a moment.
// Which other it then has open is known at once, so that nobody takes it for
// their own.
func TestALookBetweenTwoConversations(t *testing.T) {
	for _, tt := range []struct {
		name string
		do   func(p *proc)
		on   string
	}{
		{"it says which", func(p *proc) { p.opens(convA).shows(convA) }, convA},
		{"it has it open", func(p *proc) { p.opens(convA) }, convB},
		{"it says which, with the old one's lock still", func(p *proc) { p.reopens(convB); p.shows(convA) }, convB},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			onTurn(w, approval(w.now.Add(time.Minute), false))
			second := w.agy(200).holds(convB)
			w.steps(convB)
			w.summary(convB, row{})
			wantSaying(t, w, "apart", map[int]string{100: saysApproval, 200: saysDone})
			second.reopens()
			tt.do(second)
			w.steps(convA, approval(w.now, true))
			for _, r := range w.look().Runs {
				if said(r) != saysShared || r.PID == 200 && r.Conversation.SessionID != tt.on {
					t.Errorf("%s: %d says %q on %q", tt.name, r.PID, said(r), r.Conversation.SessionID)
				}
			}
		})
	}
}

// A look at a dead agy's database reads what its WAL holds and leaves it there,
// though no other has the database open: a checkpoint is agy's to make.
func TestAReadOfAKilledAgysDatabase(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.agy(100).holds(convA)
		w.steps(convA, at(w.now, 0, stepPrompt, statusDone), approval(w.now, false))
		w.summary(convA, row{status: summaryRunning})
		path := w.path(stepsName(convA))
		left := map[string][]byte{}
		for _, end := range []string{"", "-wal", "-shm"} {
			b, err := os.ReadFile(path + end)
			if err != nil {
				t.Fatal(err)
			}
			left[path+end] = b
		}
		w.closeDB(convA)
		for file, b := range left {
			if err := os.WriteFile(file, b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if len(left[path+"-wal"]) == 0 {
			t.Fatal("its WAL is empty")
		}
		for range 3 {
			if got := w.says(); got != saysApproval {
				t.Errorf("says %q", got)
			}
		}
		for file, b := range left {
			if got, err := os.ReadFile(file); strings.HasSuffix(file, "-shm") {
				continue // SQLite's index of the WAL, made anew by any reader
			} else if err != nil || !bytes.Equal(got, b) {
				t.Errorf("%s changed: %d bytes, then %d, %v", strings.TrimPrefix(file, path), len(b), len(got), err)
			}
		}
	})
}

// The process table alone says that an agy has ended. A look at its files or
// its program that finds no process, as on Linux at one whose first thread has
// ended, is a look that failed, however often.
func TestAProcessOnlyTheTableFinds(t *testing.T) {
	for _, tt := range []struct {
		name  string
		first bool // it can't be looked at from the first
		comm  string
	}{
		{"known before", false, "agy"},
		{"known before by another name", false, "gravity"},
		{"never looked at", true, "agy"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				p := onTurn(w, at(w.now, 1, stepReply, statusGenerating))
				p.Comm = tt.comm
				want, id := "unknown | "+unknownFiles, ""
				if !tt.first {
					if got := w.says(); got != saysBusy {
						t.Fatalf("at first: %q", got)
					}
					want, id = "unknown | "+unknownFiles+" (last seen at "+w.now.Local().Format(time.TimeOnly)+")", convA
				}
				p.openErr, p.exeErr = platform.ErrNoProcess, platform.ErrNoProcess
				for i := range 50 {
					w.pass(2 * time.Second)
					obs := w.look()
					if len(obs.Runs) != 1 || len(obs.Exits) != 0 {
						t.Fatalf("look %d: %d runs, exits %v", i, len(obs.Runs), obs.Exits)
					}
					r, wants := obs.Runs[0], want
					if i == 0 && !tt.first {
						wants = saysBusy
					}
					if said(r) != wants || r.Conversation.SessionID != id || r.Activity == model.ActivityNeedsYou {
						t.Errorf("look %d: %q on %q, want %q on %q", i, said(r), r.Conversation.SessionID, wants, id)
					}
				}
				key := node.ProcessKey(100, p.Start)
				if tt.comm == "agy" {
					p.Comm = "gravity" // and its name changes
				}
				if obs := w.look(); len(obs.Runs) != 1 || obs.Runs[0].Key != key {
					t.Errorf("under another name: %d runs", len(obs.Runs))
				}
				p.openErr, p.exeErr = nil, nil
				if got := w.says(); got != saysBusy {
					t.Errorf("once it can be looked at: %q", got)
				}
				w.end(100)
				w.look()
				if obs := w.look(); len(obs.Runs) != 0 {
					t.Errorf("gone from the table too: %d runs", len(obs.Runs))
				}
			})
		})
	}
}

// One that has ended and that its parent never collects stays in the process table, with
// nothing left to look at. It has ended all the same, for an attn that saw it run and for
// one that didn't, and isn't found again, whether or not the list of processes has it.
func TestAnAgyNeverCollected(t *testing.T) {
	for _, listed := range []bool{true, false} {
		inWorld(t, func(t *testing.T, w *world) {
			p := onTurn(w, at(w.now, 1, stepReply, statusGenerating))
			if got := w.says(); got != saysBusy {
				t.Fatalf("at first: %q", got)
			}
			p.Dead, p.argv, p.openErr, p.exeErr = true, nil, platform.ErrNoProcess, platform.ErrNoProcess
			if !listed {
				w.a.cfg.Processes = func() ([]platform.Proc, error) { return nil, nil }
				w.cfg.Processes = w.a.cfg.Processes
			}
			for i := range 5 {
				if obs := w.look(); len(obs.Runs)+obs.Ignored+obs.Skipped != 0 {
					t.Errorf("listed %v, look %d: %d runs, %d ignored, %d skipped", listed, i, len(obs.Runs), obs.Ignored, obs.Skipped)
				}
			}
			w.restart()
			if obs := w.look(); len(obs.Runs)+obs.Ignored+obs.Skipped != 0 {
				t.Errorf("listed %v, by another attn: %d runs, %d ignored, %d skipped", listed, len(obs.Runs), obs.Ignored, obs.Skipped)
			}
		})
	}
}

// A look that misses the lock can miss more: what the one before it saw open
// counts still.
func TestALookThatMissesASubagentsDatabase(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := onTurn(w, at(w.now, 1, stepReply, statusDone)).opens(convB)
		w.steps(convB, at(w.now, 1, stepTool, statusWaiting).calls("run_command"))
		w.summary(convB, row{parent: convA})
		w.summary(convA, row{})
		for i, want := range []string{saysApproval, saysApproval, saysUnheld} {
			if got := w.says(); got != want {
				t.Errorf("look %d: %q, want %q", i, got, want)
			}
			p.reopens()
		}
	})
}

// A step's payload is read whole, a whole file's text among the arguments that
// come before its history. Past what is read, the step is of no known shape.
func TestLargePayloads(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w)
		large := func(n int) written {
			s := approval(w.now, false)
			s.raw = append(message(2, bytes.Repeat([]byte("x"), n)), s.payload()...)
			return s
		}
		for _, tt := range []struct {
			name string
			size int
			want string
		}{
			{"a page", 4 << 10, saysApproval},
			{"a whole file", 1 << 20, saysApproval},
			{"more than is read", maxPayload, "unknown | " + unknownShape},
		} {
			w.steps(convA, at(w.now, 0, stepPrompt, statusDone), large(tt.size))
			if got := w.says(); got != tt.want {
				t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
			}
		}
	})
}

// What keeps failing is told of once, not at every look, and once more when it
// works again. Neither names a conversation.
func TestWhatKeepsFailingIsLoggedOnce(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		w.look()
		count := func(level string) int { return strings.Count(w.log.String(), "level="+level) }
		looks := func(n int) {
			for range n {
				w.look()
			}
		}
		p.openErr = errors.New("no such luck")
		looks(1)
		if n := count("WARN"); n != 0 {
			t.Errorf("one failure alone logged %d times", n)
		}
		looks(20)
		if n := count("WARN"); n != 1 || !strings.Contains(w.log.String(), "no such luck") || !strings.Contains(w.log.String(), "pid=100") {
			t.Errorf("logged %d times, want once and why:\n%s", n, w.log.String())
		}
		p.openErr = errors.New("another reason")
		looks(20)
		p.openErr = errors.New("no such luck")
		looks(20)
		if n := count("WARN"); n != 2 {
			t.Errorf("two causes in turn logged %d times:\n%s", n, w.log.String())
		}
		p.openErr = nil
		looks(worksAgain - 1)
		if n := count("INFO"); n != 0 {
			t.Errorf("that it works again, %d times too soon:\n%s", n, w.log.String())
		}
		looks(20)
		if n := count("INFO"); n != 1 {
			t.Errorf("that it works again, %d times:\n%s", n, w.log.String())
		}
		p.openErr = errors.New("a third reason")
		looks(1)
		p.openErr = nil
		looks(1)
		if n, again := count("WARN"), count("INFO"); n != 2 || again != 1 {
			t.Errorf("a failure alone since: logged %d and %d times more", n-2, again-1)
		}
		w.lockDB(convA)
		w.lockDB(summaries)
		looks(20)
		if n := count("WARN"); n != 4 {
			t.Errorf("the databases, %d times:\n%s", n-2, w.log.String())
		}
		w.a.cfg.Bin, w.a.cfg.LookPath = "", func(string) (string, error) {
			return "", &fs.PathError{Op: "stat", Path: w.path(convA), Err: errors.New("no such luck")}
		}
		looks(20)
		if n := count("WARN"); n != 5 {
			t.Errorf("the PATH, %d times:\n%s", n-4, w.log.String())
		}
		w.a.cfg.LookPath = func(string) (string, error) { return "", exec.ErrNotFound }
		looks(worksAgain)
		if n, again := count("WARN"), count("INFO"); n != 5 || again != 2 {
			t.Errorf("no agy on PATH: logged %d and %d times more", n-5, again-2)
		}
		if log := w.log.String(); strings.Contains(log, convA) || strings.Contains(log, w.home) {
			t.Errorf("the log names the conversation:\n%s", log)
		}
	})
}
