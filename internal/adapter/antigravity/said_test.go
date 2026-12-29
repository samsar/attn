package antigravity

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
)

// said is what ReadSaid gives of s from from, in a line.
func (w *world) said(s harness.Spoken, from int64) (string, harness.SaidPart, error) {
	var out []string
	var last harness.SaidPart
	err := w.a.ReadSaid(w.t.Context(), s, from, func(part harness.SaidPart) error {
		for _, m := range part.Said {
			out = append(out, fmt.Sprintf("%s: %s", m.Kind, m.Text))
		}
		last = part
		return nil
	})
	return strings.Join(out, ", "), last, err
}

// The index gets what you and agy said in each conversation, with the title and the
// folder of agy's list, and of a subagent its report, under the agent that began it.
// What a rewind took back it is never given, and is told of where it had it.
func TestWhatWasSaid(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.summary(convMain, row{title: "Mend the fence", folders: `["file:///Users/you/fence"]`})
		w.transcript(convMain, stepLine(0, linePrompt, "DONE", typedBegins+"\nmend it\n"+typedEnds+"\nfor the model")+
			stepLine(1, lineReply, "DONE", "I will.", "tool_calls", calls("saw"), "thinking", "hidden")+
			stepLine(2, lineResult, "DONE", "sawdust")+stepLine(3, lineReply, "DONE", "Mended."))
		w.transcript(convChild, fixture(t, "subagent-child"))
		w.transcript(convB, "")
		if err := os.MkdirAll(w.path("antigravity-cli", brainDir, convC), 0o700); err != nil {
			t.Fatal(err)
		}
		only := func() harness.Spoken {
			t.Helper()
			all, err := w.a.Conversations()
			if err != nil || len(all) != 1 || all[0].Session != convMain {
				t.Fatalf("its conversations: %+v, %v", all, err)
			}
			return all[0]
		}
		c := only()
		got, part, err := w.said(c, 0)
		if want := "prompt: mend it, text: I will., text: Mended."; err != nil || got != want || part.Title != "Mend the fence" || part.Folder != "/Users/you/fence" || !part.End || part.Offset != c.Size {
			t.Errorf("said %q, %+v, %v", got, part, err)
		}
		subagents, err := w.a.Subagents(c)
		if err != nil || len(subagents) != 1 || subagents[0].Session != convMain || subagents[0].Item != convChild {
			t.Fatalf("its subagents: %+v, %v", subagents, err)
		}
		if got, _, err := w.said(subagents[0], 0); err != nil || strings.Count(got, "text: ") != 1 || strings.Contains(got, "prompt: ") {
			t.Errorf("a subagent said %q, %v", got, err)
		}

		w.transcript(convMain, stepLine(4, linePrompt, "DONE", "paint it")+stepLine(5, lineReply, "DONE", "Red."))
		before := c.Size
		if got, part, err = w.said(only(), before); err != nil || got != "prompt: paint it, text: Red." {
			t.Errorf("since then, said %q, %v", got, err)
		}
		w.transcript(convMain, stepLine(4, linePrompt, "DONE", "leave it")+stepLine(5, lineReply, "DONE", "Left."))
		if got, _, err := w.said(only(), part.Offset); got != "" || !errors.Is(err, harness.ErrTakenBack) {
			t.Errorf("after a rewind, said %q, %v", got, err)
		}
		for from, want := range map[int64]string{before: "prompt: leave it, text: Left.", 0: "prompt: mend it, text: I will., text: Mended., prompt: leave it, text: Left."} {
			if got, _, err := w.said(only(), from); err != nil || got != want {
				t.Errorf("after a rewind, from %d, said %q, %v", from, got, err)
			}
		}

		// One attn can't read is listed beside the others, and says why it isn't read.
		w.transcript(convA, stepLine(0, linePrompt, "DONE", "go"))
		w.a.transcripts.stat = func(path string) (fs.FileInfo, error) {
			if strings.Contains(path, convA) {
				return nil, &fs.PathError{Op: "stat", Path: path, Err: fs.ErrPermission}
			}
			return os.Stat(path)
		}
		w.a.transcripts.openFile = func(path string) (*os.File, error) {
			if strings.Contains(path, convA) {
				return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrPermission}
			}
			return openRegular(path)
		}
		all, err := w.a.Conversations()
		i := slices.IndexFunc(all, func(s harness.Spoken) bool { return s.Session == convA })
		if len(all) != 2 || i < 0 || err != nil {
			t.Fatalf("with one it can't read: %+v, %v", all, err)
		}
		if _, _, err := w.said(all[i], 0); err == nil || strings.Contains(err.Error(), convA) {
			t.Errorf("reading it: %v", err)
		}
		if strings.Contains(w.log.String(), "mend") || slices.ContainsFunc([]string{"Mended", "paint", "Left"}, func(s string) bool { return strings.Contains(w.log.String(), s) }) {
			t.Error("the log has what was said")
		}
	})
}

// A transcript that takes longer to read than anyone would wait for is read all the
// same.
func TestWhatWasSaidAtLength(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.transcript(convMain, stepLine(0, linePrompt, "DONE", "mend it"))
		all, err := w.a.Conversations()
		if err != nil || len(all) != 1 {
			t.Fatal(all, err)
		}
		w.a.transcripts.readAt = func(f *os.File, b []byte, at int64) (int, error) {
			time.Sleep(readLimit)
			return f.ReadAt(b, at)
		}
		if got, _, err := w.said(all[0], 0); err != nil || got != "prompt: mend it" {
			t.Errorf("said %q, %v", got, err)
		}
	})
}

// A list of agy's that attn can't make out leaves the title and folder out.
func TestWhatWasSaidWithoutItsList(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.transcript(convMain, stepLine(0, linePrompt, "DONE", "mend it"))
		w.exec(summaries, "ALTER TABLE conversation_summaries RENAME TO other")
		all, err := w.a.Conversations()
		if err != nil || len(all) != 1 {
			t.Fatal(all, err)
		}
		if got, part, err := w.said(all[0], 0); err != nil || got != "prompt: mend it" || part.Title+part.Folder != "" {
			t.Errorf("said %q, %+v, %v", got, part, err)
		}
	})
}
