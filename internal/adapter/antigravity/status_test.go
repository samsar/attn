package antigravity

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// What an agy is doing, by its conversation's steps and agy's summary of it.
// The process began a minute ago, and its turn ten seconds ago.
func TestWhatStepsSay(t *testing.T) {
	const (
		interrupted = "needs_you | turn_done | turn done · interrupted"
		failed      = "needs_you | error | error"
	)
	inWorld(t, func(t *testing.T, w *world) {
		w.agy(100).holds(convA)
		w.pass(time.Minute)
		began := w.now.Add(-10 * time.Second)
		now, ago, before := w.now, w.now.Add(-5*time.Second), w.now.Add(-time.Hour)
		prompt := at(began, 0, stepPrompt, statusDone)
		for _, tt := range []struct {
			name    string
			steps   []written
			summary string // its status there; none for no row
			want    string
			since   time.Time
		}{
			{"a prompt just sent", []written{at(now, 0, stepPrompt, statusDone)}, summaryIdle, saysBusy, now},
			{"a reply being written", []written{prompt, at(now, 1, stepReply, statusGenerating)}, summaryRunning, saysBusy, began},
			{"a tool running, whatever the summaries say", []written{prompt, at(ago, 1, stepTool, statusRunning, 1, 2)}, summaryIdle, saysBusy, began},
			{"a tool about to run", []written{prompt, at(now, 1, stepTool, statusPending)}, summaryRunning, saysBusy, began},
			{"between a tool and the next reply", []written{prompt, at(now, 1, stepTool, statusDone, 1, 2, 3)}, summaryRunning, saysBusy, began},
			{"the same, the summaries behind", []written{prompt, at(now, 1, stepTool, statusDone, 1, 2, 3)}, summaryIdle, saysBusy, began},
			{"the same, a second on", []written{prompt, at(now.Add(-time.Second), 1, stepTool, statusDone, 1, 2, 3)}, summaryIdle, saysBusy, began},
			{"a slow model after a tool", []written{prompt, at(ago, 1, stepTool, statusDone, 1, 2, 3)}, summaryRunning, saysBusy, began},
			{"a turn that ended after a tool", []written{prompt, at(ago, 1, stepTool, statusDone, 1, 2, 3)}, summaryIdle, saysDone, time.Time{}},
			{"a turn begun before this process", []written{at(before, 0, stepPrompt, statusDone), at(ago, 1, stepReply, statusGenerating)}, summaryRunning, saysBusy, w.now.Add(-time.Minute)},
			{"a turn a subagent's report began", []written{prompt, at(ago, 1, stepReply, statusDone), at(now, 2, stepSystem, statusDone)}, summaryIdle, saysBusy, now},

			{"an approval", []written{prompt, at(now, 1, stepTool, statusWaiting, 1, 2, 9).calls("write_file")}, summaryRunning, "needs_you | approval | approve write_file", now},
			{"a question", []written{prompt, at(ago, 1, stepTool, statusWaiting, 1, 2, 9).calls(toolQuestion)}, summaryIdle, saysQuestion, ago},
			{"a tool without a name", []written{prompt, at(now, 1, stepTool, statusWaiting)}, summaryRunning, "needs_you | dialog | waiting for you", now},
			{"two approvals at once, the first asked first", []written{prompt, at(ago, 1, stepTool, statusWaiting).calls("run_command"), at(now, 2, stepTool, statusWaiting).calls("write_file")}, summaryRunning, saysApproval, ago},
			{"an approval beside a running tool", []written{prompt, at(ago, 1, stepTool, statusWaiting).calls("run_command"), at(now, 2, stepTool, statusRunning)}, summaryRunning, saysApproval, ago},

			{"a finished turn", []written{prompt, at(now, 1, stepReply, statusDone, 8, 3)}, summaryIdle, saysDone, now},
			{"a finished reply, a tool to come or agy's list behind", []written{prompt, at(now, 1, stepReply, statusDone, 8, 3)}, summaryRunning, saysBusy, began},
			{"the same, long since", []written{prompt, at(ago, 1, stepReply, statusDone, 8, 3)}, summaryIdle, saysDone, ago},
			{"a reply agy goes on after", []written{prompt, at(ago, 1, stepReply, statusDone, 8, 3)}, summaryRunning, saysBusy, began},
			{"a No, or Esc", []written{prompt, at(now, 1, stepTool, statusCanceled, 1, 2, 9, 2, 6)}, summaryRunning, interrupted, now},
			{"Esc in a reply", []written{prompt, at(ago, 1, stepReply, statusCanceled, 8, 6)}, summaryIdle, interrupted, ago},
			{"the same, agy's list behind", []written{prompt, at(now, 1, stepReply, statusCanceled, 8, 6)}, summaryRunning, interrupted, now},
			{"the same, and agy goes on", []written{prompt, at(ago, 1, stepReply, statusCanceled, 8, 6)}, summaryRunning, saysBusy, began},
			{"an interrupted step", []written{prompt, at(ago, 1, stepReply, statusInterrupted)}, summaryIdle, interrupted, ago},
			{"a model that failed for good", []written{prompt, final(at(now, 1, stepError, statusDone))}, summaryRunning, failed, now},
			{"a model that failed, tried again", []written{prompt, at(ago, 1, stepError, statusDone)}, summaryRunning, saysBusy, began},
			{"a model that failed once, and no more came", []written{prompt, at(ago, 1, stepError, statusDone)}, summaryIdle, failed, time.Time{}},
			{"a reply that was blocked", []written{prompt, blocked(now, 1)}, summaryRunning, saysBusy, began},
			{"the same, the summaries at idle at once", []written{prompt, blocked(now, 1)}, summaryIdle, saysBusy, began},
			{"the same, a slow second try", []written{prompt, blocked(ago, 1)}, summaryRunning, saysBusy, began},
			{"the same, and no more came", []written{prompt, blocked(ago, 1)}, summaryIdle, failed, time.Time{}},
			{"the same, after a tool", []written{prompt, at(ago, 1, stepTool, statusDone, 1, 2, 3), blocked(now, 2)}, summaryRunning, saysBusy, began},
			{"a blocked reply and its error step", []written{prompt, blocked(now, 1), at(now, 2, stepError, statusDone)}, summaryRunning, saysBusy, began},
			{"the same, the summaries at idle at once", []written{prompt, blocked(now, 1), at(now, 2, stepError, statusDone)}, summaryIdle, saysBusy, began},
			{"the same, the reply's own status to come", []written{prompt, at(now, 1, stepReply, statusGenerating), at(now, 2, stepError, statusDone)}, summaryRunning, saysBusy, began},
			{"the same, and no more came", []written{prompt, blocked(ago, 1), at(ago, 2, stepError, statusDone)}, summaryIdle, failed, time.Time{}},
			{"the same, for good", []written{prompt, blocked(now, 1), final(at(now, 2, stepError, statusDone))}, summaryRunning, failed, now},
			{"a blocked reply, tried again", []written{prompt, blocked(ago, 1), at(ago, 2, stepError, statusDone), at(now, 3, stepReply, statusGenerating)}, summaryRunning, saysBusy, began},
			{"the same, blocked again", []written{prompt, blocked(ago, 1), at(ago, 2, stepError, statusDone), blocked(now, 3)}, summaryRunning, saysBusy, began},
			{"the same, answered", []written{prompt, blocked(ago, 1), at(ago, 2, stepError, statusDone), at(now, 3, stepReply, statusDone)}, summaryIdle, saysDone, now},
			{"a blocked reply, and a prompt you had typed", []written{prompt, blocked(ago, 1), at(now, 2, stepPrompt, statusDone)}, summaryIdle, saysBusy, now},
			{"an error past, and a turn since", []written{final(at(ago, 0, stepError, statusDone)), at(now, 1, stepPrompt, statusDone)}, summaryIdle, saysBusy, now},

			{"a killed agy's approval, resumed", []written{at(before, 0, stepPrompt, statusDone), at(before, 1, stepTool, statusWaiting).calls("run_command")}, summaryRunning, "unknown | " + unknownOlder, time.Time{}},
			{"the same, canceled as it was resumed", []written{at(before, 0, stepPrompt, statusDone), at(before, 1, stepTool, statusCanceled, 1, 2, 9)}, summaryIdle, interrupted, before},
			{"a killed agy's approval, and a turn since", []written{at(before, 0, stepTool, statusWaiting).calls("run_command"), at(ago, 1, stepPrompt, statusDone), at(now, 2, stepReply, statusDone)}, summaryIdle, saysDone, now},
			{"a finished conversation, resumed", []written{at(before, 0, stepPrompt, statusDone), at(before, 1, stepReply, statusDone)}, summaryIdle, saysDone, before},
			{"one that ended on a blocked reply, resumed", []written{at(before, 0, stepPrompt, statusDone), blocked(before, 1)}, summaryIdle, failed, before},
			{"one that died between two steps, resumed", []written{at(before, 0, stepPrompt, statusDone), at(before, 1, stepTool, statusDone)}, summaryRunning, interrupted, before},

			{"an approval another agy marked canceled", []written{prompt, at(ago, 1, stepTool, statusCanceled, 1, 2, 9).calls("run_command")}, summaryIdle, "unknown | " + unknownLeft, time.Time{}},
			{"two of them", []written{prompt, at(ago, 1, stepTool, statusCanceled, 1, 2, 9).calls("run_command"), at(now, 2, stepTool, statusCanceled, 1, 2, 9).calls("write_file")}, summaryIdle, "unknown | " + unknownLeft, time.Time{}},
			{"a running tool another agy marked canceled", []written{prompt, at(ago, 1, stepTool, statusCanceled, 1, 2).calls("run_command")}, summaryIdle, "unknown | " + unknownLeft, time.Time{}},
			{"a step marked canceled, and its turn's reply since", []written{prompt, at(ago, 1, stepTool, statusCanceled, 1, 2), at(now, 2, stepReply, statusDone)}, summaryIdle, "unknown | " + unknownLeft, time.Time{}},
			{"a step marked canceled, and a later turn", []written{prompt, at(ago, 1, stepTool, statusCanceled, 1, 2), at(ago, 2, stepPrompt, statusDone), at(now, 3, stepReply, statusDone)}, summaryIdle, "unknown | " + unknownLeft, time.Time{}},
			{"a canceled step with no history", []written{prompt, {idx: 1, kind: stepTool, status: statusCanceled, at: ago}}, summaryIdle, "unknown | " + unknownMarked, time.Time{}},

			{"a status attn doesn't know", []written{prompt, at(now, 1, stepTool, 42)}, summaryRunning, "unknown | " + mayWait + "a step with status 42, which attn doesn't know", time.Time{}},
			{"one it can name but has never seen", []written{prompt, at(now, 1, stepTool, 4)}, summaryRunning, "unknown | " + mayWait + "a step with status 4, which attn doesn't know", time.Time{}},
			{"a payload attn can't read", []written{prompt, {idx: 1, kind: stepTool, status: statusWaiting, raw: []byte{0xff, 0xff}}}, summaryRunning, "unknown | " + unknownShape, time.Time{}},
			{"the same of its last step, done", []written{prompt, {idx: 1, kind: stepReply, status: statusDone, raw: []byte{0xff, 0xff}}}, summaryIdle, "unknown | " + unknownShape, time.Time{}},
			{"a payload of a type attn doesn't know, in another's place", []written{prompt, {idx: 1, kind: stepTool, status: statusWaiting, raw: at(now, 1, 23, statusWaiting).payload()}}, summaryRunning, "unknown | " + unknownShape, time.Time{}},
			{"an approval in a prompt's place", []written{prompt, {idx: 1, kind: stepPrompt, status: statusWaiting, raw: at(now, 1, stepTool, statusWaiting).calls("run_command").payload()}}, summaryRunning, saysApproval, now},
			{"a prompt in a reply's place", []written{at(before, 0, stepReply, statusDone), {idx: 1, kind: stepReply, status: statusDone, raw: at(now, 1, stepPrompt, statusDone).payload()}}, summaryRunning, saysBusy, now},
			{"a word in the summaries attn doesn't know", []written{prompt, at(ago, 1, stepReply, statusDone)}, "CASCADE_RUN_STATUS_PAUSED", "unknown | " + unknownWord, time.Time{}},
			{"a conversation missing in the summaries", []written{prompt, at(ago, 1, stepReply, statusDone)}, "", "unknown | " + unknownUnlisted, time.Time{}},
			{"the same, just begun", []written{prompt, at(now, 1, stepReply, statusGenerating)}, "", saysBusy, began},
			{"an approval, and a word attn doesn't know", []written{prompt, at(ago, 1, stepTool, statusWaiting).calls("run_command")}, "CASCADE_RUN_STATUS_PAUSED", saysApproval, ago},
			{"an approval, the conversation missing", []written{prompt, at(ago, 1, stepTool, statusWaiting).calls("run_command")}, "", saysApproval, ago},
		} {
			w.steps(convA, tt.steps...)
			w.exec(summaries, "DELETE FROM conversation_summaries")
			if tt.summary != "" {
				w.summary(convA, row{status: tt.summary})
			}
			w.restart() // what the last conversation said of its steps says nothing of these
			r := w.look().Runs[0]
			if got := said(r); got != tt.want || !r.ChangedAt.Equal(tt.since) {
				t.Errorf("%s: %q since %v, want %q since %v", tt.name, got, r.ChangedAt.Sub(w.now), tt.want, tt.since.Sub(w.now))
			}
		}
	})
}

// An unknown that doesn't say that the agent, or a subagent of its, may be waiting for
// you hides no wait. So each text that begins one is here: a new one has to be one of
// those that say so, or be shown to hide none.
func TestAnUnknownSaysWhatItCanHide(t *testing.T) {
	begins := map[string]bool{mayWait: false, subagentMayWait: false, unknownWord: false}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(parsed, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			text, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatal(err)
			}
			if _, known := begins[text]; known {
				begins[text] = true
			} else if strings.HasPrefix(text, "unknown") {
				t.Errorf("%s: %q begins an unknown of its own", file, text)
			}
			return true
		})
	}
	for text, found := range begins {
		if !found {
			t.Errorf("nothing says %q", text)
		}
	}
}

func final(s written) written {
	s.final = true
	return s
}

// blocked is a reply that the model's filter blocked at t.
func blocked(t time.Time, idx int) written { return at(t, idx, stepReply, statusError, 8, 7) }

// A failed reply that nothing follows is agy's to try again for a time, by its own
// clock, whenever attn began to look. Past that attn can't tell, unless agy says that
// the turn is over. The next try begins anew, and goes on for as long as it takes.
func TestAFailedReplyThatNothingFollows(t *testing.T) {
	const failed = "needs_you | error | error"
	for name, rows := range map[string]int{"the reply": 2, "its error step": 3} {
		for _, restarted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, attn started again %t", name, restarted), func(t *testing.T) {
				inWorld(t, func(t *testing.T, w *world) {
					w.agy(100).holds(convA)
					w.pass(time.Minute)
					all := []written{at(w.now, 0, stepPrompt, statusDone), blocked(w.now, 1), at(w.now, 2, stepError, statusDone)}
					w.steps(convA, all[:rows]...)
					want := func(when, summary, want string) {
						t.Helper()
						if restarted {
							w.restart()
						}
						w.summary(convA, row{status: summary})
						if got := said(w.look().Runs[0]); got != want {
							t.Errorf("%s: %q, want %q", when, got, want)
						}
					}
					want("at once", summaryRunning, saysBusy)
					w.pass(retryLag - time.Second)
					want("while a try may be about to begin", summaryRunning, saysBusy)
					w.pass(time.Second)
					want("past that", summaryRunning, "unknown | "+unknownRetry)
					want("once the summaries are at idle", summaryIdle, failed)

					again := at(w.now, 3, stepReply, statusGenerating)
					w.steps(convA, append(all, again)...)
					w.pass(10 * retryLag)
					want("a next try that takes long", summaryRunning, saysBusy)
					w.steps(convA, append(all, blocked(w.now, 3))...)
					want("one that fails too", summaryRunning, saysBusy)
				})
			})
		}
	}
}

// A step from before the clock was set back is dated ahead of now for as long as it was set
// back by. What the agent did stays as it was meanwhile, and a failed reply doesn't read as
// if agy were about to try again.
func TestAStepFromBeforeTheClockWasSetBack(t *testing.T) {
	const failed, given = "needs_you | error | error", "unknown | " + unknownRetry
	tool := func(at time.Time, idx int) written {
		return written{idx: idx, kind: stepTool, status: statusDone, hist: []int{1, 2, 3}, at: at}
	}
	for _, tt := range []struct {
		name         string
		last         func(at time.Time, idx int) written
		list         string
		ago, back    time.Duration
		before, want string
	}{
		{"a reply that failed", blocked, summaryRunning, 0, 10 * time.Minute, saysBusy, given},
		{"the same, given up", blocked, summaryRunning, retryLag + time.Second, 10 * time.Minute, given, given},
		{"the same, and agy's list is at idle", blocked, summaryIdle, 5 * time.Second, 10 * time.Minute, failed, failed},
		{"a turn that ended after a tool", tool, summaryIdle, 5 * time.Second, 10 * time.Minute, saysDone, saysDone},
		{"a slow model after a tool", tool, summaryRunning, 5 * time.Second, 10 * time.Minute, saysBusy, saysBusy},
		{"a clock put right by a second", tool, summaryIdle, 0, time.Second, saysBusy, saysBusy},
		{"the same after a reply that failed", blocked, summaryRunning, 0, time.Second, saysBusy, saysBusy},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				w.agy(100).holds(convA)
				w.pass(time.Hour)
				w.steps(convA, at(w.now, 0, stepPrompt, statusDone), tt.last(w.now, 1))
				w.summary(convA, row{status: tt.list})
				w.pass(tt.ago)
				if got := w.says(); got != tt.before {
					t.Errorf("before it: %q, want %q", got, tt.before)
				}
				w.setBack(tt.back)
				for range 3 {
					if got := w.says(); got != tt.want {
						t.Errorf("%v after it was set back: %q, want %q", w.real().Sub(begins)-time.Hour-tt.ago, got, tt.want)
					}
					w.pass(500 * time.Millisecond)
				}
				w.steps(convA, at(w.now, 2, stepPrompt, statusDone), at(w.now, 3, stepReply, statusGenerating))
				w.summary(convA, row{status: summaryRunning})
				if got := w.says(); got != saysBusy {
					t.Errorf("with a turn since: %q, want %q", got, saysBusy)
				}
			})
		})
	}
}

// The payloads agy 1.6.3 and 1.6.4 wrote, their words and ids replaced.
func TestPayloadsOfAgys(t *testing.T) {
	for _, tt := range []struct {
		file         string
		kind, status int
		want         step
		marked       bool
	}{
		{"waiting-command", stepTool, statusWaiting, step{tool: "run_command", said: statusWaiting}, false},
		{"waiting-edit", stepTool, statusWaiting, step{tool: "write_file", said: statusWaiting}, false},
		{"waiting-mcp", stepTool, statusWaiting, step{tool: "call_mcp_tool", said: statusWaiting}, false},
		{"waiting-question", stepTool, statusWaiting, step{tool: toolQuestion, said: statusWaiting}, false},
		{"marked", stepTool, statusCanceled, step{tool: "run_command", said: statusWaiting}, true},
		{"marked-running", stepTool, statusCanceled, step{tool: "run_command", said: statusRunning}, true},
		{"canceled", stepTool, statusCanceled, step{tool: "run_command", said: statusCanceled}, false},
		{"tool-done", stepTool, statusDone, step{tool: "run_command", said: statusDone}, false},
		{"prompt", stepPrompt, statusDone, step{said: statusDone}, false},
		{"reply", stepReply, statusDone, step{said: statusDone}, false},
		{"agent-report", stepSystem, statusDone, step{said: statusDone}, false},
		{"error-retry", stepError, statusDone, step{said: statusDone}, false},
		{"error-final", stepError, statusDone, step{said: statusDone, final: true}, false},
		{"1.6.3/waiting-command", stepTool, statusWaiting, step{tool: "run_command", said: statusWaiting}, false},
		{"1.6.3/marked", stepTool, statusCanceled, step{tool: "run_command", said: statusWaiting}, true},
		{"1.6.3/waiting-command-subagent", stepTool, statusWaiting, step{tool: "run_command", said: statusWaiting}, false},
		{"1.6.3/gave-up-subagent", stepTool, statusError, step{tool: "run_command", said: statusError}, false},
	} {
		version, file, ok := strings.Cut(tt.file, "/")
		if !ok {
			version, file = "1.6.4", tt.file
		}
		payload, err := os.ReadFile(filepath.Join("testdata", "steps-"+version, file+".bin"))
		if err != nil {
			t.Fatal(err)
		}
		got := step{kind: tt.kind, status: tt.status}
		got.readPayload(payload)
		if day := got.at.UTC().Format(time.DateOnly); day != "2026-12-24" {
			t.Errorf("%s: at %s", tt.file, got.at)
		}
		if slices.ContainsFunc(got.waited, got.at.Equal) != got.waits() {
			t.Errorf("%s: at %s, having waited since %v", tt.file, got.at, got.waited)
		}
		tt.want.kind, tt.want.status, tt.want.at, tt.want.waited = tt.kind, tt.status, got.at, got.waited
		if !reflect.DeepEqual(got, tt.want) || got.marked() != tt.marked {
			t.Errorf("%s: %+v, marked: %v; want %+v", tt.file, got, got.marked(), tt.want)
		}
		// Cut anywhere, it says less, never something else.
		for n := range payload {
			cut := step{kind: tt.kind, status: tt.status}
			cut.readPayload(payload[:n])
			if cut.tool != "" && cut.tool != got.tool {
				t.Errorf("%s cut at %d: tool %q", tt.file, n, cut.tool)
			}
		}
	}
}

// The id of what waits is the same at each look and after a restart of attn, and
// another for another step and another conversation. attn keeps it in its events, so
// it tells nothing of either.
func TestWhatARequestsIDTells(t *testing.T) {
	const conv = "7c1e94b2-5d3f-4a86-9b07-e2f8a6c4d135"
	shape := regexp.MustCompile(`^r-[0-9a-f]{1,12}$`)
	inWorld(t, func(t *testing.T, w *world) {
		p := w.agy(100)
		pending := func() string { return w.look().Runs[0].Pending.ID }
		whose := map[string]string{}
		for _, id := range []string{conv, convB} {
			p.holds(id)
			w.summary(id, row{status: summaryRunning, busy: true})
			for _, idx := range []int{1, 7} {
				w.pass(time.Minute)
				waits := approval(w.now, false)
				waits.idx = idx
				w.steps(id, at(w.now, 0, stepPrompt, statusDone), waits)
				got, what := pending(), fmt.Sprintf("step %d of %s", idx, id)
				if !shape.MatchString(got) {
					t.Errorf("%s: %q, want r- and 12 hex digits at most", what, got)
				}
				for hex := strings.ReplaceAll(id, "-", ""); len(hex) >= 4; hex = hex[1:] {
					if strings.Contains(got, hex[:4]) {
						t.Errorf("%s: %q holds %q of its conversation's id", what, got, hex[:4])
					}
				}
				if other, ok := whose[got]; ok {
					t.Errorf("%s has the id of %s, %q", what, other, got)
				}
				whose[got] = what
				if again := pending(); again != got {
					t.Errorf("%s: %q at the next look, was %q", what, again, got)
				}
				w.restart()
				if again := pending(); again != got {
					t.Errorf("%s: %q after a restart, was %q", what, again, got)
				}
			}
		}
	})
}

// Of a history cut short, the last whole entry counts.
func TestAHistoryCutShort(t *testing.T) {
	first, last := time.Unix(1_798_070_400, 0), time.Unix(1_798_070_460, 500)
	payload := append(number(fieldKind, stepTool), message(fieldMetadata, message(metaHistory,
		message(historyItem, stampField(itemAt, first), number(itemStatus, statusRunning)),
		message(historyItem, stampField(itemAt, last), number(itemStatus, statusWaiting))))...)
	s := step{kind: stepTool, status: statusWaiting}
	if s.readPayload(payload); s.said != statusWaiting || !s.at.Equal(last) {
		t.Errorf("whole: %+v", s)
	}
	s = step{kind: stepTool, status: statusWaiting}
	if s.readPayload(payload[:len(payload)-1]); s.said != statusRunning || !s.at.Equal(first) {
		t.Errorf("cut: %+v", s)
	}
}

func FuzzReadPayload(f *testing.F) {
	files, err := filepath.Glob(filepath.Join("testdata", "steps-*", "*.bin"))
	if err != nil || len(files) == 0 {
		f.Fatal("no payloads to start from", err)
	}
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		s := step{kind: stepTool, status: statusWaiting}
		s.readPayload(b)
		if !slices.Contains(stepTypes, s.kind) || s.status != statusWaiting || len([]rune(s.tool)) > maxToolRunes {
			t.Errorf("%+v", s)
		}
	})
}
