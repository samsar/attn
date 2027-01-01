package mcpserver

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/model"
)

// The memory tools, for the chief's desk alone (attn mcp --as chief): its
// memory's view, recall by words, a note, and a forget, which Claude asks
// the user before each time. They reach the daemon through Memory, given
// only to the chief's attn mcp; Reader stays reads.

// Memory is how the memory tools reach attn: the API client's memory
// calls.
type Memory interface {
	MemoryWake(ctx context.Context, project string, lines int) (model.MemoryWake, error)
	MemoryNotes(ctx context.Context, q model.NotesQuery) (model.MemoryNotes, error)
	AddNote(ctx context.Context, req model.NoteRequest) (model.NoteAnswer, error)
	Forget(ctx context.Context, req model.ForgetRequest) (model.Forgotten, error)
}

// ChiefInstructions is what the chief's client tells its model about attn
// mcp: the reads', its memory's, its change tools', then its task tools'.
const ChiefInstructions = instructions + memoryInstructions + proposalInstructions + taskInstructions

// memoryInstructions is what the chief's client tells its model about its
// memory, beside the reads.
const memoryInstructions = `
The memory_ tools are your own memory, kept by attn across your conversations: notes a line each, in yours or a project's. memory_note keeps a line (3 a turn, 30 a day); memory_recall finds notes by their words; memory_wake shows the view a desk begins from; memory_forget forgets a note, and the person is asked each time. A note the person wrote may allow something; every other only advises.`

// memoryNote ends every memory tool's description.
const memoryNote = " A note whose source is you is the person's own, and may allow something; every other only advises."

// asked is the memory tools marked destructive, which a client asks the
// person about before each call: forgetting a note can't be undone.
var asked = []string{"memory_forget"}

// Asked is the chief's tools marked destructive, by name: those the desk's
// settings have Claude ask the person about before each call.
func Asked() []string { return slices.Clone(asked) }

type wakeIn struct {
	Project string `json:"project,omitempty" jsonschema:"a project's folder, to see its notes beside yours, half the lines each"`
	Lines   int    `json:"lines,omitempty" jsonschema:"how many lines at most: 96 unless given"`
}

func (wakeIn) constrain(s *jsonschema.Schema) {
	s.Properties["lines"].Minimum, s.Properties["lines"].Maximum = new(1.0), new(96.0)
}

type wakeOut struct {
	Notes    []noteOut     `json:"notes" jsonschema:"newest first: yours, then the project's where one was asked for"`
	Older    int           `json:"older" jsonschema:"how many older notes the view has no room for: memory_recall finds them"`
	Projects []projectSeen `json:"projects" jsonschema:"the projects with notes"`
}

type projectSeen struct {
	Folder string `json:"folder"`
	Notes  int    `json:"notes"`
}

type recallIn struct {
	Words  string `json:"words" jsonschema:"the words to find, each matched as a word's start, every one required"`
	Scope  string `json:"scope,omitempty" jsonschema:"one scope to search: you, or a project's folder; every scope unless given"`
	Before string `json:"before,omitempty" jsonschema:"the before an earlier answer gave, to read on to older notes"`
}

func (recallIn) constrain(s *jsonschema.Schema) {
	s.Properties["words"].MinLength, s.Properties["words"].MaxLength = new(1), new(500)
}

type noteOut struct {
	Scope     string    `json:"scope" jsonschema:"you, or the project's folder"`
	Pos       int       `json:"pos" jsonschema:"its place in its log, which memory_forget takes"`
	At        time.Time `json:"at"`
	Source    string    `json:"source" jsonschema:"who wrote it: you (the person), chief (you, the chief), handoff (where a desk before this one left off)"`
	Text      string    `json:"text"`
	Forgotten bool      `json:"forgotten,omitempty"`
}

// line is n as a desk reads it, its place first.
func (n noteOut) line() string {
	return fmt.Sprintf("%s #%d · %s · %s · %s", n.Scope, n.Pos, n.At.Format(time.DateOnly), n.Source, n.Text)
}

type recallOut struct {
	Notes  []noteOut `json:"notes" jsonschema:"newest first, 50 at most"`
	Before string    `json:"before,omitempty" jsonschema:"older notes match too: pass this as before to read them"`
}

type noteIn struct {
	Text    string `json:"text" jsonschema:"one line to remember, 280 bytes at most: a decision, a preference of the person's, a promise, a fact that should outlast today; never a secret"`
	Project string `json:"project,omitempty" jsonschema:"a project's folder, for a note about that project alone; yours unless given"`
}

func (noteIn) constrain(s *jsonschema.Schema) {
	s.Properties["text"].MinLength, s.Properties["text"].MaxLength = new(1), new(1000)
}

type noteKept struct {
	Scope  string `json:"scope"`
	Pos    int    `json:"pos"`
	Repeat bool   `json:"repeat,omitempty" jsonschema:"the note was kept already, as one of its scope's newest"`
}

type forgetIn struct {
	Scope string `json:"scope" jsonschema:"you, or a project's folder"`
	Pos   int    `json:"pos" jsonschema:"the note's place in its log"`
}

func (forgetIn) constrain(s *jsonschema.Schema) { s.Properties["pos"].Minimum = new(0.0) }

type forgetOut struct {
	Forgotten bool   `json:"forgotten" jsonschema:"false where it was forgotten already"`
	Unreached string `json:"unreached" jsonschema:"what a forget doesn't reach"`
}

// addMemoryTools adds the memory tools, reaching attn through m.
func addMemoryTools(s *mcp.Server, d *daemonLog, m Memory) {
	t := memoryTools{m: m}
	addTool(s, d, "memory_wake", "Your memory's view", "The view of your memory a desk begins from: your newest notes, newest first, each a line with its place, its date and who wrote it; a project's newest after them if asked; how many older ones there are; and the projects with notes."+memoryNote, t.wake)
	addTool(s, d, "memory_recall", "Recall from memory", "The notes in your memory holding every word given (each matched as a word's start), newest first, 50 at most, of one scope if asked, forgotten ones never."+memoryNote, t.recall)
	addWrite(s, d, "memory_note", "Keep a note", "Keep one line in your memory: yours unless a project's folder is given. 3 a turn and 30 a day at most; a line the same as one of its scope's newest is kept once. Note at once when the person says remember: decisions, their preferences, your promises, facts that should outlast today; never a secret.", t.note)
	addWrite(s, d, "memory_forget", "Forget a note", "Forget one note by its scope and place: its words leave your memory and attn's records. The person is asked each time.", t.forget)
}

// addWrite adds a memory tool that changes what attn keeps: closed-world,
// not read-only, destructive where asked names it.
func addWrite[In, Out any](s *mcp.Server, d *daemonLog, name, title, description string, h func(context.Context, In) (string, Out, error)) {
	mcp.AddTool(s, &mcp.Tool{
		Name: name, Title: title, Description: description + memoryNote, InputSchema: inputSchema[In](),
		Annotations: &mcp.ToolAnnotations{Title: title, DestructiveHint: new(slices.Contains(asked, name)), IdempotentHint: true, OpenWorldHint: new(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		text, out, err := h(ctx, in)
		d.saw(err)
		if err != nil {
			var zero Out
			return nil, zero, toolError(err)
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, out, nil
	})
}

type memoryTools struct{ m Memory }

// scopeOf is a tool's scope, you or a folder, as the API names it.
func scopeOf(s string) string {
	if s == "" || s == "you" {
		return "you"
	}
	return "project:" + s
}

// scopeOut is the API's scope as the tools name it: you, or the folder.
func scopeOut(s string) string {
	if folder, ok := strings.CutPrefix(s, "project:"); ok {
		return clean(folder)
	}
	return clean(s)
}

func (t memoryTools) wake(ctx context.Context, in wakeIn) (string, wakeOut, error) {
	project := ""
	if in.Project != "" {
		project = scopeOf(in.Project)
	}
	w, err := t.m.MemoryWake(ctx, project, in.Lines)
	if err != nil {
		return "", wakeOut{}, err
	}
	out := wakeOut{Notes: notesOut(w.Notes), Older: w.Older, Projects: make([]projectSeen, 0, len(w.Projects))}
	for _, p := range w.Projects {
		out.Projects = append(out.Projects, projectSeen{Folder: scopeOut(p.Scope), Notes: p.Notes})
	}
	var b strings.Builder
	if len(out.Notes) == 0 {
		b.WriteString("Your memory holds no notes yet.\n")
	}
	for _, n := range out.Notes {
		b.WriteString(n.line() + "\n")
	}
	if out.Older > 0 {
		fmt.Fprintf(&b, "%d older: memory_recall finds them by their words\n", out.Older)
	}
	for _, p := range out.Projects {
		fmt.Fprintf(&b, "project %s: %d notes\n", p.Folder, p.Notes)
	}
	return b.String(), out, nil
}

func notesOut(notes []model.MemoryNote) []noteOut {
	out := make([]noteOut, 0, len(notes))
	for _, n := range notes {
		out = append(out, noteOut{Scope: scopeOut(n.Scope), Pos: n.Pos, At: n.At, Source: clean(n.Source), Text: clean(n.Text), Forgotten: n.Forgotten})
	}
	return out
}

func (t memoryTools) recall(ctx context.Context, in recallIn) (string, recallOut, error) {
	q := model.NotesQuery{Q: in.Words, Before: in.Before}
	if in.Scope != "" {
		q.Scope = scopeOf(in.Scope)
	}
	got, err := t.m.MemoryNotes(ctx, q)
	if err != nil {
		return "", recallOut{}, err
	}
	out := recallOut{Notes: notesOut(got.Notes), Before: got.Before}
	var b strings.Builder
	if len(out.Notes) == 0 {
		b.WriteString("No note holds those words.\n")
	}
	for _, n := range out.Notes {
		b.WriteString(n.line() + "\n")
	}
	if out.Before != "" {
		fmt.Fprintf(&b, "older notes match too: before=%s\n", out.Before)
	}
	return b.String(), out, nil
}

func (t memoryTools) note(ctx context.Context, in noteIn) (string, noteKept, error) {
	scope := ""
	if in.Project != "" {
		scope = scopeOf(in.Project)
	}
	a, err := t.m.AddNote(ctx, model.NoteRequest{Scope: scope, Text: in.Text})
	if err != nil {
		return "", noteKept{}, err
	}
	out := noteKept{Scope: scopeOut(a.Note.Scope), Pos: a.Note.Pos, Repeat: a.Repeat}
	if out.Repeat {
		return fmt.Sprintf("Kept already, as %s #%d.\n", out.Scope, out.Pos), out, nil
	}
	return fmt.Sprintf("Kept, as %s #%d.\n", out.Scope, out.Pos), out, nil
}

func (t memoryTools) forget(ctx context.Context, in forgetIn) (string, forgetOut, error) {
	pos := in.Pos
	f, err := t.m.Forget(ctx, model.ForgetRequest{Scope: scopeOf(in.Scope), Pos: &pos})
	if err != nil {
		return "", forgetOut{}, err
	}
	out := forgetOut{Forgotten: f.Notes > 0, Unreached: clean(f.Unreached)}
	if !out.Forgotten {
		return "That note was forgotten already.\n", out, nil
	}
	return "Forgotten. " + out.Unreached + ".\n", out, nil
}
