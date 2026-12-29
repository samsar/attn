package claude

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/samsar/attn/internal/gitcommit"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

// Facts are what a conversation says since the user last looked, without
// a model: the first prompt, the last one and Claude's last words, whenever they came, and
// since then its tool calls, the files they edited and commits they made
// (from the calls' inputs), and the pull requests it linked (from Claude's
// pr-link records). Never what a tool returned, only whether it failed. The
// transcript is walked back from its end, within scanBytes.
//
// As of Claude Code 2.1.304, a pr-link record ({"type":"pr-link",
// "prNumber", "prRepository", "prUrl", "sessionId", "timestamp"}) is
// written when a conversation learns of a pull request (usually just after
// gh pr create), then again on most turns, so a pull request is new since
// the user looked if the first of its records the walk reads is. A recap
// ({"type":"system","subtype":"away_summary","content","timestamp",…},
// subtype within the line's first hundred bytes as of 2.1.305) is a few
// hundred characters of Claude's summary, written as the user returns; the
// newest one the walk reaches is the conversation's recap. The walk doesn't
// go further back to find one.

const (
	// factItems caps the names a fact lists, keeping the newest.
	factItems = 5
	// recapRunes caps a recap's text.
	recapRunes = 1000
	// recapNote is what Claude Code ends each recap with, no part of what it says.
	recapNote = "(turn off recaps in /config)"
	// firstBytes is how far into a transcript its first prompt is looked for.
	firstBytes = 1 << 20
	// maxFactsReads caps the cached facts reads, one per conversation.
	maxFactsReads = 64
)

// factsRead is a cached read of a conversation's facts: the transcript read
// (file and size), since, and the result. Transcripts are append-only, so
// the same file at the same size gives the same result.
type factsRead struct {
	file  uint64
	size  int64
	since time.Time
	facts model.Facts
}

// editTools are the Claude Code tools that edit the file named in their
// input.
var editTools = map[string]bool{"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true}

// prLinkStart begins a pr-link record's line, and recapMark appears in the
// head of a recap's.
var (
	prLinkStart = []byte(`{"type":"pr-link"`)
	recapMark   = []byte(`"subtype":"away_summary"`)
)

type recapLine struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	Content   string `json:"content"`
	Timestamp string `json:"timestamp"`
}

type prLinkLine struct {
	Number     int    `json:"prNumber"`
	Repository string `json:"prRepository"`
	URL        string `json:"prUrl"`
	Timestamp  string `json:"timestamp"`
}

// bashLine is what a response's line says of its Bash calls: each call's
// id and command.
type bashLine struct {
	Message struct {
		Content []struct {
			Type  string `json:"type"`
			ID    string `json:"id"`
			Name  string `json:"name"`
			Input struct {
				Command string `json:"command"`
			} `json:"input"`
		} `json:"content"`
	} `json:"message"`
}

// Facts returns what conversation q's transcript says since q.Since,
// walking back from its end, or the cached result while the transcript
// hasn't grown, so a view that rereads as it watches walks nothing new.
func (t *TranscriptReader) Facts(ctx context.Context, q node.FactsQuery) (model.Facts, error) {
	out := model.Facts{
		SessionID: q.SessionID, Since: q.Since,
		ToolCalls: model.Fact{From: model.FromTranscript}, Files: model.Fact{From: model.FromTranscript},
		Commits: model.Fact{From: model.FromTranscript}, PRs: &model.Fact{From: model.FromPRLink},
	}
	if !sessionIDShape.MatchString(q.SessionID) {
		out.Missing = true
		return out, nil
	}
	path, err := t.conversation(q.Cwd, q.SessionID)
	if err != nil || path == "" {
		out.Missing = true
		return out, pathless(err)
	}
	tf, err := openTranscript(path, modeConversation)
	if errors.Is(err, fs.ErrNotExist) {
		t.forget(q.SessionID)
		out.Missing = true
		return out, nil
	}
	if err != nil {
		return out, pathless(err)
	}
	defer tf.close()
	if kept, ok := t.keptFacts(q.SessionID, tf, q.Since); ok {
		return kept, nil
	}
	end, err := tf.complete(0)
	if err != nil {
		return out, pathless(err)
	}
	w := newFactWalk(q.Since)
	stopped := end
	err = tf.lines(end, true, func(start, stop int64) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		stopped = start
		if err := w.line(tf, start, stop); err != nil {
			return false, err
		}
		if w.passed && w.passedAt == 0 {
			w.passedAt = stop
		}
		return !w.done(start) && end-start < scanBytes, nil
	})
	if err != nil {
		return out, pathless(err)
	}
	w.fill(&out)
	if out.First, err = tf.firstPrompt(ctx); err != nil {
		return out, pathless(err)
	}
	out.Partial = !w.passed && stopped > 0
	t.keepFacts(q.SessionID, factsRead{file: tf.id, size: tf.size, since: q.Since, facts: out})
	return copyFacts(out), nil
}

// firstPrompt is the conversation's first prompt but for commands alone (/clear), which
// say nothing of what it is for; nil when it isn't within firstBytes of the beginning.
func (tf *transcriptFile) firstPrompt(ctx context.Context) (*model.Fact, error) {
	var first *model.Fact
	err := tf.lines(0, false, func(start, stop int64) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		e, err := tf.entries(start, stop)
		if err != nil {
			return false, err
		}
		if i := slices.IndexFunc(e.records, func(r model.Record) bool { return r.Kind == model.RecordPrompt && !bareCommand(r.Text) }); i >= 0 {
			first = harness.PromptFact(e.records[i].Text, e.records[i].At)
		}
		return first == nil && stop < firstBytes, nil
	})
	return first, err
}

// bareCommand reports whether a prompt is a slash command with nothing after it.
func bareCommand(s string) bool {
	return strings.HasPrefix(s, "/") && len(strings.Fields(s)) == 1
}

// keptFacts returns a copy of the cached facts of sessionID if they were
// read from tf as it is now (same file, same size) with the same since.
func (t *TranscriptReader) keptFacts(sessionID string, tf *transcriptFile, since time.Time) (model.Facts, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	r, ok := t.facts[sessionID]
	if !ok || tf.id == 0 || r.file != tf.id || r.size != tf.size || !r.since.Equal(since) {
		return model.Facts{}, false
	}
	return copyFacts(r.facts), true
}

func (t *TranscriptReader) keepFacts(sessionID string, r factsRead) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.facts[sessionID]; !ok && len(t.facts) >= maxFactsReads {
		clear(t.facts)
	}
	t.facts[sessionID] = r
}

// copyFacts deep-copies f: cached facts are returned again to callers that
// may modify them.
func copyFacts(f model.Facts) model.Facts {
	for _, said := range []**model.Fact{&f.First, &f.Prompt, &f.Words, &f.Recap} {
		if *said != nil {
			c := **said
			*said = &c
		}
	}
	for _, fact := range []*model.Fact{&f.ToolCalls, &f.Files, &f.Commits} {
		fact.Items = slices.Clone(fact.Items)
	}
	if f.PRs != nil {
		prs := *f.PRs
		prs.Items = slices.Clone(prs.Items)
		f.PRs = &prs
	}
	return f
}

// factWalk is the state of a walk back through a transcript: what it
// counts since since, and the newest prompt and words whenever.
type factWalk struct {
	since time.Time
	// passed: the walk read a record from before since, so everything earlier
	// is too; passedAt is where that record's line ends.
	passed   bool
	passedAt int64
	prompt   *model.Fact
	words    *model.Fact
	recap    *model.Fact
	calls    model.Fact
	// files and commits are newest first, files listed once each.
	files, commits []string
	filesAt        time.Time
	commitsAt      time.Time
	// failed says, by call, whether each tool result failed or was too long to
	// tell (TooLong). Results come after their calls, so a backward walk reads
	// them first. Nothing else of a result is kept.
	failed map[string]bool
	// prs are the pull requests linked, by URL, each with the earliest record
	// read so far (the walk goes back) and its time.
	prs map[string]prLinked
}

// prLinked is a linked pull request: its name (owner/repo and number), and
// when the earliest record of it the walk read was written.
type prLinked struct {
	name string
	at   time.Time
}

func newFactWalk(since time.Time) *factWalk {
	return &factWalk{since: since, failed: map[string]bool{}, prs: map[string]prLinked{}}
}

// done reports whether the walk, at start, has read all it needs: back past
// since, the last prompt and words found, and pull requests looked for as
// far as callReach before since. Claude relinks them on most turns, so one
// linked before since was most likely relinked just before it.
func (w *factWalk) done(start int64) bool {
	if !w.passed || w.prompt == nil || w.words == nil {
		return false
	}
	if w.passedAt-start >= callReach {
		return true
	}
	for _, pr := range w.prs {
		if w.linkedSince(pr) {
			return false
		}
	}
	return true
}

// linkedSince reports whether the earliest record of pr the walk read is
// from since or later, or undated.
func (w *factWalk) linkedSince(pr prLinked) bool { return pr.at.IsZero() || !pr.at.Before(w.since) }

// line reads the transcript's line [start, stop).
func (w *factWalk) line(tf *transcriptFile, start, stop int64) error {
	prefix, err := tf.read(start, min(stop-start, prefixBytes))
	if err != nil {
		return err
	}
	switch {
	case bytes.HasPrefix(prefix, prLinkStart):
		return w.prLink(tf, start, stop)
	case w.recap == nil && bytes.Contains(prefix, recapMark):
		return w.recapOf(tf, start, stop)
	}
	e, err := tf.entries(start, stop)
	if err != nil {
		return err
	}
	for id, res := range e.results {
		w.failed[id] = res.Error || res.TooLong
	}
	// The line's Bash commands, decoded whole once it holds a call: a record
	// keeps only a command's first line, which may not show that it commits or
	// with what message.
	var commands map[string]string
	for i, r := range slices.Backward(e.records) {
		if r.Kind == model.RecordTool && r.Tool.Name == "Bash" && commands == nil {
			if commands, err = bashCommands(tf, start, stop); err != nil {
				return err
			}
		}
		if r.Kind == model.RecordText && w.words == nil {
			text, err := wholeText(tf, start, stop, i, r)
			if err != nil {
				return err
			}
			w.words = harness.WordsFact(text, r.At)
		}
		w.record(r, e.callIDs[i], commands)
	}
	return nil
}

// wholeText is the text of r, the line [start, stop)'s record i, which itself
// may hold only how it begins.
func wholeText(tf *transcriptFile, start, stop int64, i int, r model.Record) (string, error) {
	if !r.Cut {
		return r.Text, nil
	}
	e, _, err := tf.whole(start, stop)
	if err != nil || i >= len(e.whole) {
		return r.Text, err
	}
	return e.whole[i].Text, nil
}

// record takes in r, read walking back, with its tool call's id; commands
// are the line's Bash commands by call, when it holds one that may commit.
func (w *factWalk) record(r model.Record, callID string, commands map[string]string) {
	if !r.At.IsZero() && r.At.Before(w.since) {
		w.passed = true
	}
	if r.Kind == model.RecordPrompt && w.prompt == nil {
		w.prompt = harness.PromptFact(r.Text, r.At)
	}
	if w.passed || r.Kind != model.RecordTool {
		return
	}
	w.calls.Count++
	w.calls.At = latest(w.calls.At, r.At)
	switch {
	case editTools[r.Tool.Name] && r.Tool.Input != "":
		if !slices.Contains(w.files, r.Tool.Input) {
			w.files = append(w.files, r.Tool.Input)
		}
		w.filesAt = latest(w.filesAt, r.At)
	case r.Tool.Name == "Bash":
		failed, answered := w.failed[callID]
		msg, commits := gitcommit.Message(commands[callID])
		if commits && answered && !failed {
			w.commits = append(w.commits, cmp.Or(msg, "(no message on its command line)"))
			w.commitsAt = latest(w.commitsAt, r.At)
		}
	}
}

// prLink takes in the pr-link record [start, stop).
func (w *factWalk) prLink(tf *transcriptFile, start, stop int64) error {
	if stop-start > peekBytes {
		return nil // longer than any Claude record: skip it
	}
	b, err := tf.read(start, stop-start)
	if err != nil {
		return err
	}
	w.linked(b)
	return nil
}

// recapOf takes in the recap [start, stop), skipping one it can't read.
func (w *factWalk) recapOf(tf *transcriptFile, start, stop int64) error {
	if stop-start > peekBytes {
		return nil // longer than any Claude recap: skip it
	}
	b, err := tf.read(start, stop-start)
	if err != nil {
		return err
	}
	w.recapped(b)
	return nil
}

// recapped takes in a recap's line, skipping one it can't read, as the
// parser skips any unreadable record.
func (w *factWalk) recapped(line []byte) {
	var r recapLine
	if json.Unmarshal(line, &r) != nil || r.Type != "system" || r.Subtype != "away_summary" {
		return
	}
	if text, _ := textutil.Text(strings.TrimSuffix(strings.TrimSpace(r.Content), recapNote), recapRunes); text != "" {
		w.recap = &model.Fact{Text: text, At: parseTime(r.Timestamp), From: model.FromRecap}
	}
}

// linked takes in a pr-link record's line, skipping one it can't read, as
// the parser skips any unreadable record.
func (w *factWalk) linked(line []byte) {
	var l prLinkLine
	if json.Unmarshal(line, &l) != nil || l.URL == "" {
		return
	}
	at := parseTime(l.Timestamp)
	if !at.IsZero() && at.Before(w.since) {
		w.passed = true
	}
	name := textutil.Clean(l.URL, 0)
	if l.Repository != "" && l.Number > 0 {
		name = textutil.Clean(l.Repository, 0) + "#" + strconv.Itoa(l.Number)
	}
	w.prs[l.URL] = prLinked{name: name, at: at}
}

// fill writes what the walk read into out.
func (w *factWalk) fill(out *model.Facts) {
	out.Prompt, out.Words, out.Recap = w.prompt, w.words, w.recap
	out.ToolCalls.Count, out.ToolCalls.At = w.calls.Count, w.calls.At
	out.Files.Count, out.Files.Items, out.Files.At = len(w.files), w.files[:min(len(w.files), factItems)], w.filesAt
	out.Commits.Count, out.Commits.Items, out.Commits.At = len(w.commits), w.commits[:min(len(w.commits), factItems)], w.commitsAt
	var linked []prLinked
	for _, pr := range w.prs {
		if w.linkedSince(pr) {
			linked = append(linked, pr)
		}
	}
	slices.SortFunc(linked, func(a, b prLinked) int { return cmp.Or(b.at.Compare(a.at), strings.Compare(a.name, b.name)) })
	out.PRs.Count = len(linked)
	for _, pr := range linked[:min(len(linked), factItems)] {
		out.PRs.Items = append(out.PRs.Items, pr.name)
	}
	if len(linked) > 0 {
		out.PRs.At = linked[0].at
	}
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// bashCommands returns the Bash commands of the response line [start,
// stop) by call; none for a line too long to decode, since no committing
// call is that long.
func bashCommands(tf *transcriptFile, start, stop int64) (map[string]string, error) {
	if stop-start > decodeBytes {
		return map[string]string{}, nil
	}
	b, err := tf.read(start, stop-start)
	if err != nil {
		return nil, err
	}
	return commandsOf(b), nil
}

// commandsOf returns the Bash commands of a response's line by call; none
// for an unreadable line.
func commandsOf(line []byte) map[string]string {
	out := map[string]string{}
	var l bashLine
	if json.Unmarshal(line, &l) != nil {
		return out
	}
	for _, c := range l.Message.Content {
		if c.Type == "tool_use" && c.Name == "Bash" {
			out[c.ID] = c.Input.Command
		}
	}
	return out
}
