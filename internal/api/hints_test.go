package api

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// Each hosted run says how many other agents need you, an adopted one
// included, as the board counts them: told at once, then at each change only
// the runs whose words changed, and nothing when none did. A run the node no
// longer lists says nothing. The node rejecting them is logged once however
// often it fails, and every run is told again at the next change; once it
// accepts them the log says so.
func TestRunHints(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, runs := hostingFixture(t, sqlitetest.Open(t), "pid:1:1", "pid:2:2", "pid:3:3")
		r1, r2, r3 := runs["pid:1:1"], runs["pid:2:2"], runs["pid:3:3"]
		adopted := testRun("pid:9:9", model.ActivityNeedsYou, model.BecauseApproval)
		adopted.Conversation.SessionID = "00000000-0000-4000-8000-000000000009"
		f.node.set(r1, r2, r3, adopted)
		f.srv.Sync()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.srv.RunHints(ctx)
		}()
		told := func(want ...map[string]string) {
			t.Helper()
			synctest.Wait()
			got := f.node.hints()
			if len(got) != len(want) {
				t.Fatalf("told %d times: %v, want %v", len(got), got, want)
			}
			for i := range want {
				if !maps.Equal(got[i], want[i]) {
					t.Errorf("told %v, want %v", got[i], want[i])
				}
			}
		}
		three := map[string]string{r1.RunID: "◆ 3 others need you", r2.RunID: "◆ 3 others need you", r3.RunID: "◆ 3 others need you"}
		told(three)

		f.srv.Notify() // a change of the keys: nothing to tell
		told(three)

		working := r1
		working.Activity, working.Because = model.ActivityRunning, ""
		f.node.set(working, r2, r3, adopted)
		f.srv.Sync()
		two := map[string]string{r2.RunID: "◆ 2 others need you", r3.RunID: "◆ 2 others need you"}
		told(three, two)

		f.node.mu.Lock()
		f.node.hintErr = errors.New("exit status 1: can't find session: r-…")
		f.node.mu.Unlock()
		working2 := adopted
		working2.Activity, working2.Because = model.ActivityRunning, ""
		f.node.set(working, r2, r3, working2)
		f.srv.Sync()
		one := map[string]string{r1.RunID: "◆ 2 others need you", r2.RunID: "◆ 1 other needs you", r3.RunID: "◆ 1 other needs you"}
		told(three, two, one)
		f.srv.Notify()
		told(three, two, one, one)
		if n := strings.Count(f.log.String(), "can't say in attn's tmux what needs you"); n != 1 {
			t.Errorf("the failure logged %d times, want once:\n%s", n, f.log)
		}

		f.node.mu.Lock()
		f.node.hintErr = nil
		f.node.mu.Unlock()
		f.node.set(working, r2, working2) // r3's run has gone
		f.srv.Sync()
		told(three, two, one, one, map[string]string{r1.RunID: "◆ 1 other needs you", r2.RunID: ""})
		if !strings.Contains(f.log.String(), "can say in attn's tmux what needs you again") {
			t.Errorf("the log doesn't say it can again:\n%s", f.log)
		}
		cancel()
		<-done
	})
}

// A change the node rejected is retried with no change since: after
// hintRetry, then doubling up to maxHintRetry while it fails; once it
// accepts, nothing more until a change.
func TestRunHintsRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, runs := hostingFixture(t, sqlitetest.Open(t), "pid:1:1", "pid:2:2")
		r1, r2 := runs["pid:1:1"], runs["pid:2:2"]
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.srv.RunHints(ctx)
		}()
		told := func(after time.Duration, want int) {
			t.Helper()
			time.Sleep(after)
			synctest.Wait()
			if got := len(f.node.hints()); got != want {
				t.Fatalf("%s on: told %d times, want %d", after, got, want)
			}
		}
		failing := func(err error) {
			f.node.mu.Lock()
			f.node.hintErr = err
			f.node.mu.Unlock()
		}
		told(0, 1)

		failing(errors.New("tmux didn't answer"))
		working := r1
		working.Activity, working.Because = model.ActivityRunning, ""
		f.node.set(working, r2)
		f.srv.Sync()
		told(0, 2)
		told(hintRetry-time.Nanosecond, 2)
		told(time.Nanosecond, 3)
		told(2*hintRetry, 4)
		told(4*hintRetry, 5)
		told(maxHintRetry, 6)
		told(maxHintRetry, 7)
		failing(nil)
		told(maxHintRetry, 8)
		told(time.Hour, 8)
		if got := f.node.hints(); !maps.Equal(got[7], map[string]string{r1.RunID: "◆ 1 other needs you", r2.RunID: ""}) {
			t.Errorf("told at last %v, want every run", got[7])
		}
		cancel()
		<-done
	})
}

// config.yaml's status_line is told at once, then each time it changes (as
// the keys' change publishes it), and at no other time: a change of another
// setting or of the agents tells nothing. The node rejecting it is logged
// once and it is retried after hintRetry, doubling, until accepted, which
// the log says; then nothing until it changes. Its view is told with it, and
// a view change tells both again.
func TestRunHintsTellsTheStatusLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, runs := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.srv.RunHints(ctx)
		}()
		told := func(after time.Duration, want ...model.StatusLine) {
			t.Helper()
			time.Sleep(after)
			synctest.Wait()
			if got := f.node.toldLines(); !slices.Equal(got, want) {
				t.Fatalf("%s on: told %q, want %q", after, got, want)
			}
		}
		change := func(c model.KeyChange) {
			t.Helper()
			if _, err := f.srv.opts.Keys.Change(c); err != nil {
				t.Fatal(err)
			}
			f.srv.Notify()
		}
		on, board, off := model.StatusLineOn, model.StatusLineBoard, model.StatusLineOff
		told(0, on)

		change(model.KeyChange{StatusLine: board})
		told(0, on, board)
		change(model.KeyChange{Theme: model.ThemeDark})
		working := runs["pid:1:1"]
		working.Activity, working.Because = model.ActivityRunning, ""
		f.node.set(working)
		f.srv.Sync()
		told(time.Hour, on, board)

		f.node.mu.Lock()
		f.node.linesErr = errors.New("exit status 1: can't find session: r-…")
		f.node.mu.Unlock()
		change(model.KeyChange{StatusLine: off})
		told(0, on, board, off)
		told(hintRetry, on, board, off, off)
		told(2*hintRetry, on, board, off, off, off)
		if n := strings.Count(f.log.String(), "can't set the status lines in attn's tmux"); n != 1 {
			t.Errorf("the failure logged %d times, want once:\n%s", n, f.log)
		}
		f.node.mu.Lock()
		f.node.linesErr = nil
		f.node.mu.Unlock()
		told(4*hintRetry, on, board, off, off, off, off)
		told(time.Hour, on, board, off, off, off, off)
		if !strings.Contains(f.log.String(), "can set the status lines in attn's tmux again") {
			t.Errorf("the log doesn't say it can again:\n%s", f.log)
		}

		change(model.KeyChange{View: model.ViewFull})
		told(0, on, board, off, off, off, off, off)
		zen, full := model.ViewZen, model.ViewFull
		if got, want := f.node.toldViews(), []model.View{zen, zen, zen, zen, zen, zen, full}; !slices.Equal(got, want) {
			t.Errorf("told the views %q, want %q", got, want)
		}
		change(model.KeyChange{View: model.ViewFull})
		told(time.Hour, on, board, off, off, off, off, off)
		cancel()
		<-done
	})
}

// The count is the board's, including whether a run's own agent is in it: a
// job under the agent that started it, which the board leaves out, counts
// every agent the board does.
func TestHintsCountAsTheBoardDoes(t *testing.T) {
	f, runs := hostingFixture(t, sqlitetest.Open(t), "pid:1:1", "pid:2:2", "pid:3:3")
	r1, r2, job := runs["pid:1:1"], runs["pid:2:2"], runs["pid:3:3"]
	job.StartedBy = r1.Key
	f.node.set(r1, r2, job)
	f.srv.Sync()
	if n := f.srv.opts.State.Board("").Counts.NeedsYou; n != 2 {
		t.Fatalf("the board counts %d needing you, want the job under its parent left out", n)
	}
	want := map[string]string{r1.RunID: "◆ 1 other needs you", r2.RunID: "◆ 1 other needs you", job.RunID: "◆ 2 others need you"}
	if got := f.srv.hints(); !maps.Equal(got, want) {
		t.Errorf("hints %v, want %v", got, want)
	}
}

// hints counts only the runs the node hosts now: one the state still has
// whose run is gone from the node's last look says nothing.
func TestHintsOnlyForRunsTheNodeHosts(t *testing.T) {
	f, runs := hostingFixture(t, sqlitetest.Open(t), "pid:1:1", "pid:2:2")
	r1 := runs["pid:1:1"]
	f.node.mu.Lock()
	f.node.snap.Runs = []node.Run{r1}
	f.node.mu.Unlock()
	if got := f.srv.hints(); !maps.Equal(got, map[string]string{r1.RunID: "◆ 1 other needs you"}) {
		t.Errorf("hints %v, want the run the node lists alone", got)
	}
}

func TestOthersNeedYou(t *testing.T) {
	for n, want := range map[model.Attention]string{
		{NeedsYou: -1}: "", {}: "", {NeedsYou: 1}: "◆ 1 other needs you", {NeedsYou: 2}: "◆ 2 others need you", {NeedsYou: 12}: "◆ 12 others need you",
		{NeedsYou: 1, Unknown: 1}: "◆ 1 other needs you" + model.HintGap + "1 unknown", {NeedsYou: 2, Unknown: 12}: "◆ 2 others need you" + model.HintGap + "12 unknown",
		{Unknown: 1}: model.HintGap + "1 other unknown", {NeedsYou: -1, Unknown: 2}: model.HintGap + "2 other unknown",
	} {
		if got := others(n.NeedsYou, n.Unknown); got != want {
			t.Errorf("others(%+v) = %q, want %q", n, got, want)
		}
	}
}

// An agent is on the others' status line at each moment that it may wait on you:
// needing you until attn has lost sight of it for model.LostAfter, unknown from
// then on, and unknown at once where attn doesn't know what it did.
func TestHintsOfAnUnknownAgent(t *testing.T) {
	unknown := testRun("pid:9:9", model.ActivityUnknown, "")
	asks := testRun("pid:9:9", model.ActivityNeedsYou, model.BecauseApproval)
	const needsYou, cant = "◆ 1 other needs you", model.HintGap + "1 other unknown"
	for _, tt := range []struct {
		name  string
		looks []node.Run
		gap   string
	}{
		{"seen asking once", []node.Run{asks, unknown}, needsYou},
		{"never told", []node.Run{unknown}, cant},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, runs := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
			working := runs["pid:1:1"]
			working.Activity, working.Because = model.ActivityRunning, ""
			for _, r := range tt.looks {
				f.node.set(working, r)
				f.srv.Sync()
			}
			says := func(when, want string) {
				t.Helper()
				if got := f.srv.hints()[working.RunID]; got != want {
					t.Errorf("%s: %q, want %q", when, got, want)
				}
			}
			says("at once", tt.gap)
			f.srv.opts.State.Expire(testNow.Add(model.LostAfter - time.Millisecond))
			says("just before 40 s", tt.gap)
			f.srv.opts.State.Expire(testNow.Add(model.LostAfter))
			says("at 40 s", cant)
		})
	}
}
