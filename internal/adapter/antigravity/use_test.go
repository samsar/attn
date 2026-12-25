package antigravity

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
)

// transcript adds text to conversation id's.
func (w *world) transcript(id, text string) {
	w.t.Helper()
	path := w.a.transcripts.transcriptPath(id)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		w.t.Fatal(err)
	}
	w.write(path, text)
}

// uses is what r says of its model and tokens.
func uses(r node.Run) string {
	c := r.Conversation
	spent := "not known"
	if c.Spent != nil {
		spent = strconv.FormatInt(c.Spent.Tokens(), 10)
	}
	return fmt.Sprintf("%s, %d of %d, spent %s", c.Model, c.Context.Tokens, c.Context.Window, spent)
}

// reply is a response of model by, that read in tokens and wrote 1.
func reply(step int, by string, in int) string {
	return stepLine(step, lineReply, "DONE", "so", "model", by, "input_tokens", in, "output_tokens", 1, "response_id", fmt.Sprintf("r%d-%s-%d", step, by, in))
}

// Each try at a reply that is blocked counts, as each is a response of its own, and the
// context is what the last one read.
func TestTheTokensOfABlockedReply(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		all := linesOf(fixture(t, "blocked-and-killed"))
		s.put(convA, strings.Join(all[:7], ""))
		for i, want := range []struct{ context, spent int64 }{{13514, 53997}, {13514, 53997}, {13559, 68672}, {13559, 68672}, {13594, 82492}} {
			s.put(convA, all[7+i])
			got, err := s.use(t.Context(), convA)
			if err != nil || got.context.Tokens != want.context || got.spent == nil || got.spent.Tokens() != want.spent {
				t.Errorf("after line %d: %+v, spent %+v, %v; want %+v", 7+i, got, got.spent, err, want)
			}
		}
	})
}

// A run has its conversation's model and tokens, its subagents' with them once
// they've ended too, and no size of the context, which agy doesn't tell.
func TestTheModelAndTokensOfARun(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, at(w.now, 1, stepReply, statusDone))
		if got := uses(w.look().Runs[0]); got != ", 0 of 0, spent not known" {
			t.Errorf("without a transcript: %s", got)
		}
		w.transcript(convA, reply(1, "m1", 10))
		if got := uses(w.look().Runs[0]); got != "m1, 10 of 0, spent 11" {
			t.Errorf("after a reply: %s", got)
		}
		w.transcript(convA, began(2, "look", convB))
		w.transcript(convB, reply(1, "m2", 100)+began(2, "look closer", convC))
		w.transcript(convC, reply(1, "m2", 1000)+began(2, "and back", convA))
		w.transcript(convD, reply(1, "m3", 5000)) // of no one here
		if got := uses(w.look().Runs[0]); got != "m1, 10 of 0, spent 1113" {
			t.Errorf("with subagents that agy's list doesn't have: %s", got)
		}
		w.restart()
		if got := uses(w.look().Runs[0]); got != "m1, 10 of 0, spent 1113" {
			t.Errorf("after a restart: %s", got)
		}
	})
}

// attn's own question for the usage is no agent, in a daemon's terminal either, and
// what a conversation spent is never its.
func TestTheUsagesQuestionHasNoTokens(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, at(w.now, 1, stepReply, statusDone))
		w.transcript(convA, reply(1, "m1", 10))
		w.question(300, t.TempDir()).TTY = "ttys009"
		for range 2 {
			obs := w.look()
			if len(obs.Runs) != 1 || obs.Runs[0].PID != 100 {
				t.Fatalf("runs: %+v", obs.Runs)
			}
			if got := uses(obs.Runs[0]); got != "m1, 10 of 0, spent 11" {
				t.Errorf("the agent beside it: %s", got)
			}
		}
	})
}

// More subagents than are read leave what was spent unknown, not short.
func TestTheTokensOfTooManySubagents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		s.put(convA, reply(1, "m", 10))
		for i := range maxChildren + 1 {
			if i == maxChildren {
				if y, err := s.use(t.Context(), convA); err != nil || y.spent == nil {
					t.Errorf("with as many as are read: %+v, %v", y, err)
				}
			}
			s.put(convA, began(2+2*i, "look", fmt.Sprintf("0000000e-0000-4000-8000-%012d", i)))
		}
		if y, err := s.use(t.Context(), convA); err != nil || y.spent != nil || y.model != "m" {
			t.Errorf("with one more: %+v, %v", y, err)
		}
	})
}

// Whatever a transcript says, and whether it can be read, an agent does what
// its steps say, and is unknown for as long as another agy was with it: its
// model and tokens show all the while. The two worlds differ in transcripts
// alone.
func TestATranscriptNeverTellsWhatAnAgentDoes(t *testing.T) {
	type said map[int]string
	exits := 0
	story := func(t *testing.T, tell func(w *world, stage int)) (all []said, used []string) {
		t.Helper()
		inWorld(t, func(_ *testing.T, w *world) {
			look := func() {
				if tell != nil {
					tell(w, len(all))
				}
				w.pass(time.Second)
				obs := w.look()
				now := said{0: fmt.Sprint(obs.Exits)}
				exits += len(obs.Exits)
				for _, r := range obs.Runs {
					now[r.PID] = strings.Join([]string{string(r.Activity), string(r.Because), r.Detail, string(r.Pending.Kind), r.Pending.ID, r.ChangedAt.String(), r.Conversation.SessionID, fmt.Sprint(r.Work)}, "|")
					if r.PID == 100 {
						used = append(used, uses(r))
					}
				}
				all = append(all, now)
			}
			onTurn(w, approval(w.now, false))
			w.agy(300).holds(convB)
			w.steps(convB, at(w.now, 0, stepReply, statusDone))
			w.summary(convB, row{})
			look()
			second := w.agy(200, "--conversation", convA).opens(convA)
			look()
			look()
			w.end(second.PID)
			w.end(300)
			w.closeDB(convB)
			look()
			look()
			w.steps(convA, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone))
			look()
			look()
		})
		return all, used
	}
	want, _ := story(t, nil)
	unknown := 0
	for _, s := range want {
		if strings.HasPrefix(s[100], string(model.ActivityUnknown)) {
			unknown++
		}
	}
	if unknown < 3 || unknown == len(want) || exits == 0 {
		t.Fatalf("the story has %d looks of %d where the first agent is unknown, and %d exits: %v", unknown, len(want), exits, want)
	}

	lines := []string{
		reply(1, "m", 10), stepLine(2, linePrompt, "DONE", "go"),
		stepLine(3, lineReply, "DONE", "", "tool_calls", calls("run_command")), stepLine(4, lineResult, "CANCELED", ""),
		stepLine(5, lineReply, "ERROR", "", "error", "overloaded"), reply(6, "m", 20), stepLine(7, lineReply, "CANCELED", "so"),
	}
	// answers has every look at a transcript wait for hang, then fail with err.
	answers := func(w *world, hang <-chan struct{}, err error) {
		w.a.transcripts.stat = func(path string) (fs.FileInfo, error) {
			<-hang
			return nil, &fs.PathError{Op: "stat", Path: path, Err: err}
		}
		w.a.transcripts.openFile = func(path string) (*os.File, error) {
			<-hang
			return nil, &fs.PathError{Op: "open", Path: path, Err: err}
		}
	}
	now := make(chan struct{})
	close(now)
	for name, tell := range map[string]func(*world, int){
		"one that grows": func(w *world, stage int) { w.transcript(convA, lines[stage]) },
		"one read once": func(w *world, stage int) {
			if stage == 0 {
				w.transcript(convA, lines[0])
			} else {
				answers(w, now, errors.New("refused"))
			}
		},
		"one that hangs from the second look": func(w *world, stage int) {
			switch stage {
			case 0:
				w.transcript(convA, lines[0])
			case 1:
				hang := make(chan struct{})
				w.t.Cleanup(func() { close(hang) })
				answers(w, hang, fs.ErrNotExist)
			}
		},
		"one that goes": func(w *world, stage int) {
			switch stage {
			case 0:
				w.transcript(convA, lines[0])
			case 3:
				answers(w, now, fs.ErrNotExist)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, used := story(t, tell)
			for i := range want {
				if !maps.Equal(got[i], want[i]) {
					t.Errorf("look %d:\n  %v\nwithout a transcript\n  %v", i, got[i], want[i])
				}
			}
			if used[2] != "m, 10 of 0, spent 11" {
				t.Errorf("with another agy there it uses %s", used[2])
			}
		})
	}
}

// How an agy ended is told though everything before is slow and the transcripts
// hang: it is asked once, and lost if a look has no time left for it.
func TestAnEndWhileTranscriptsHang(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		var slow time.Duration // what a call takes
		openFiles, stat := w.cfg.OpenFiles, w.cfg.Stat
		w.cfg.OpenFiles = func(pid int) ([]platform.OpenFile, error) { time.Sleep(slow); return openFiles(pid) }
		w.cfg.Stat = func(path string) (fs.FileInfo, error) {
			if strings.HasSuffix(path, "-wal") {
				time.Sleep(slow)
			}
			return stat(path)
		}
		w.restart()
		w.a.db.log = func(q string) {
			if q == queryOpen {
				time.Sleep(slow * 2 / 3)
			}
		}
		for i, id := range []string{convA, convB, convC, convMain} {
			w.agy(100 + i).holds(id)
			w.steps(id, at(w.now, 0, stepReply, statusDone))
			w.summary(id, row{})
			w.transcript(id, reply(1, "m", 10))
		}
		for range 3 {
			w.look()
		}
		w.end(100)
		w.closeDB(convA)
		w.look()
		slow = lookLimit * 9 / 10
		hang := make(chan struct{})
		defer func() {
			close(hang)
			time.Sleep(lookLimit) // for the calls still out to end
		}()
		w.a.transcripts.stat = func(string) (fs.FileInfo, error) { <-hang; return nil, fs.ErrNotExist }
		w.a.transcripts.openFile = func(string) (*os.File, error) { <-hang; return nil, fs.ErrNotExist }
		began := time.Now()
		obs := w.look()
		if len(obs.Exits) != 1 || !slices.Contains(slices.Collect(maps.Values(obs.Exits)), model.ExitClosed) {
			t.Errorf("the exits are %v after %v, want one closed", obs.Exits, time.Since(began))
		}
		if took := time.Since(began); took != observeLimit {
			t.Errorf("the look took %v, want all of its %v", took, observeLimit)
		}
	})
}

// A look at conversations that haven't changed opens none of their files,
// however many there are, and what was read of a long one is read on from.
func TestManyConversationsAtRest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // a slow machine's looks stop early
		s := newShelf(t)
		const agents = 5
		pad := strings.Repeat("x", maxLine/2)
		var roots []string
		for a := range agents {
			root := fmt.Sprintf("0000000a-0000-4000-8000-%012d", a)
			roots = append(roots, root)
			if a == 0 {
				for i := range 3 * tallyBytes / len(pad) {
					s.put(root, stepLine(i, lineReply, "DONE", pad, "input_tokens", 1, "response_id", fmt.Sprint("long", i)))
				}
			}
			for c := range maxChildren {
				child := fmt.Sprintf("0000000e-0000-4000-8000-%06d%06d", a, c)
				s.put(root, began(1000+2*c, "look", child))
				s.put(child, heard(0, root, "go")+reply(1, "m", 10))
			}
		}
		opened, known := 0, 0
		s.openFile = func(path string) (*os.File, error) { opened++; return openRegular(path) }
		look := func() {
			t.Helper()
			opened, known = 0, 0
			s.lookBegins()
			for _, root := range roots {
				y, err := s.use(t.Context(), root)
				if err != nil {
					t.Fatal(err)
				}
				if y.spent != nil {
					known++
				}
			}
		}
		for range 5 {
			look()
		}
		if opened != 0 || known != agents {
			t.Errorf("at rest a look opens %d files, and tells the tokens of %d of %d", opened, known, agents)
		}
		roots = roots[1:2]
		for range 3 {
			look()
		}
		s.put(convA, reply(1, "m", 10))
		if _, err := s.use(t.Context(), convA); err != nil {
			t.Fatal(err)
		}
		if n := len(s.tallies); n != minTallies {
			t.Errorf("%d are kept once most aren't looked at any more, want %d", n, minTallies)
		}
	})
}

// A volume that hangs under the transcripts takes no more of a look than its
// share, however many agents there are, and is told of once, naming none.
func TestALookWithTranscriptsThatHang(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		for i := range 12 {
			id := fmt.Sprintf("0000000e-0000-4000-8000-%012d", i)
			w.agy(100 + i).holds(id)
			w.steps(id, at(w.now, 0, stepReply, statusDone))
			w.summary(id, row{})
			w.transcript(id, reply(1, "m", 10))
		}
		hang := make(chan struct{})
		defer close(hang)
		w.a.transcripts.openFile = func(string) (*os.File, error) { <-hang; return nil, fs.ErrNotExist }
		for range 5 {
			begun := time.Now()
			for _, r := range w.look().Runs {
				if said(r) != saysDone {
					t.Fatalf("one says %q", said(r))
				}
			}
			if took := time.Since(begun); took > observeLimit/3 {
				t.Errorf("a look took %v", took)
			}
		}
		if log := w.log.String(); strings.Count(log, "transcripts of Antigravity") != 1 || strings.Contains(log, "0000000e") {
			t.Errorf("the log says:\n%s", log)
		}
	})
}
