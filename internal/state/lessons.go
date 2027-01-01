package state

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// The chief's proposals about no agent: a lesson, which your yes puts in its
// memory, a change to its own instructions, which your yes writes to their file, and
// a draft for your library, which your yes puts there (the API, which has the files,
// calls here once they are written). None expires as an agent moves on, nor writes an
// event.

const (
	// ownLife is how long one waits on you.
	ownLife = 7 * 24 * time.Hour
	// lessonsAtOnce is how many lessons may wait on you, and draftsAtOnce how many
	// drafts for your library.
	lessonsAtOnce, draftsAtOnce = 3, 2
)

// proposeOwn is propose for what is about no agent, whose words its caller cleaned
// and bounded. The same again is a repeat; another change to the chief's instructions
// takes the open one's place, as another draft of an item for your library does,
// where lessons stand side by side. A lesson or a draft you answered once isn't taken
// again. Callers hold mu.
func (s *State) proposeOwn(b *batch, req model.ProposeRequest, from FromDesk, now time.Time) (made, error) {
	p := store.Proposal{Kind: req.Kind, By: model.AuthorChief, Ref: from.Ref, MadeAt: now, ExpiresAt: now.Add(ownLife), State: model.ProposalOpen}
	switch {
	case req.Agent != "" || req.Field != "" || req.Value != nil || req.Items != nil || req.Status != nil || len(req.Events) > 0:
		return made{}, refuse(ErrInvalid, "a proposal of kind %s is about no agent", req.Kind)
	case req.Kind == model.ProposalLesson && req.Lesson != nil && req.Instructions == nil && req.Library == nil:
		if err := s.lessonIn(&p, *req.Lesson); err != nil {
			return made{}, err
		}
	case req.Kind == model.ProposalLibrary && req.Library != nil && req.Lesson == nil && req.Instructions == nil:
		p.Target = model.LibraryFolder(req.Library.Kind) + "/" + req.Library.Name
		if err := encodePayload(&p, *req.Library); err != nil {
			return made{}, err
		}
		p.Hash = proposalHash(store.Proposal{Kind: p.Kind, Payload: sameWords(req.Library.Text)})
	case req.Kind == model.ProposalInstructions && req.Instructions != nil && req.Lesson == nil && req.Library == nil:
		if err := encodePayload(&p, *req.Instructions); err != nil {
			return made{}, err
		}
		p.Hash = proposalHash(p)
	default:
		return made{}, refuse(ErrInvalid, "a proposal of kind %s gives its %s alone", req.Kind, req.Kind)
	}
	if err := s.sayWhy(&p, req.Why); err != nil {
		return made{}, err
	}
	var old store.Proposal
	open := 0
	for _, o := range s.openNow(b) {
		switch {
		case o.Kind != p.Kind:
		case o.Hash == p.Hash:
			return made{p: o, repeat: true}, nil
		case p.Kind == model.ProposalInstructions, p.Kind == model.ProposalLibrary && o.Target == p.Target:
			old = o
		default:
			open++
		}
	}
	if err := s.answeredBefore(p, now); err != nil {
		return made{}, err
	}
	switch {
	case p.Kind == model.ProposalLesson && open >= lessonsAtOnce:
		return made{}, refuse(ErrCapped, "%d lessons wait on the person, the most at once: wait for their answers", open)
	case p.Kind == model.ProposalLibrary && open >= draftsAtOnce:
		return made{}, refuse(ErrCapped, "%d drafts for the library wait on the person, the most at once: wait for their answers", open)
	}
	if err := s.proposalRoom(b, from, old.ID != "", now); err != nil {
		return made{}, err
	}
	p.ID = newProposalID()
	if old.ID != "" {
		old.SupersededBy = p.ID
		if err := endProposal(b, store.Agent{}, old, model.ProposalSuperseded, "another proposal took its place", store.SourceChief, now); err != nil {
			return made{}, err
		}
	}
	b.proposals = append(b.proposals, p)
	return made{p: p, superseded: old.ID}, nil
}

// lessonIn gives p lesson l: what it holds, the scope it would be kept in, and the
// hash it is known by, which its case, spaces and last mark don't change. Callers hold mu.
func (s *State) lessonIn(p *store.Proposal, l model.Lesson) error {
	if l.Text == "" {
		return refuse(ErrInvalid, "a lesson needs words")
	}
	if l.Task != "" {
		switch _, err := s.task(l.Task); {
		case isNotFound(err):
			return refuse(ErrNotFound, "you have no task %s: tasks lists yours by id", l.Task)
		case err != nil:
			return err
		}
	}
	p.Against = string(lessonScope(l))
	if err := encodePayload(p, l); err != nil {
		return err
	}
	p.Hash = proposalHash(store.Proposal{Kind: p.Kind, Target: p.Against, Payload: sameWords(l.Text)})
	return nil
}

// sameWords is s without what makes no other words of it: case, spaces and the last
// mark.
func sameWords(s string) string {
	return strings.TrimRight(strings.ToLower(strings.Join(strings.Fields(s), " ")), ".!? ")
}

// lessonScope is whose log of memory keeps l.
func lessonScope(l model.Lesson) memory.Scope {
	if l.Folder == "" {
		return memory.You
	}
	return memory.Project(l.Folder)
}

func encodePayload(p *store.Proposal, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode a proposal: %w", err)
	}
	p.Payload = string(raw)
	return nil
}

// answeredBefore refuses p where you answered the same: a lesson or a draft for your
// library ever, a change to the chief's instructions that you declined lately.
func (s *State) answeredBefore(p store.Proposal, now time.Time) error {
	what, kept := "lesson", "in your memory, unless they have forgotten it since"
	switch p.Kind { //nolint:exhaustive // the rest are as the last
	case model.ProposalLesson:
	case model.ProposalLibrary:
		what, kept = "draft", "in their library, unless they have removed it since"
	default:
		return s.declinedLately(p.Hash, now)
	}
	ctx, cancel := storeCtx()
	defer cancel()
	answer, at, err := s.store.Answered(ctx, p.Hash)
	day := at.Local().Format("Jan 2")
	switch {
	case err != nil:
		return err
	case answer == model.ProposalDeclined:
		return refuse(ErrDeclined, "the person said no to this %s on %s: don't suggest it again, in these words or others", what, day)
	case answer == model.ProposalAccepted:
		return refuse(ErrDeclined, "the person kept this %s on %s: it is %s", what, day, kept)
	}
	return nil
}

// OwnProposal returns proposal id where it is about no agent, for its answer
// answer: open, or answered so already; ErrProposalEnded for one that ended any
// other way. False is a proposal of an agent's.
func (s *State) OwnProposal(id string, answer model.ProposalState) (model.Proposal, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.answerable(id, answer)
	if err != nil || !p.Kind.OfNoAgent() {
		return model.Proposal{}, false, err
	}
	v, err := s.proposalNow(p)
	return v, true, err
}

// KeepLesson keeps the lesson of proposal id in the chief's memory, in one write
// with its acceptance: as yours where the words are, text among them, your own in
// place of those proposed ("" for none), and as the chief's where it put them so.
// The words are then memory's alone. One kept already is answered as it is.
func (s *State) KeepLesson(id, text string, now time.Time) (model.ProposalAnswer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	p, err := s.answerable(id, model.ProposalAccepted)
	if err != nil || p.State != model.ProposalOpen {
		return s.answered(p, err)
	}
	var l model.Lesson
	if err := json.Unmarshal([]byte(p.Payload), &l); err != nil {
		return model.ProposalAnswer{}, fmt.Errorf("read proposal %s: %w", p.ID, err)
	}
	if text != "" && text != l.Text {
		l.Text, l.Yours = text, true
		if err := encodePayload(&p, l); err != nil {
			return model.ProposalAnswer{}, err
		}
	}
	source := memory.SourceChief
	if l.Yours {
		source = memory.SourceYou
	}
	v, err := s.proposalNow(endedNow(p, model.ProposalAccepted, now))
	if err != nil {
		return model.ProposalAnswer{}, err
	}
	b := newBatch()
	b.notes = append(b.notes, store.NewNote{Scope: lessonScope(l), At: now, Text: l.Text, Source: source, Ref: p.Ref})
	p.Payload, p.Why = "{}", ""
	return s.acceptOwn(b, p, v, now)
}

// KeepDraft accepts proposal id, whose draft your library now has, and leaves its
// text to the library. One kept already is answered as it is.
func (s *State) KeepDraft(id string, now time.Time) (model.ProposalAnswer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	p, err := s.answerable(id, model.ProposalAccepted)
	if err != nil || p.State != model.ProposalOpen {
		return s.answered(p, err)
	}
	v, err := s.proposalNow(endedNow(p, model.ProposalAccepted, now))
	if err != nil {
		return model.ProposalAnswer{}, err
	}
	p.Payload, p.Why = "{}", ""
	return s.acceptOwn(newBatch(), p, v, now)
}

// acceptOwn writes b with the acceptance of p, which v shows. Callers hold mu.
func (s *State) acceptOwn(b *batch, p store.Proposal, v model.Proposal, now time.Time) (model.ProposalAnswer, error) {
	if err := accept(b, p, store.Agent{}, now); err != nil {
		return model.ProposalAnswer{}, err
	}
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
		return model.ProposalAnswer{}, fmt.Errorf("accept proposal %s: %w", p.ID, err)
	}
	s.settle(true, now)
	return model.ProposalAnswer{Proposal: v}, nil
}

// TakeInstructions records versions of the chief's instructions, the newest of which
// its file now holds, in one write with the acceptance of proposal id ("" for a
// version that came of none).
func (s *State) TakeInstructions(id string, versions []store.InstructionsVersion, now time.Time) (model.ProposalAnswer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	b := newBatch()
	b.instructions = versions
	if id == "" {
		if err := s.commit(b, now); err != nil {
			s.settle(false, now)
			return model.ProposalAnswer{}, fmt.Errorf("record the chief's instructions: %w", err)
		}
		s.settle(true, now)
		return model.ProposalAnswer{}, nil
	}
	p, err := s.answerable(id, model.ProposalAccepted)
	if err != nil {
		return model.ProposalAnswer{}, err
	}
	v, err := s.proposalNow(endedNow(p, model.ProposalAccepted, now))
	if err != nil {
		return model.ProposalAnswer{}, err
	}
	return s.acceptOwn(b, p, v, now)
}

// StaleInstructions expires proposal id, whose lines the chief's instructions don't
// hold any more, and returns why as an ErrProposalStale.
func (s *State) StaleInstructions(id string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	const why = "the instructions changed since, and the lines it would replace are gone"
	p, ok := s.proposals[id]
	if !ok {
		return refuse(ErrProposalEnded, "it ended already")
	}
	b := newBatch()
	if err := endProposal(b, store.Agent{}, p, model.ProposalExpired, why, store.SourceAttn, now); err != nil {
		return err
	}
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
		return fmt.Errorf("expire proposal %s: %w", id, err)
	}
	s.settle(true, now)
	return refuse(ErrProposalStale, "%s", why)
}

// ownView is p, about no agent, as clients show it: a lesson with its task's title.
func (s *State) ownView(ctx context.Context, p store.Proposal) (model.Proposal, error) {
	v := model.Proposal{
		ID: p.ID, Kind: p.Kind, Does: doesWords(p), Why: p.Why, Evidence: []model.Evidence{}, By: p.By,
		MadeAt: stamp(p.MadeAt), ExpiresAt: stamp(p.ExpiresAt), State: p.State, Detail: p.Detail, EndedAt: stamp(p.EndedAt),
	}
	if p.Kind == model.ProposalInstructions {
		v.Instructions = &model.InstructionsChange{}
		if err := json.Unmarshal([]byte(p.Payload), v.Instructions); err != nil {
			return model.Proposal{}, fmt.Errorf("read proposal %s: %w", p.ID, err)
		}
		return v, nil
	}
	if p.Kind == model.ProposalLibrary {
		v.Target = p.Target
		var d model.LibraryDraft
		if err := json.Unmarshal([]byte(p.Payload), &d); err != nil {
			return model.Proposal{}, fmt.Errorf("read proposal %s: %w", p.ID, err)
		}
		if d.Name != "" {
			v.Library = &d
		}
		return v, nil
	}
	var l model.Lesson
	if err := json.Unmarshal([]byte(p.Payload), &l); err != nil {
		return model.Proposal{}, fmt.Errorf("read proposal %s: %w", p.ID, err)
	}
	if l.Text == "" {
		return v, nil
	}
	v.Lesson = &l
	if l.Task != "" {
		t, err := s.store.Task(ctx, l.Task)
		if err != nil && !isNotFound(err) {
			return model.Proposal{}, err
		}
		v.Title = t.Title
	}
	return v, nil
}
