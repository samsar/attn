package antigravity

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/node"
)

// goneLog is the log that an agy left which began to write it at at: process pid's as
// it says, 0 where it doesn't, with the conversations it opened a second apart.
func goneLog(at time.Time, pid int, opened ...string) string {
	at = at.Local()
	var text strings.Builder
	if pid != 0 {
		text.WriteString(logLine(at, "main.go:10", fmt.Sprintf("Starting language server process with pid %d", pid)))
	}
	text.WriteString(logLine(at, "main.go:11", "Language server version: 1.6.4"))
	for i, id := range opened {
		text.WriteString(showsLine(at.Add(time.Duration(i+1)*time.Second), id))
	}
	return text.String()
}

// The conversation an agy that is gone was on is the last its own log names, told
// from the others' by the process it names and by when it began. Where none names it attn
// says that it can't tell: it never takes another agy's.
func TestRecall(t *testing.T) {
	type left struct {
		after time.Duration // its process
		text  func(at time.Time) string
	}
	says := func(pid int, opened ...string) func(time.Time) string {
		return func(at time.Time) string { return goneLog(at, pid, opened...) }
	}
	const pid = 900
	const soon = 200 * time.Millisecond
	for _, tt := range []struct {
		name string
		logs []left
		made []string // the conversations there
		want string
		err  string
	}{
		{name: "one", logs: []left{{soon, says(pid, convA)}}, made: []string{convA}, want: convA},
		{name: "none", logs: []left{{soon, says(pid)}}},
		{name: "the last of two", logs: []left{{soon, says(pid, convA, convB)}}, made: []string{convA, convB}, want: convB},
		{name: "one that names no process", logs: []left{{soon, says(0, convA)}}, made: []string{convA}, err: "0 logs could be its"},
		{name: "its own, beside one that names no process", logs: []left{{soon, says(0, convB)}, {soon, says(pid, convA)}, {soon, says(0, convC)}}, made: []string{convA, convB, convC}, want: convA},
		{name: "beside those of others", logs: []left{{-time.Hour, says(0, convB)}, {soon, says(pid, convA)}, {time.Minute, says(0, convC)}}, made: []string{convA, convB, convC}, want: convA},
		{name: "beside one begun with it", logs: []left{{soon, says(pid, convA)}, {soon, says(901, convB)}}, made: []string{convA, convB}, want: convA},
		{name: "beside an earlier process of its number", logs: []left{{-time.Hour, says(pid, convB)}, {soon, says(pid, convA)}}, made: []string{convA, convB}, want: convA},
		{name: "beside a later process of its number", logs: []left{{soon, says(pid, convA)}, {time.Minute, says(pid, convB)}}, made: []string{convA, convB}, want: convA},
		{name: "a later process of its number alone", logs: []left{{time.Minute, says(pid, convB)}}, made: []string{convB}, err: "0 logs could be its"},
		{name: "beside one that has nothing in it yet", logs: []left{{soon, says(pid, convA)}, {time.Second, func(time.Time) string { return "" }}}, made: []string{convA}, want: convA},
		{name: "two begun together that name no process", logs: []left{{soon, says(0, convA)}, {soon, says(0, convB)}}, made: []string{convA, convB}, err: "0 logs could be its"},
		{name: "two that name it", logs: []left{{soon, says(pid, convA)}, {time.Second, says(pid, convB)}}, made: []string{convA, convB}, err: "2 logs could be its"},
		{name: "another's alone", logs: []left{{soon, says(901, convB)}}, made: []string{convB}, err: "0 logs could be its"},
		{name: "no log", err: "0 logs could be its"},
		{name: "one whose conversation is gone", logs: []left{{soon, says(pid, convA)}}, err: "the conversation it showed is gone"},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			start := w.now
			for i, l := range tt.logs {
				at := start.Add(l.after)
				text := l.text(at)
				// Written as its last line is, as agy does.
				grow(t, w.path(logDir, fmt.Sprintf("cli-20261224_%d.log", i)), text, at.Add(time.Duration(strings.Count(text, "Streaming"))*time.Second))
			}
			grow(t, w.path(logDir, "notes.txt"), goneLog(start, pid, convD), start)
			for _, id := range tt.made {
				w.makeDB(stepsDir+"/"+id+stepsEnd, "conversation-1.6.4.sql")
			}
			for _, args := range [][]string{{"--sandbox"}, {"--sandbox", "-i"}} {
				got, err := w.a.Recall(t.Context(), node.LostRun{Harness: ID, Key: node.ProcessKey(pid, start), Args: args})
				if got.Session != tt.want || got.Prompted != slices.Contains(args, "-i") {
					t.Errorf("%s: %+v, want %q", tt.name, got, tt.want)
				}
				if (err != nil) != (tt.err != "") || err != nil && (!strings.Contains(err.Error(), tt.err) || strings.Contains(err.Error(), convA)) {
					t.Errorf("%s: %v, want %q", tt.name, err, tt.err)
				}
			}
		})
	}
}

// A folder that doesn't answer is asked again for a while, as that can pass, and what is
// missing isn't.
func TestRecallOfAFolderThatDoesntAnswer(t *testing.T) {
	for _, tt := range []struct {
		name    string
		answers time.Duration // after which it does
		none    bool          // there is no log
		want    string
		took    time.Duration
	}{
		{name: "at once", want: convA},
		{name: "after 4 s", answers: 4 * time.Second, want: convA, took: 4 * time.Second},
		{name: "never", answers: time.Hour, took: recallWithin},
		{name: "at once, with no log", none: true},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			if !tt.none {
				grow(t, w.path(logDir, "cli-20261224_1.log"), goneLog(w.now, 900, convA), w.now.Add(time.Second))
			}
			w.makeDB(stepsDir+"/"+convA+stepsEnd, "conversation-1.6.4.sql")
			if tt.answers > 0 {
				w.statHang = make(chan struct{})
				time.AfterFunc(tt.answers, func() { close(w.statHang) })
			}
			began := time.Now()
			got, err := w.a.Recall(t.Context(), node.LostRun{Harness: ID, Key: node.ProcessKey(900, w.now), Args: []string{"-i"}})
			if got.Session != tt.want || (err == nil) != (tt.want != "") || !got.Prompted {
				t.Errorf("%s: %+v, %v; want %q", tt.name, got, err, tt.want)
			}
			if took := time.Since(began); took < tt.took || took > tt.took+recallPace {
				t.Errorf("%s: it took %s, want %s", tt.name, took, tt.took)
			}
			if tt.answers > 0 {
				time.Sleep(tt.answers) // so that no call is left out
			}
		})
	}
}

// A log longer than one read is read to its end, and what attn can't look at, or
// looks at in vain, it says it can't tell of.
func TestRecallWhatIsHardToRead(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		run := node.LostRun{Harness: ID, Key: node.ProcessKey(900, w.now), Args: []string{"-i"}}
		log := w.path(logDir, "cli-20261224_1.log")
		w.makeDB(stepsDir+"/"+convA+stepsEnd, "conversation-1.6.4.sql")
		grow(t, log, goneLog(w.now, 900, convB)+strings.Repeat(strings.Repeat("x", 1023)+"\n", maxLogRead>>10)+showsLine(w.now.Local(), convA), w.now)
		if got, err := w.a.Recall(t.Context(), run); err != nil || got.Session != convA {
			t.Errorf("a long one: %+v, %v", got, err)
		}
		if err := os.Chmod(log, 0); err != nil {
			t.Fatal(err)
		}
		if got, err := w.a.Recall(t.Context(), run); err == nil || got.Session != "" || !got.Prompted || strings.Contains(err.Error(), w.home) {
			t.Errorf("one that can't be read: %+v, %v", got, err)
		}
		run.Key = ""
		if got, err := w.a.Recall(t.Context(), run); err == nil || !strings.Contains(err.Error(), "never saw its process") || !got.Prompted {
			t.Errorf("of a process attn never saw: %+v, %v", got, err)
		}
	})
}
