package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/stats"
	"github.com/samsar/attn/internal/store"
)

// The chief's memory over the API: what it holds, the view a desk begins
// from, its notes (recalled by words, or newest first), a summary's halves,
// a note kept, and forgets. A note's words never reach the request's log
// line, which names its method, route, client and actor alone. The chief's
// attn mcp (X-Attn-Actor: chief) writes notes as the chief; the socket stays
// the boundary for every client, so the actor is for the record.

// maxNoteBody bounds a note's or a forget's body.
const maxNoteBody = 8 << 10

// newMemory is s's chief's memory, nil for a daemon that hosts no chief or
// keeps no memory.
func (s *Server) newMemory() *chief.Memory {
	if s.opts.Chief == nil || s.opts.Memory == nil {
		return nil
	}
	return chief.NewMemory(chief.MemoryOptions{Store: s.opts.Memory, Now: s.opts.Now, Log: s.log, Forgot: s.forgot})
}

// RunMemory empties attn.db's write-ahead log after a forget a reader held
// up, until ctx ends.
func (s *Server) RunMemory(ctx context.Context) {
	if s.memory != nil {
		s.memory.RunCheckpoints(ctx)
	}
}

// noMemory answers 404 for a daemon without the chief's memory, and
// reports whether it did.
func (s *Server) noMemory(w http.ResponseWriter, r *http.Request) bool {
	if s.memory == nil {
		writeProblem(w, r, http.StatusNotFound, problemNotFound, "this daemon keeps no chief's memory")
		return true
	}
	return false
}

func (s *Server) memoryView(w http.ResponseWriter, r *http.Request) {
	if s.noMemory(w, r) {
		return
	}
	st, err := s.memory.Stats(r.Context())
	if err != nil {
		s.serverError(w, r, fmt.Errorf("read memory: %w", err))
		return
	}
	full, err := s.memory.FullNow(r.Context())
	if err != nil {
		s.serverError(w, r, fmt.Errorf("read memory: %w", err))
		return
	}
	out := model.Memory{Seq: s.opts.State.Seq(), Scopes: []model.MemoryScope{}, Due: st.Due, MergedAt: st.MergedAt, Full: full,
		Unreached: chief.Unreached}
	for _, c := range st.Scopes {
		out.Scopes = append(out.Scopes, model.MemoryScope{Scope: string(c.Scope), Notes: c.Notes, Forgotten: c.Forgotten})
		out.Notes += c.Notes
	}
	if s.errands != nil {
		out.Waits = s.errands.MemoryWaits()
		if !s.opts.Chief.Errands().Memory {
			out.Off, out.Waits = out.Waits, ""
		}
	}
	s.writeJSON(w, r, out)
}

func (s *Server) memoryWake(w http.ResponseWriter, r *http.Request) {
	if s.noMemory(w, r) {
		return
	}
	q := r.URL.Query()
	lines, err := intIn(q.Get("lines"), "lines", 1, memory.Lines, memory.Lines)
	var project memory.Scope
	if err == nil && q.Get("project") != "" {
		project, err = projectScope(q.Get("project"))
	}
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	wake, err := s.memory.Wake(r.Context(), project, lines, -1)
	if err != nil {
		s.serverError(w, r, fmt.Errorf("read memory's view: %w", err))
		return
	}
	out := model.MemoryWake{Lines: memoryLines(memory.You, wake.Lines), Projects: []model.MemoryScope{}}
	out.Lines = append(out.Lines, memoryLines(project, wake.PLines)...)
	for _, p := range wake.Projects {
		out.Projects = append(out.Projects, model.MemoryScope{Scope: string(p.Scope), Notes: p.Notes, Forgotten: p.Forgotten})
	}
	s.writeJSON(w, r, out)
}

// memoryLines is lines of scope as the API serves them.
func memoryLines(scope memory.Scope, lines []memory.Line) []model.MemoryLine {
	out := make([]model.MemoryLine, 0, len(lines))
	for _, l := range lines {
		out = append(out, model.MemoryLine{
			Scope: string(scope), Kind: string(l.Kind), Level: l.Node.Level, Idx: l.Node.Idx, FromPos: l.Lo, ToPos: l.Hi - 1,
			From: l.From, To: l.To, Source: string(l.Source), Text: l.Text, Line: l.Render(scope),
		})
	}
	return out
}

func (s *Server) memoryNotes(w http.ResponseWriter, r *http.Request) {
	if s.noMemory(w, r) {
		return
	}
	q := r.URL.Query()
	limit, err := intIn(q.Get("limit"), "limit", 1, 50, 50)
	var scope memory.Scope
	if err == nil && q.Get("scope") != "" {
		scope, err = memory.ParseScope(q.Get("scope"))
	}
	var before int64
	if b := q.Get("before"); err == nil && b != "" {
		if before, err = strconv.ParseInt(b, 10, 64); err != nil || before < 1 {
			err = fmt.Errorf("before must be a cursor an earlier answer gave, not %q", b)
		}
	}
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	notes, older, err := s.memory.Recall(r.Context(), q.Get("q"), scope, before, limit)
	if err != nil {
		s.serverError(w, r, fmt.Errorf("read memory's notes: %w", err))
		return
	}
	out := model.MemoryNotes{Notes: make([]model.MemoryNote, 0, len(notes))}
	if older > 0 {
		out.Before = strconv.FormatInt(older, 10)
	}
	for _, n := range notes {
		out.Notes = append(out.Notes, noteOf(n))
	}
	s.writeJSON(w, r, out)
}

func noteOf(n store.MemoryNote) model.MemoryNote {
	return model.MemoryNote{Scope: string(n.Scope), Pos: n.Pos, At: n.At, Source: string(n.Source), Text: n.Text, Forgotten: n.Forgotten}
}

func (s *Server) memoryZoom(w http.ResponseWriter, r *http.Request) {
	if s.noMemory(w, r) {
		return
	}
	q := r.URL.Query()
	scope, err := memory.ParseScope(q.Get("scope"))
	var level, idx int
	if err == nil {
		level, err = intIn(q.Get("level"), "level", 1, 62, 0)
	}
	if err == nil {
		idx, err = intIn(q.Get("idx"), "idx", 0, 1<<40, -1)
	}
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	lines, err := s.memory.Zoom(r.Context(), scope, memory.Node{Level: level, Idx: idx})
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, fmt.Sprintf("%s holds no summary %d:%d", scope, level, idx))
		return
	case err != nil:
		s.serverError(w, r, fmt.Errorf("read a summary's halves: %w", err))
		return
	}
	s.writeJSON(w, r, model.MemoryZoom{Children: memoryLines(scope, lines)})
}

func (s *Server) addNote(w http.ResponseWriter, r *http.Request) {
	if s.noMemory(w, r) {
		return
	}
	var req model.NoteRequest
	body, err := readBody(w, r, maxNoteBody)
	if err == nil {
		err = decodeBody(r, body, &req)
	}
	scope := memory.You
	if err == nil && req.Scope != "" {
		scope, err = memory.ParseScope(req.Scope)
	}
	if err == nil && scope.Folder() != "" && !slices.Contains(s.projects(), scope.Folder()) {
		err = fmt.Errorf("%s is no project of an agent attn knows", scope.Folder())
	}
	if err == nil && scope.Kind() == "agent" {
		err = errors.New("notes go in yours or a project's for now")
	}
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	n := chief.NewNote{Scope: scope, Text: req.Text, Source: memory.SourceYou}
	if actorOf(r) == chiefActor {
		n.Source = memory.SourceChief
		n.Ref, n.Turn = s.deskRef(r.Context())
	}
	kept, repeat, err := s.memory.Note(r.Context(), n)
	full, isFull := errors.AsType[*chief.Full](err)
	switch {
	case isFull:
		writeProblem(w, r, http.StatusConflict, problemMemoryFull, full.Why)
		return
	case errors.Is(err, chief.ErrNoWords):
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	case err != nil:
		s.serverError(w, r, fmt.Errorf("keep a note: %w", err))
		return
	}
	s.Notify()
	status := http.StatusCreated
	if repeat {
		status = http.StatusOK
	}
	s.writeJSONStatus(w, r, status, model.NoteAnswer{Note: noteOf(kept), Repeat: repeat})
}

// deskRef is where a note of the chief's came from: the running desk's
// conversation and its newest record of your prompt, read from its end;
// and when its turn began, which its caps count from: that prompt, or when
// it began running where that is earlier.
func (s *Server) deskRef(ctx context.Context) (string, time.Time) {
	desk, ok := s.opts.State.RunningDesk()
	if !ok {
		return "", time.Time{}
	}
	ref := desk.Agent.SessionID
	turn := time.Time{}
	if desk.Agent.Activity == model.ActivityRunning {
		turn = desk.Agent.Since
	}
	reading, cancel := context.WithTimeout(ctx, deskWait)
	defer cancel()
	tr, err := errandAgents{s}.Transcript(reading, desk.Agent.ID, model.TranscriptQuery{Limit: noteRefRecords})
	if err != nil {
		return ref, turn
	}
	for _, rec := range slices.Backward(tr.Records) {
		if rec.Kind == model.RecordPrompt {
			// A dialog mid-turn starts its running again, never its prompt.
			if !turn.IsZero() && !rec.At.IsZero() && rec.At.Before(turn) {
				turn = rec.At
			}
			return ref + "#" + rec.ID, turn
		}
	}
	return ref, turn
}

// noteRefRecords is how many of the desk's newest records a note's
// reference looks through for your prompt.
const noteRefRecords = 100

func (s *Server) forget(w http.ResponseWriter, r *http.Request) {
	if s.noMemory(w, r) {
		return
	}
	var req model.ForgetRequest
	body, err := readBody(w, r, maxNoteBody)
	if err == nil {
		err = decodeBody(r, body, &req)
	}
	var scope memory.Scope
	switch {
	case err != nil:
	case req.All && (req.Scope != "" || req.Pos != nil):
		err = errors.New("all forgets every note: give it alone")
	case req.All:
	case req.Pos != nil && *req.Pos < 0:
		err = errors.New("pos is a note's place in its log, 0 and up")
	default:
		scope, err = memory.ParseScope(req.Scope)
	}
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	if req.Pos == nil && actorOf(r) == chiefActor {
		writeProblem(w, r, http.StatusForbidden, problemForbidden, "the chief forgets one note at a time; a scope, or everything, is forgotten from attn chief forget")
		return
	}
	out := model.Forgotten{Unreached: chief.Unreached}
	switch {
	case req.Pos != nil:
		var forgot bool
		forgot, err = s.memory.Forget(r.Context(), scope, *req.Pos)
		if forgot {
			out.Notes = 1
		}
	default:
		out.Notes, err = s.memory.ForgetScope(r.Context(), scope)
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, fmt.Sprintf("%s holds no note #%d", scope, *req.Pos))
		return
	case err != nil:
		s.serverError(w, r, fmt.Errorf("forget: %w", err))
		return
	}
	s.Notify()
	s.writeJSON(w, r, out)
}

// actorOf is whom r's client acts for (X-Attn-Actor), cleaned.
func actorOf(r *http.Request) string { return r.Header.Get(actorHeader) }

// intIn reads v as an integer from lo to hi, named name; empty gives def.
func intIn(v, name string, lo, hi, def int) (int, error) {
	if v == "" {
		if def < lo {
			return 0, fmt.Errorf("%s is required", name)
		}
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("%s must be %d to %d, not %q", name, lo, hi, v)
	}
	return n, nil
}

// projectScope is a project's scope from a folder, or from its scope.
func projectScope(v string) (memory.Scope, error) {
	if filepath.IsAbs(v) {
		return memory.Project(filepath.Clean(v)), nil
	}
	s, err := memory.ParseScope(v)
	if err == nil && s.Folder() == "" {
		err = fmt.Errorf("project must be a project's folder, not %q", v)
	}
	return s, err
}

// projects is the folders of the projects of the agents attn keeps, a
// worktree counted as its repository's.
func (s *Server) projects() []string {
	seen := map[string]bool{}
	for _, cwd := range s.opts.State.Folders() {
		if cwd != "" && !s.opts.State.ChiefFolder(cwd) {
			seen[stats.Project(cwd)] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// forgot hears that scope's note at pos was forgotten (pos -1 for a scope,
// or every one, whole). The desk's prompt file outlives the desk that last
// began, so it is written again at once wherever it held the note or named
// the scope: your note within the view that desk began from, yours or every
// one whole, or a project's whole; with the desks unread, without memory,
// which the next start writes whole, as if it held yours. A running desk
// whose view held your note reloads at its next safe point.
func (s *Server) forgot(scope memory.Scope, pos int) {
	yours := scope == memory.You || scope == ""
	if !yours && pos >= 0 {
		// A project's notes are in no view, only their count.
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), deskWait)
	defer cancel()
	held, mem := yours, ""
	switch desks, err := s.desks(ctx); {
	case err != nil:
	case len(desks) == 0:
		return
	default:
		row := desks[0]
		held = yours && pos < row.WakeThrough
		if !held && yours {
			return
		}
		mem = s.deskMemory(ctx, row)
	}
	s.writeMemory(mem)
	if desk, running := s.opts.State.RunningDesk(); running && held {
		s.forgets.mark(desk.Run)
		signal(s.deskSoon)
	}
}

// writeMemory writes the desk's prompt again with mem as its memory after a
// forget, logging where it couldn't.
func (s *Server) writeMemory(mem string) {
	if err := s.opts.Chief.WriteMemory(mem); err != nil {
		s.log.Warn("after a forget, attn couldn't write the desk's prompt again everywhere; a running desk that held the note reloads all the same", "err", err)
	}
}

// deskForgets is the run whose desk's prompt held a line since forgotten,
// until the desk starts again with its prompt written anew.
type deskForgets struct {
	sync.Mutex
	run string
}

// mark notes that run's prompt held a line since forgotten.
func (f *deskForgets) mark(run string) {
	f.Lock()
	defer f.Unlock()
	f.run = run
}

// held reports whether run's prompt held a line since forgotten.
func (f *deskForgets) held(run string) bool {
	f.Lock()
	defer f.Unlock()
	return run != "" && f.run == run
}

// clear notes that run starts with its prompt written anew.
func (f *deskForgets) clear(run string) {
	f.Lock()
	defer f.Unlock()
	if f.run == run {
		f.run = ""
	}
}
