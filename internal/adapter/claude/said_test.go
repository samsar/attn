package claude

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// saidFixture is an adapter whose config directory holds conversation
// testSession, written line by line.
type saidFixture struct {
	t    *testing.T
	a    *Adapter
	path string
}

func newSaidFixture(t *testing.T, lines ...string) *saidFixture {
	t.Helper()
	config := t.TempDir()
	f := &saidFixture{
		t: t, a: adapterWith(t, func(c *Config) { c.ConfigDir = config }),
		path: filepath.Join(config, "projects", encodeProjectDir(testCwd), testSession+".jsonl"),
	}
	writeLines(t, f.path, lines...)
	return f
}

// spoken returns the conversation as listed.
func (f *saidFixture) spoken() harness.Spoken {
	f.t.Helper()
	all, err := f.a.Conversations()
	if err != nil || len(all) != 1 {
		f.t.Fatalf("conversations %+v, %v; want one", all, err)
	}
	return all[0]
}

// said reads s from offset from, its parts joined, and returns how many there
// were.
func (f *saidFixture) said(s harness.Spoken, from int64) (harness.SaidPart, int) {
	f.t.Helper()
	parts, take := joined()
	if err := f.a.ReadSaid(context.Background(), s, from, take); err != nil {
		f.t.Fatal(err)
	}
	return parts.all, parts.n
}

type joinedParts struct {
	all harness.SaidPart
	n   int
}

func joined() (*joinedParts, func(harness.SaidPart) error) {
	j := &joinedParts{}
	return j, func(p harness.SaidPart) error {
		j.n++
		j.all.Said = append(j.all.Said, p.Said...)
		if p.Title != "" {
			j.all.Title = p.Title
		}
		if p.Named != "" {
			j.all.Named = p.Named
		}
		if p.Folder != "" {
			j.all.Folder = p.Folder
		}
		j.all.LeftOut, j.all.Offset, j.all.End = p.LeftOut, p.Offset, p.End
		return nil
	}
}

func saidBriefs(said []harness.Said) []string {
	out := make([]string, len(said))
	for i, s := range said {
		out[i] = string(s.Kind) + ": " + s.Text
	}
	return out
}

// What is said in a conversation is the transcript view's prompts and words
// alone, under the same record ids and times, with its title and folder.
func TestReadSaid(t *testing.T) {
	f := newSaidFixture(t, conversation(t)...)
	s := f.spoken()
	if s.Session != testSession || s.Item != "" || s.Inode == 0 || s.Size == 0 || s.ModTime.IsZero() {
		t.Errorf("listed as %+v", s)
	}
	got, _ := f.said(s, 0)
	want := slices.DeleteFunc(slices.Clone(conversationRecords), func(r string) bool {
		return !strings.HasPrefix(r, "prompt: ") && !strings.HasPrefix(r, "text: ")
	})
	if b := saidBriefs(got.Said); !slices.Equal(b, want) {
		t.Errorf("said\n %q\nwant\n %q", b, want)
	}
	if got.Title == "" || got.Folder != testCwd || got.LeftOut || got.Offset != s.Size || !got.End {
		t.Errorf("title %q, folder %q, left out %v, offset %d of %d, end %v", got.Title, got.Folder, got.LeftOut, got.Offset, s.Size, got.End)
	}
	tr, err := f.a.reader.Read(context.Background(), node.TranscriptQuery{SessionID: testSession, Cwd: testCwd})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range got.Said {
		i := slices.IndexFunc(tr.Records, func(r model.Record) bool { return r.ID == m.Record })
		if i < 0 || tr.Records[i].Text != m.Text || !tr.Records[i].At.Equal(m.At) || tr.Records[i].Kind != m.Kind {
			t.Errorf("%s isn't the transcript's record of that id", m.Record)
		}
	}
}

// Reading goes on from where it stopped: at the last whole line, a line being
// written waiting for its end, and a copy's stream reads the same.
func TestReadSaidGoesOn(t *testing.T) {
	const first, second = `{"type":"user","message":{"role":"user","content":"first words"},"cwd":"/w","entrypoint":"cli"}` + "\n",
		`{"type":"user","message":{"role":"user","content":"second words"},"cwd":"/w/elsewhere","entrypoint":"cli"}` + "\n"
	f := newSaidFixture(t, first, second[:40])
	got, _ := f.said(f.spoken(), 0)
	if want := []string{"prompt: first words"}; !slices.Equal(saidBriefs(got.Said), want) || got.Offset != int64(len(first)) || got.Folder != "/w" {
		t.Fatalf("said %q to %d in %q", saidBriefs(got.Said), got.Offset, got.Folder)
	}
	writeLines(t, f.path, second[40:])
	more, _ := f.said(f.spoken(), got.Offset)
	if want := []string{"prompt: second words"}; !slices.Equal(saidBriefs(more.Said), want) || more.Folder != "" {
		t.Errorf("then said %q, folder %q; want %q and the folder it began in kept", saidBriefs(more.Said), more.Folder, want)
	}
	parts, take := joined()
	if err := f.a.ReadSaidCopy(context.Background(), strings.NewReader(first+second), got.Offset, take); err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(parts.all.Said, more.Said, func(a, b harness.Said) bool { return a == b }) || parts.all.Offset != more.Offset {
		t.Errorf("a copy says %+v, the transcript %+v", parts.all, more)
	}
	if err := f.a.ReadSaidCopy(context.Background(), strings.NewReader(first), 1<<20, take); err == nil {
		t.Error("a copy shorter than what was read of it reads well")
	}
}

// A title the user gave wins over Claude's whatever their order, and a move
// says where the conversation is now.
func TestReadSaidTitles(t *testing.T) {
	f := newSaidFixture(
		t,
		`{"type":"user","message":{"role":"user","content":"hi"},"cwd":"/w","entrypoint":"cli"}`+"\n",
		`{"type":"custom-title","customTitle":"mine","sessionId":"s"}`+"\n",
		`{"type":"ai-title","aiTitle":"one","sessionId":"s"}`+"\n",
		`{"type":"ai-title","aiTitle":"two","sessionId":"s"}`+"\n",
		`{"type":"relocated","relocatedCwd":"/moved","sessionId":"s"}`+"\n",
		`{"type":"user","message":{"role":"user","content":"a text of {\"type\":\"ai-title\",\"aiTitle\":\"no\"}"},"cwd":"/w"}`+"\n",
	)
	got, _ := f.said(f.spoken(), 0)
	if got.Title != "two" || got.Named != "mine" || got.Folder != "/moved" || len(got.Said) != 2 {
		t.Errorf("title %q, named %q, folder %q, %d said", got.Title, got.Named, got.Folder, len(got.Said))
	}
}

// A claude -p conversation is left out, whatever it says.
func TestReadSaidLeavesOutPrint(t *testing.T) {
	f := newSaidFixture(
		t,
		`{"type":"mode","mode":"normal"}`+"\n",
		`{"type":"user","message":{"role":"user","content":"scripted"},"cwd":"/w","entrypoint":"sdk-cli"}`+"\n",
		`{"type":"user","message":{"role":"user","content":"more"},"cwd":"/w","entrypoint":"sdk-cli"}`+"\n",
	)
	if got, n := f.said(f.spoken(), 0); !got.LeftOut || len(got.Said) != 0 || n != 1 {
		t.Errorf("%+v in %d parts, want it left out", got, n)
	}
}

// A conversation is where its first cwd says, however far in: read up to there
// it says nothing of where, a move before it included, and from its start again
// what it is.
func TestReadSaidBeforeTheFirstFolder(t *testing.T) {
	const opening = `{"type":"mode","mode":"normal"}` + "\n" + `{"type":"relocated","relocatedCwd":"/moved","sessionId":"s"}` + "\n"
	for _, entrypoint := range []string{"cli", "sdk-cli"} {
		f := newSaidFixture(t, opening)
		if got, _ := f.said(f.spoken(), 0); got.Folder != "" || got.LeftOut || got.Offset != int64(len(opening)) {
			t.Errorf("%s, its opening lines alone: %+v", entrypoint, got)
		}
		writeLines(t, f.path, `{"type":"user","message":{"role":"user","content":"hi"},"cwd":"/w","entrypoint":"`+entrypoint+`"}`+"\n")
		if got, _ := f.said(f.spoken(), 0); got.Folder != "/w" || got.LeftOut != (entrypoint == "sdk-cli") {
			t.Errorf("%s: %+v", entrypoint, got)
		}
	}
}

// A message is indexed whole past what the transcript view shows of it, but
// for images alone, a line longer than attn reads, and one that isn't JSON.
func TestReadSaidLongAndOdd(t *testing.T) {
	long := strings.Repeat("word ", recordRunes) + "needle"
	f := newSaidFixture(
		t,
		`{"type":"user","message":{"role":"user","content":`+quoted(t, long)+`},"cwd":"/w"}`+"\n",
		`{"type":"user","message":{"role":"user","content":[{"type":"image","source":{}}]},"cwd":"/w"}`+"\n",
		`{"type":"user","message":{"role":"user","content":`+quoted(t, strings.Repeat("x ", decodeBytes))+`},"cwd":"/w"}`+"\n",
		`{"type":"user","message":{"role":"user","content":"torn`+"\n",
		assistantLine(t, `[{"type":"text","text":"the end"}]`, false),
	)
	got, _ := f.said(f.spoken(), 0)
	if len(got.Said) != 2 || got.Said[0].Text != long || got.Said[1].Text != "the end" {
		t.Errorf("%d said, the first of %d bytes, want %d", len(got.Said), len(got.Said[0].Text), len(long))
	}
}

// A long conversation comes in parts, none much over what one may hold, each
// ending where the next begins; and stopping take stops the read.
func TestReadSaidInParts(t *testing.T) {
	const messages = 3*partMessages + 7
	lines := make([]string, messages)
	for i := range lines {
		lines[i] = fmt.Sprintf(`{"type":"user","message":{"role":"user","content":"message %d"},"cwd":"/w"}`+"\n", i)
	}
	f := newSaidFixture(t, lines...)
	s := f.spoken()
	got, n := f.said(s, 0)
	if len(got.Said) != messages || n != 4 || got.Offset != s.Size {
		t.Errorf("%d said in %d parts to %d, want %d in 4 to %d", len(got.Said), n, got.Offset, messages, s.Size)
	}
	stop := errors.New("stop")
	var first harness.SaidPart
	if err := f.a.ReadSaid(context.Background(), s, 0, func(p harness.SaidPart) error { first = p; return stop }); !errors.Is(err, stop) {
		t.Errorf("stopped with %v", err)
	}
	if first.End || len(first.Said) != partMessages {
		t.Errorf("the first part holds %d, end %v", len(first.Said), first.End)
	}
	if rest, _ := f.said(s, first.Offset); len(rest.Said) != messages-partMessages || rest.Said[0].Text != fmt.Sprintf("message %d", partMessages) {
		t.Errorf("going on from the first part: %d said, from %q", len(rest.Said), rest.Said[0].Text)
	}
}

// A subagent says its report alone: its last handback, else a workflow's
// result's summary, else its last words, though they come after a report.
func TestReadSaidReports(t *testing.T) {
	call := func(tool, input string) string {
		return assistantLine(t, `[{"type":"tool_use","id":"toolu_1","name":"`+tool+`","input":`+input+`}]`, true)
	}
	words := func(s string) string { return assistantLine(t, `[{"type":"text","text":"`+s+`"}]`, true) }
	prompt := `{"type":"user","isSidechain":true,"message":{"role":"user","content":"look into it"},"cwd":"/w"}` + "\n"
	padding := call("Bash", `{"command":"`+strings.Repeat("x", reportTail)+`"}`)
	for _, tt := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"a handback", []string{prompt, words("looking"), call(toolHandback, `{"message":"the report"}`)}, "the report"},
		{"its last", []string{call(toolHandback, `{"message":"early"}`), prompt, call(toolHandback, `{"message":"late"}`)}, "late"},
		{"words after it", []string{prompt, call(toolHandback, `{"message":"the report"}`), words("bye")}, "the report"},
		{"a workflow's", []string{prompt, words("looking"), call(toolStructured, `{"summary":"all well","files":["a"]}`)}, "all well"},
		{"a result with no summary", []string{prompt, words("looking"), call(toolStructured, `{"verdict":"ok"}`)}, "looking"},
		{"words alone", []string{prompt, words("one"), words("two")}, "two"},
		{"past its work", []string{prompt, words("one"), padding, call(toolHandback, `{"message":"the report"}`)}, "the report"},
		{"nothing said", []string{prompt, call("Bash", `{"command":"ls"}`)}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newSaidFixture(t, prompt)
			dir := filepath.Join(strings.TrimSuffix(f.path, ".jsonl"), "subagents")
			writeLines(t, filepath.Join(dir, "agent-a1.jsonl"), tt.lines...)
			subs, err := f.a.Subagents(f.spoken())
			if err != nil || len(subs) != 1 || subs[0].Session != testSession || subs[0].Item != "a1" {
				t.Fatalf("subagents %+v, %v", subs, err)
			}
			got, _ := f.said(subs[0], 0)
			var text string
			if len(got.Said) == 1 {
				text = got.Said[0].Text
			}
			if text != tt.want || len(got.Said) > 1 || got.Offset != subs[0].Size {
				t.Errorf("said %q to %d of %d, want %q", saidBriefs(got.Said), got.Offset, subs[0].Size, tt.want)
			}
		})
	}
}

// Conversations are the transcripts named by a session's id, subagents those
// beside one, each a regular file; none is no error.
func TestListSpoken(t *testing.T) {
	a, main := tokenFixture(t)
	writeLines(t, filepath.Join(filepath.Dir(main), "notes.jsonl"), "{}\n")
	if err := os.Symlink(main, filepath.Join(filepath.Dir(main), "00000000-0000-4000-8000-0000000000e2.jsonl")); err != nil {
		t.Fatal(err)
	}
	all, err := a.Conversations()
	if err != nil || len(all) != 1 || all[0].Path != main {
		t.Fatalf("conversations %+v, %v", all, err)
	}
	subs, err := a.Subagents(all[0])
	if err != nil {
		t.Fatal(err)
	}
	items := make([]string, 0, len(subs))
	for _, s := range subs {
		items = append(items, s.Item)
	}
	if want := []string{"a1", "b2", "w1"}; !slices.Equal(items, want) {
		t.Errorf("subagents %q, want %q", items, want)
	}
	if none, err := adapterWith(t, func(c *Config) { c.ConfigDir = t.TempDir() }).Conversations(); err != nil || none != nil {
		t.Errorf("without a projects folder: %v, %v", none, err)
	}
}

// A file replaced or cut short since it was listed isn't read, and one deleted
// says so; no error names the path.
func TestReadSaidRefusesAnotherFile(t *testing.T) {
	const line = `{"type":"user","message":{"role":"user","content":"hi"},"cwd":"/w"}` + "\n"
	f := newSaidFixture(t, line, line)
	s := f.spoken()
	read := func(s harness.Spoken, from int64) error {
		return f.a.ReadSaid(context.Background(), s, from, func(harness.SaidPart) error { return nil })
	}
	if err := os.Truncate(f.path, int64(len(line))); err != nil {
		t.Fatal(err)
	}
	if err := read(s, s.Size); !errors.Is(err, harness.ErrPlaceNotOfFile) {
		t.Errorf("cut short: %v", err)
	}
	other := s
	other.Inode++
	if err := read(other, 0); !errors.Is(err, harness.ErrPlaceNotOfFile) {
		t.Errorf("replaced: %v", err)
	}
	if err := os.Remove(f.path); err != nil {
		t.Fatal(err)
	}
	if err := read(s, 0); !errors.Is(err, fs.ErrNotExist) || strings.Contains(err.Error(), "projects") {
		t.Errorf("deleted: %v", err)
	}
}

// Reading a line reuses one buffer whatever the line's length, and visits only
// whole ones.
func TestEachLine(t *testing.T) {
	huge := bytes.Repeat([]byte("y"), 3*decodeBytes)
	in := append([]byte("one\n\n"), append(huge, []byte("\ntwo\nunfinished")...)...)
	var got []string
	err := eachLine(context.Background(), bytes.NewReader(in), 100, func(line []byte, start, size int64) error {
		got = append(got, fmt.Sprintf("%d+%d:%d", start, size, len(line)))
		return nil
	})
	want := []string{"100+3:3", "104+0:0", fmt.Sprintf("105+%d:%d", len(huge), decodeBytes), fmt.Sprintf("%d+3:3", 106+len(huge))}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("lines %q, %v; want %q", got, err, want)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := eachLine(ctx, strings.NewReader("a\n"), 0, func([]byte, int64, int64) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
	if err := eachLine(context.Background(), io.MultiReader(strings.NewReader("a\n"), failing{}), 0, func([]byte, int64, int64) error { return nil }); err == nil {
		t.Error("a failing read reads well")
	}
}

type failing struct{}

func (failing) Read([]byte) (int, error) { return 0, errors.New("disk error") }
