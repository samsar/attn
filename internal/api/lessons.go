package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/textutil"
)

// What the chief learns, over the API: a task's record as it ends, the lessons it
// suggests from one, and the changes it proposes to its own instructions. A yes of
// yours alone keeps a lesson or writes the instructions, and each version of those is
// kept, so that the last change can be taken back.

const (
	// recordSaid is how many of the things you said a task's record has, the
	// newest, each cut to recordRunes.
	recordSaid, recordRunes = 20, 500
)

// taskRecord is GET /v1/tasks/{id}/record: what you said about the task, to its agent
// and to the chief, and how often the chief wrote to the agent.
func (s *Server) taskRecord(w http.ResponseWriter, r *http.Request) {
	t, err := s.opts.State.Task(r.PathValue("id"))
	if err != nil {
		s.taskRefused(w, r, err)
		return
	}
	said, err := s.saidOfTask(r.Context(), t)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	out := model.TaskRecord{Said: said, Messages: len(t.Messages)}
	if n := len(said); n > recordSaid {
		out.Said, out.Older = said[n-recordSaid:], n-recordSaid
	}
	for i := range out.Said {
		out.Said[i].Text = textutil.Clean(out.Said[i].Text, recordRunes)
	}
	s.writeJSON(w, r, out)
}

// saidOfTask is what you said about t since it began, the oldest first: your answers
// to the chief's cards of it, and what you wrote to its agent yourself, as far as its
// transcript can be read.
func (s *Server) saidOfTask(ctx context.Context, t model.TaskDetail) ([]model.PersonSaid, error) {
	said, err := s.opts.State.AnswersAbout(t.Task.ID)
	if err != nil {
		return nil, err
	}
	if t.Task.Agent != nil {
		for _, r := range s.yourPrompts(ctx, t.Task.Agent.ID) {
			if model.PromptHash(r.Text) != model.PromptHash(t.Prompt) && !chief.IsFirstMessage(r.Text) {
				said = append(said, model.PersonSaid{At: r.At, Text: r.Text, Picked: r.Suggested})
			}
		}
	}
	slices.SortStableFunc(said, func(a, b model.PersonSaid) int { return a.At.Compare(b.At) })
	return said, nil
}

// yourPrompts is what you typed in agent's conversation, as far back as askedPages
// pages of it: not what attn typed there for the chief, nor a command alone.
func (s *Server) yourPrompts(ctx context.Context, agent string) []model.Record {
	ctx, cancel := context.WithTimeout(ctx, deskWait)
	defer cancel()
	var out []model.Record
	before := ""
	for range askedPages {
		tr, err := s.recordsBefore(ctx, agent, before, askedRecords)
		if err != nil {
			break
		}
		for _, r := range slices.Backward(tr.Records) {
			if r.Kind == model.RecordPrompt && !bareCommand(r.Text) && !s.opts.State.AttnTyped(r.Text) {
				if r.Cut {
					r.Text += "…"
				}
				out = append(out, r)
			}
		}
		if before = tr.Start; !tr.More || before == "" {
			break
		}
	}
	return out
}

// bareCommand reports whether text is a slash command alone.
func bareCommand(text string) bool {
	return strings.HasPrefix(text, "/") && len(strings.Fields(text)) == 1
}

// readLesson is l as attn takes it: cleaned, its folder a project attn knows or the
// task's, and its words yours where you wrote them, whatever its sender says: about
// its task, at the desk, or in any session, and not an answer or a prompt you only took
// up. What attn can't read counts as the chief's.
func (s *Server) readLesson(ctx context.Context, l model.Lesson) (model.Lesson, error) {
	var err error
	l.Yours = false
	if l.Text, err = chief.Lesson(l.Text); err != nil {
		return l, err
	}
	if l.Folder != "" {
		if l.Folder = filepath.Clean(l.Folder); !slices.Contains(s.projects(), l.Folder) {
			return l, fmt.Errorf("%s is no project of an agent attn knows", l.Folder)
		}
	}
	var said []string
	if l.Task != "" {
		t, err := s.opts.State.Task(l.Task)
		if err != nil {
			return l, err
		}
		if state.WholeRequest(t.Request.Text) {
			said = append(said, t.Request.Text)
		}
		about, err := s.saidOfTask(ctx, t)
		if err != nil {
			return l, err
		}
		for _, p := range about {
			if !p.Picked {
				said = append(said, p.Text)
			}
		}
	}
	if desk, ok := s.opts.State.RunningDesk(); ok && !chief.OwnWords(l.Text, said) {
		for _, r := range s.yourPrompts(ctx, desk.Agent.ID) {
			if !r.Suggested {
				said = append(said, r.Text)
			}
		}
	}
	l.Yours = chief.OwnWords(l.Text, said) || s.saidInSessions(ctx, l.Text)
	return l, nil
}

// readOwn readies a proposal about no agent for the state: its words, and, for a
// change to the instructions, that they take it as they are now.
func (s *Server) readOwn(ctx context.Context, req *model.ProposeRequest) error {
	switch {
	case req.Kind == model.ProposalLesson && req.Lesson != nil:
		l, err := s.readLesson(ctx, *req.Lesson)
		req.Lesson = &l
		return err
	case req.Kind == model.ProposalLibrary && req.Library != nil:
		d, err := s.readDraft(*req.Library)
		req.Library = &d
		return err
	case req.Kind == model.ProposalInstructions && req.Instructions != nil:
		if s.opts.Chief == nil || s.opts.Instructions == nil {
			return errors.New("this daemon hosts no chief of staff")
		}
		c, err := chief.InstructionsChange(*req.Instructions)
		if err != nil {
			return err
		}
		req.Instructions = &c
		now, _, err := s.opts.Chief.Instructions()
		if err != nil {
			return err
		}
		if _, err = chief.Changed(now, c); errors.Is(err, chief.ErrNoSuchLines) {
			if now = strings.TrimSpace(now); now == "" {
				return fmt.Errorf("%w, and they hold none yet: leave replace out to add lines; attn's own part isn't yours to change", err)
			}
			return fmt.Errorf("%w; attn's own part isn't yours to change. They hold:\n%s", err, now)
		}
		return err
	}
	return nil // the state refuses it
}

// acceptOwn answers y on p, a proposal about no agent, with text your own words for a
// lesson.
func (s *Server) acceptOwn(r *http.Request, p model.Proposal, text string) (model.ProposalAnswer, error) {
	if p.Kind != model.ProposalLesson {
		if text != "" {
			return model.ProposalAnswer{}, &state.Refusal{Kind: state.ErrInvalid, Reason: "text goes with a lesson: change the instructions, or an item of your library, in its file"}
		}
		if p.Kind == model.ProposalLibrary {
			return s.keepDraft(p)
		}
		return s.changeInstructions(p.ID)
	}
	if p.State == model.ProposalOpen {
		if s.memory == nil {
			return model.ProposalAnswer{}, &state.Refusal{Kind: state.ErrInvalid, Reason: "this daemon keeps no chief's memory"}
		}
		full, err := s.memory.FullNow(r.Context())
		switch {
		case err != nil:
			return model.ProposalAnswer{}, err
		case full != "":
			return model.ProposalAnswer{}, &state.Refusal{Kind: state.ErrInvalid, Reason: full}
		}
	}
	if text != "" {
		var err error
		if text, err = chief.Lesson(text); err != nil {
			return model.ProposalAnswer{}, &state.Refusal{Kind: state.ErrInvalid, Reason: err.Error()}
		}
	}
	a, err := s.opts.State.KeepLesson(p.ID, text, s.opts.Now())
	if err == nil {
		s.Notify()
	}
	return a, err
}

// changeInstructions makes proposal id's change to the chief's instructions: their file first,
// then what attn.db keeps of them, the file put back where that fails. The desk takes
// them in at its next safe point, as it does any change to the file.
func (s *Server) changeInstructions(id string) (model.ProposalAnswer, error) {
	s.instructionsMu.Lock()
	defer s.instructionsMu.Unlock()
	p, _, err := s.opts.State.OwnProposal(id, model.ProposalAccepted)
	if err != nil || p.State != model.ProposalOpen {
		return model.ProposalAnswer{Proposal: p}, err
	}
	if a, done, err := s.changedBefore(p); done || err != nil {
		return a, err
	}
	now, versions, err := s.instructionsKept()
	if err != nil {
		return model.ProposalAnswer{}, err
	}
	next, err := chief.Changed(now, *p.Instructions)
	if errors.Is(err, chief.ErrNoSuchLines) {
		return model.ProposalAnswer{}, s.opts.State.StaleInstructions(p.ID, s.opts.Now())
	}
	if err != nil {
		return model.ProposalAnswer{}, &state.Refusal{Kind: state.ErrInvalid, Reason: err.Error()}
	}
	return s.writeInstructions(p.ID, now, versions, store.InstructionsVersion{Text: next, By: model.AuthorChief, Why: p.Why})
}

// changedBefore accepts p where the chief's instructions hold its change already, as
// after a daemon that stopped between their file and attn.db: made again, its lines
// would be there twice. done is false where they don't. Callers hold instructionsMu.
func (s *Server) changedBefore(p model.Proposal) (a model.ProposalAnswer, done bool, err error) {
	file, _, err := s.opts.Chief.Instructions()
	if err != nil {
		return a, false, err
	}
	kept, err := s.opts.Instructions.NewestInstructions(context.Background(), 2)
	if err != nil {
		return a, false, err
	}
	made := func(from string) bool {
		next, err := chief.Changed(from, *p.Instructions)
		return err == nil && next == file && next != from
	}
	textOf := func(i int) string {
		if i < len(kept) {
			return kept[i].Text
		}
		return ""
	}
	switch {
	case made(textOf(0)):
		a, err = s.writeInstructions(p.ID, file, kept, store.InstructionsVersion{Text: file, By: model.AuthorChief, Why: p.Why})
	case len(kept) > 0 && textOf(0) == file && kept[0].ByHand() && made(textOf(1)): // recorded since, as a desk started
		a, err = s.opts.State.TakeInstructions(p.ID, nil, s.opts.Now())
	default:
		return a, false, nil
	}
	return a, true, err
}

// instructionsKept is the chief's instructions as their file has them, and the newest
// versions attn.db keeps of them, newest first, recording first what you wrote there
// by hand. Callers hold instructionsMu.
func (s *Server) instructionsKept() (string, []store.InstructionsVersion, error) {
	text, at, err := s.opts.Chief.Instructions()
	if err != nil {
		return "", nil, err
	}
	kept, err := s.opts.Instructions.NewestInstructions(context.Background(), 2)
	switch {
	case err != nil:
		return "", nil, err
	case len(kept) == 0 && text == "", len(kept) > 0 && kept[0].Text == text:
		return text, kept, nil
	}
	v := store.InstructionsVersion{Version: 1, At: at, Text: text, By: model.AuthorYou}
	if len(kept) > 0 {
		v.Version = kept[0].Version + 1
		if !v.At.After(kept[0].At) {
			v.At = s.opts.Now()
		}
	}
	if _, err := s.opts.State.TakeInstructions("", []store.InstructionsVersion{v}, s.opts.Now()); err != nil {
		return "", nil, err
	}
	return text, append([]store.InstructionsVersion{v}, kept...), nil
}

// writeInstructions makes v the chief's instructions, now being what their file holds
// and kept the newest versions of them, accepting proposal id where v came of one.
// Callers hold instructionsMu.
func (s *Server) writeInstructions(id, now string, kept []store.InstructionsVersion, v store.InstructionsVersion) (model.ProposalAnswer, error) {
	var add []store.InstructionsVersion
	if len(kept) == 0 {
		// Nothing was ever in them: the version that goes back to.
		kept = []store.InstructionsVersion{{Version: 1, At: time.UnixMilli(0), By: model.AuthorYou}}
		add = append(add, kept...)
	}
	v.Version, v.At = kept[0].Version+1, s.opts.Now()
	if err := s.opts.Chief.WriteInstructions(v.Text); err != nil {
		return model.ProposalAnswer{}, err
	}
	a, err := s.opts.State.TakeInstructions(id, append(add, v), s.opts.Now())
	if err != nil {
		return model.ProposalAnswer{}, errors.Join(err, s.opts.Chief.WriteInstructions(now))
	}
	signal(s.deskSoon)
	return a, nil
}

// keepInstructions records what you wrote in the chief's instructions by hand, as the
// desk begins to run on it.
func (s *Server) keepInstructions() {
	if s.opts.Instructions == nil {
		return
	}
	s.instructionsMu.Lock()
	defer s.instructionsMu.Unlock()
	if _, _, err := s.instructionsKept(); err != nil {
		s.log.Warn("attn couldn't record the chief's instructions as the desk began with them", "err", err)
	}
}

// undoInstructions is POST /v1/chief/instructions/undo, yours alone: 200 with the
// chief, the version before the one you saw in force being its instructions again; 409
// where another is in force by now, or none came before.
func (s *Server) undoInstructions(w http.ResponseWriter, r *http.Request) {
	if actor := actorOf(r); actor == chiefActor || strings.HasPrefix(actor, model.TaskActor) {
		writeProblem(w, r, http.StatusForbidden, problemAnswerIsYours, "the chief's instructions are the person's to change")
		return
	}
	if s.opts.Chief == nil || s.opts.Instructions == nil {
		writeProblem(w, r, http.StatusNotFound, problemNotFound, "this daemon hosts no chief of staff")
		return
	}
	var req model.UndoInstructions
	if !readTaskBody(w, r, &req) {
		return
	}
	why, err := s.takeBack(req.Version)
	s.hub.publish(s.opts.State.Seq())
	switch {
	case err != nil:
		s.serverError(w, r, err)
	case why != "":
		writeProblem(w, r, http.StatusConflict, problemProposalStale, why)
	default:
		s.answerChief(w, r, http.StatusOK)
	}
}

// takeBack puts the version of the chief's instructions before version, the one in
// force, in its place, as one of yours; why says what keeps it from that.
func (s *Server) takeBack(version int64) (why string, err error) {
	s.instructionsMu.Lock()
	defer s.instructionsMu.Unlock()
	now, kept, err := s.instructionsKept()
	switch {
	case err != nil:
		return "", err
	case len(kept) < 2:
		return "no change to the chief's instructions came before, so there is nothing to take back", nil
	case kept[0].Version != version:
		return "the chief's instructions changed since: look at them again", nil
	case kept[0].By == model.AuthorYou && kept[0].Why != "":
		return "the last change was taken back already", nil
	}
	_, err = s.writeInstructions("", now, kept, store.InstructionsVersion{
		Text: kept[1].Text, By: model.AuthorYou, Why: fmt.Sprintf("took back version %d", version),
	})
	return "", err
}

// instructionsNow is the chief's instructions' version in force and the one before,
// each with how the tasks given under it went; nil where nothing was ever in them, or
// attn can't tell.
func (s *Server) instructionsNow(ctx context.Context) *model.ChiefInstructions {
	if s.opts.Instructions == nil {
		return nil
	}
	kept, err := s.opts.Instructions.NewestInstructions(ctx, 2)
	if err != nil {
		s.misread("the chief's instructions", err)
		return nil
	}
	if len(kept) == 0 {
		return nil
	}
	views := make([]model.InstructionsVersion, len(kept))
	until := time.Time{}
	for i, v := range kept {
		n, err := s.opts.Instructions.TasksUnder(ctx, v.At, until)
		if err != nil {
			s.misread("the chief's instructions", err)
			return nil
		}
		views[i] = model.InstructionsVersion{Version: v.Version, At: v.At, By: v.By, Why: v.Why, Tasks: n.Ended, Needed: n.Needed, Dropped: n.Dropped}
		if v.At.UnixMilli() == 0 {
			views[i].At = time.Time{} // from the start
		}
		until = v.At
	}
	out := &model.ChiefInstructions{Now: views[0]}
	if len(views) > 1 {
		out.Before = &views[1]
	}
	return out
}
