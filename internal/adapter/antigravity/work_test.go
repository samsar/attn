package antigravity

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

func (s shelf) work(id string, since time.Time) model.Work {
	s.t.Helper()
	got, err := s.Work(context.Background(), node.WorkQuery{SessionID: id, Since: since})
	if err != nil {
		s.t.Fatal(err)
	}
	return got
}

// listed is each piece of w in a line.
func listed(w model.Work) []string {
	out := make([]string, 0, len(w.Items))
	for _, it := range w.Items {
		s := fmt.Sprintf("%s %q %s", it.Kind, it.Label, it.Status)
		if it.Type != "" {
			s += " as " + it.Type
		}
		if it.Readable {
			s += ", readable"
		}
		if it.Detail != "" {
			s += ": " + it.Detail
		}
		out = append(out, s)
	}
	return out
}

func wantWork(t *testing.T, what string, got model.Work, want ...string) {
	t.Helper()
	if l := listed(got); !slices.Equal(l, want) {
		t.Errorf("%s:\n  %s\nwant\n  %s", what, strings.Join(l, "\n  "), strings.Join(want, "\n  "))
	}
}

// The fixture's command and subagent run until agy says the one ended and the
// other's own transcript does.
func TestWorkOfTheFixture(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		main, child := linesOf(fixture(t, "background-and-subagent")), linesOf(fixture(t, "subagent-child"))
		since := time.Date(2026, 12, 24, 4, 34, 0, 0, time.UTC)
		if got := s.work(convMain, since); !got.Missing || got.Items == nil {
			t.Errorf("before there is a transcript: %+v", got)
		}
		s.put(convMain, strings.Join(main[:11], ""))
		wantWork(t, "before either", s.work(convMain, since))
		s.put(convMain, main[11]+main[12])
		const agent, command = `subagent "Run the shell command ` + "`touch b.txt`" + `, then reply with the word done." `, `shell "sleep 40" `
		wantWork(t, "a subagent that hasn't said a thing", s.work(convMain, since), agent+"unknown as File Creator", command+"running")
		running := func(want int) {
			t.Helper()
			if _, err := s.use(t.Context(), convMain); err != nil {
				t.Fatal(err)
			}
			s.openFile, s.stat = nil, nil // it is answered without a file
			defer func() { s.openFile, s.stat = openRegular, os.Stat }()
			if got, jobs := s.Running(node.WorkQuery{SessionID: convMain, Since: since}); got != (model.WorkCounts{Shells: want}) || jobs != nil {
				t.Errorf("running: %+v, %v; want %d", got, jobs, want)
			}
		}
		running(1)

		s.put(convChild, strings.Join(child[:3], ""))
		s.append(s.outputPath(convMain, "task-11"), "")
		got := s.work(convMain, since)
		wantWork(t, "both at work", got, agent+"running as File Creator, readable", command+"running, readable")
		if got.Running != (model.WorkCounts{Subagents: 1, Shells: 1}) || got.Partial || got.Items[0].ID != convChild || got.Items[1].ID != convMain+"_task-11" {
			t.Errorf("%+v", got)
		}
		for _, it := range got.Items {
			if !itemID.MatchString(it.ID) {
				t.Errorf("the API takes no %q, so nobody could open it", it.ID)
			}
		}
		wantWork(t, "for a later process", s.work(convMain, since.Add(time.Hour)),
			agent+"unknown as File Creator, readable: "+earlierProcess, command+"unknown, readable: "+earlierProcess)

		s.put(convChild, strings.Join(child[3:], ""))
		s.put(convMain, strings.Join(main[13:], ""))
		got = s.work(convMain, since)
		wantWork(t, "both done", got, agent+"finished as File Creator, readable", command+"finished, readable")
		if got.Running.Any() || got.Items[0].EndedAt != time.Date(2026, 12, 24, 4, 34, 32, 0, time.UTC) || got.Items[1].EndedAt != time.Date(2026, 12, 24, 4, 34, 53, 0, time.UTC) {
			t.Errorf("%+v", got)
		}
		running(0)
	})
}

// itemID is what attn's API takes for a piece of work's id.
var itemID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func began(step int, label, conversation string) string {
	return stepLine(step, lineReply, "DONE", "", "tool_calls", []map[string]any{{"name": toolSubagent, "args": map[string]any{"Prompt": label, "TypeName": "self"}}}) +
		stepLine(step+1, lineResult, "DONE", "Created the following subagent:\n{\n  \"conversationId\":  \""+conversation+"\"\n}")
}

func behind(step int, conversation, label string) string {
	return stepLine(step, lineResult, wentBehind, fmt.Sprintf("Created At: x\nTool is running as a background task with task id: %s/task-%d\nTask Description: %s\n", conversation, step, label))
}

func heard(step int, from, text string) string {
	return stepLine(step, lineMessage, "DONE", "for the model\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=x sender="+from+" priority=y content="+text+"\n</SYSTEM_MESSAGE>")
}

// How work ended, or that it was stopped as agy was opened again, is told by
// what agy says of it. A subagent's own work is listed under it.
func TestHowWorkEnds(t *testing.T) {
	s := newShelf(t)
	asked := heard(0, convA, "go")
	s.put(convA, stepLine(0, linePrompt, "DONE", "go")+
		behind(1, convA, "make a")+behind(2, convA, "make b")+behind(3, convA, "make c")+
		heard(4, convA+"/task-1", `Task id "`+convA+`/task-1" finished with result:`+"\nCommand exited with code 2.")+
		heard(5, convA+"/task-2", "Task id was killed")+
		began(6, "to do", convB)+began(8, "to be canceled", convC)+began(10, "to fail", convD))
	s.put(convB, asked+behind(1, convB, "make its own"))
	s.put(convC, asked+stepLine(1, lineReply, "CANCELED", "so"))
	s.put(convD, asked+stepLine(1, lineReply, "ERROR", "", "error", "overloaded"))
	wantWork(t, "each its own way", s.work(convA, time.Time{}),
		`subagent "to fail" unknown as self, readable: `+mayTryAgain, `subagent "to be canceled" stopped as self, readable`, `subagent "to do" running as self, readable`,
		`shell "make c" running`, `shell "make b" stopped`, `shell "make a" failed`, `shell "make its own" running`)
	if got := s.work(convA, time.Time{}); got.Items[6].Parent != convB || got.Items[2].Parent != "" {
		t.Errorf("the parents: %+v", got.Items)
	}

	s.put(convA, heard(12, fromAgy, "[Notice] "+allStopped+" due to server restart."))
	wantWork(t, "all stopped", s.work(convA, time.Time{}),
		`subagent "to fail" stopped as self, readable`, `subagent "to be canceled" stopped as self, readable`, `subagent "to do" stopped as self, readable`,
		`shell "make c" stopped`, `shell "make b" stopped`, `shell "make a" failed`, `shell "make its own" stopped`)

	s.put(convB, heard(30, convA, "go on"))
	if got := listed(s.work(convA, time.Time{})); !slices.Contains(got, `subagent "to do" running as self, readable`) {
		t.Errorf("one given more to do: %v", got)
	}
}

// A command that was killed and a subagent that agy canceled as it quit were stopped,
// and a command that ended during a reply had ended before it.
func TestWorkThatWasStopped(t *testing.T) {
	s := newShelf(t)
	s.put(convMain, fixture(t, "blocked-and-killed"))
	s.put(convChild, heard(0, convMain, "go")+stepLine(1, lineReply, "CANCELED", "A keeper"))
	got := s.work(convMain, time.Time{})
	wantWork(t, "in the end", got, `shell "sleep 5" finished`, `subagent "Write a long story about a parrot, all in one answer." stopped as Writer, readable`,
		`shell "for i in 1 2 3; do echo line $i; sleep 1; done; sleep 601" stopped`)
	for i, want := range map[int]string{0: "02:11:52", 2: "02:08:51"} {
		if ended := got.Items[i].EndedAt.Format(time.TimeOnly); ended != want {
			t.Errorf("%q ended at %s, want %s", got.Items[i].Label, ended, want)
		}
	}
}

// A command ended when agy's message of it was sent, which the agent can get much
// later. Where that isn't told, or can't be, it is when the agent got it.
func TestWhenACommandEnded(t *testing.T) {
	for _, tt := range []struct{ name, sent, want string }{
		{"during a reply", "2026-12-24T09:00:05Z", "09:00:05"},
		{"in the second it began", "2026-12-24T09:00:01Z", "09:00:01"},
		{"in another zone", "2026-12-24T04:00:05-05:00", "09:00:05"},
		{"before it began", "2026-12-24T09:00:00Z", "09:00:40"},
		{"after the agent got it", "2027-12-24T09:00:05Z", "09:00:40"},
		{"without a time", "x", "09:00:40"},
	} {
		s := newShelf(t)
		s.put(convA, stepLine(0, linePrompt, "DONE", "go")+behind(1, convA, "make")+
			strings.Replace(heard(40, convA+"/task-1", "Command exited with code 0."), "timestamp=x", "timestamp="+tt.sent, 1))
		it := s.work(convA, time.Time{}).Items[0]
		if got := it.EndedAt.Format(time.TimeOnly); it.Status != model.WorkFinished || got != tt.want || it.EndedAt.Location() != time.UTC {
			t.Errorf("%s: %s at %s, want %s", tt.name, it.Status, it.EndedAt, tt.want)
		}
	}
}

// Of the times that are there, a command's end is one attn can read.
func TestWhenACommandEndedWithoutATime(t *testing.T) {
	const began, got, sent = `"created_at":"2026-12-24T09:00:01Z"`, `"created_at":"2026-12-24T09:00:40Z"`, "timestamp=2026-12-24T09:00:05Z"
	for _, tt := range []struct{ name, without, want string }{
		{"its message's line", got, "09:00:05"},
		{"its start", began, "09:00:05"},
		{"its start and its message", began + sent, "09:00:40"},
		{"any", began + sent + got, "00:00:00"},
	} {
		s := newShelf(t)
		text := stepLine(0, linePrompt, "DONE", "go") + behind(1, convA, "make") +
			strings.Replace(heard(40, convA+"/task-1", "Command exited with code 0."), "timestamp=x", sent, 1)
		for of, none := range map[string]string{began: `"created_at":"x"`, got: `"created_at":"x"`, sent: "timestamp=x"} {
			if !strings.Contains(text, of) {
				t.Fatalf("%s isn't in the transcript", of)
			}
			if strings.Contains(tt.without, of) {
				text = strings.Replace(text, of, none, 1)
			}
		}
		s.put(convA, text)
		if it := s.work(convA, time.Time{}).Items[0]; it.Status != model.WorkFinished || it.EndedAt.Format(time.TimeOnly) != tt.want {
			t.Errorf("without a time for %s: %s at %s, want %s", tt.name, it.Status, it.EndedAt, tt.want)
		}
	}
}

// Whether agy tries a subagent's model again once its reply has failed isn't in the
// transcript until it answers, so neither is that it works, nor that it has failed.
func TestASubagentWhoseReplyFailed(t *testing.T) {
	s := newShelf(t)
	s.put(convA, stepLine(0, linePrompt, "DONE", "go")+began(1, "to do", convB))
	s.put(convB, heard(0, convA, "go"))
	want := func(when, status string) {
		t.Helper()
		wantWork(t, when, s.work(convA, time.Time{}), `subagent "to do" `+status)
	}
	const unsure = "unknown as self, readable: " + mayTryAgain
	want("before its reply", "running as self, readable")
	s.put(convB, stepLine(1, lineReply, "ERROR", "half an ans", "error", "blocked"))
	want("a failed reply", unsure)
	s.put(convB, stepLine(2, lineError, "DONE", "Error: blocked", "error", "blocked"))
	want("and what agy says of it", unsure)
	if got := s.work(convA, time.Now()); listed(got)[0] != `subagent "to do" unknown as self, readable: `+earlierProcess {
		t.Errorf("in an earlier process: %v", listed(got))
	}
	s.put(convB, stepLine(3, lineReply, "DONE", "", "tool_calls", calls("one")))
	want("tried again", "running as self, readable")
	s.put(convB, stepLine(4, lineResult, "DONE", "of one")+stepLine(5, lineReply, "DONE", "done"))
	want("answered", "finished as self, readable")
}

// A command begun after a rewind can have the id of one taken back, and is
// the one there is then.
func TestATasksIDUsedAgain(t *testing.T) {
	s := newShelf(t)
	s.put(convA, stepLine(0, linePrompt, "DONE", "go")+behind(1, convA, "make a")+stepLine(0, linePrompt, "DONE", "go")+behind(1, convA, "make b"))
	wantWork(t, "after a rewind", s.work(convA, time.Time{}), `shell "make b" running`)
}

// Past as many subagents as are read it is the oldest that are left out, and the
// view says so; those of a subagent go before the agent's own.
func TestMoreSubagentsThanAreListed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		child := func(i int) string { return fmt.Sprintf("0000000e-0000-4000-8000-%012d", i) }
		s.put(convA, stepLine(0, linePrompt, "DONE", "go"))
		for i := range maxChildren {
			s.put(convA, began(1+2*i, fmt.Sprintf("look %d", i), child(i)))
			s.put(child(i), heard(0, convA, "go")) // so that each runs
		}
		if got := s.work(convA, time.Time{}); got.Partial || len(got.Items) != maxChildren {
			t.Errorf("as many as are read: %d, partial %v", len(got.Items), got.Partial)
		}
		s.put(child(maxChildren-1), began(1, "its own", convB))
		for i := maxChildren; i < maxChildren+6; i++ {
			s.put(convA, began(1+2*i, fmt.Sprintf("look %d", i), child(i)))
			s.put(child(i), heard(0, convA, "go"))
		}
		got := s.work(convA, time.Time{})
		if !got.Partial || len(got.Items) != maxChildren {
			t.Fatalf("six more: %d, partial %v", len(got.Items), got.Partial)
		}
		for i, it := range got.Items {
			if want := fmt.Sprintf("look %d", maxChildren+5-i); it.Label != want {
				t.Fatalf("item %d is %q, want %q", i, it.Label, want)
			}
		}
	})
}

// Subagents that name each other end the walk, and past maxWork the oldest that
// ended are left out.
func TestTheBoundsOfWork(t *testing.T) {
	s := newShelf(t)
	s.put(convA, stepLine(0, linePrompt, "DONE", "go")+began(1, "b", convB))
	s.put(convB, heard(0, convA, "go")+began(1, "a", convA)+began(3, "b", convB))
	if got := s.work(convA, time.Time{}); len(got.Items) != 1 {
		t.Errorf("a family that loops: %v", listed(got))
	}
	s.put(convC, stepLine(0, linePrompt, "DONE", "go"))
	for i := 1; i <= 2*(maxWork+9); i += 2 {
		s.put(convC, behind(i, convC, fmt.Sprintf("make %d", i))+heard(i+1, fmt.Sprintf("%s/task-%d", convC, i), "Command exited with code 0."))
	}
	if got := s.work(convC, time.Time{}); len(got.Items) != maxWork || !got.Partial || got.Items[0].Label != fmt.Sprintf("make %d", 2*(maxWork+9)-1) {
		t.Errorf("%d items, the first %q", len(got.Items), got.Items[0].Label)
	}
}

// What a command writes is read as it comes, a last line that has no end yet
// too, back from its end and on from there.
func TestACommandsOutput(t *testing.T) {
	s := newShelf(t)
	s.put(convMain, fixture(t, "background-and-subagent"))
	s.put(convChild, fixture(t, "subagent-child"))
	for _, conversation := range []string{convMain, convChild} {
		q := node.TranscriptQuery{SessionID: convMain, Item: conversation + "_task-11"}
		if got := s.page(q); !got.Missing {
			t.Fatalf("before it is there: %+v", got)
		}
		path := s.outputPath(conversation, "task-11")
		s.append(path, "")
		if got := s.page(q); got.Missing || len(got.Records) > 0 {
			t.Errorf("before it says a thing: %+v", got)
		}
		s.append(path, "one\r\n  two\n\nthree\nfou")
		all := s.page(q)
		wantShown(t, "its output", all.Records, "output: one", "output:   two", "output: ", "output: three", "output: fou")

		q.Limit = 2
		last := s.page(q)
		q.Before = last.Start
		middle := s.page(q)
		q.Before = middle.Start
		first := s.page(q)
		same(t, "a page at a time", slices.Concat(first.Records, middle.Records, last.Records), all.Records)
		if first.Start != "" || last.End != all.End {
			t.Errorf("start %q, end %q", first.Start, last.End)
		}
		q.Before, q.After = "", all.End
		if got := s.page(q); len(got.Records) > 0 || got.End != all.End {
			t.Errorf("nothing new: %+v", got)
		}
		s.append(path, "r\nfive\nsix\n")
		got := s.page(q)
		wantShown(t, "what came", got.Records, "output: r", "output: five")
		q.After = got.End
		wantShown(t, "and then", s.page(q).Records, "output: six")
		q.After = "1.0"
		if got := s.page(q); !got.Reset || len(got.Records) != 2 {
			t.Errorf("after another file's end: %+v", got)
		}
		s.append(path, strings.Repeat("x", 5*recordRunes)+"\n")
		q.After, q.Limit = "", 1
		if got := s.page(q); len(got.Records) != 1 || !got.Records[0].Cut {
			t.Errorf("a long line: %d records", len(got.Records))
		}
	}
}
