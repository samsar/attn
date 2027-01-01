package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/library"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
)

// What you typed in all your sessions, over the API, for the chief to learn from: read
// from the search index, so neither a transcript nor a model is needed for it. Once a
// week attn tells the desk that a week of it is there (RunNews).

const (
	// reviewDays is how many days the chief goes through unless it says, and
	// maxReviewDays the most; repeatDays is over how many it is told what you repeat.
	reviewDays, maxReviewDays, repeatDays = 7, 30, 90
	// maxReviewed bounds the prompts read, the newest, and reviewRoom the characters
	// of those the chief is given.
	// reviewLine is what each takes besides.
	maxReviewed, reviewRoom, reviewLine = 5000, 48_000, 20
	// enoughPrompts, in enoughConversations, is what a week needs for the desk to be
	// told of it.
	enoughPrompts, enoughConversations = 20, 3
	// reviewLooks is how long until attn looks again whether there is enough, and
	// reviewLooksSoon where the index couldn't say.
	reviewLooks, reviewLooksSoon = time.Hour, 10 * time.Minute
	// saidLooks is how many prompts a lesson may be in are looked up in their
	// transcripts, the newest.
	saidLooks = 3
)

// sessionsReview is GET /v1/chief/sessions. The chief reading every folder's is what
// the week waits for.
func (s *Server) sessionsReview(w http.ResponseWriter, r *http.Request) {
	days, err := intParam(r.URL.Query(), "days", reviewDays, 1, maxReviewDays)
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	if s.opts.Search == nil {
		s.searchFailed(w, r, noSearch)
		return
	}
	now := s.opts.Now()
	from := now.AddDate(0, 0, -repeatDays)
	typed, err := s.typedSince(r.Context(), from)
	if err != nil {
		s.searchFailed(w, r, err)
		return
	}
	folder := r.URL.Query().Get("folder")
	if folder != "" {
		typed = slices.DeleteFunc(typed, func(p store.SaidPrompt) bool { return p.Folder != folder })
	}
	out := reviewOf(typed, now.AddDate(0, 0, -days))
	out.RepeatsSince, out.Note = from, s.opts.Search.Status().Note()
	if folder == "" && actorOf(r) == chiefActor {
		if err := s.opts.State.Reviewed(now); err != nil {
			s.log.Warn("attn couldn't record that the chief went through your sessions", "err", err)
		}
		s.log.Info("the chief went through what you typed in your sessions", "days", days, "prompts", out.Prompts, "repeats", len(out.Repeats))
	}
	s.writeJSON(w, r, out)
}

// typedSince is what you typed in every conversation since, the newest first: no
// command alone, nor what attn typed there for the chief or another agent sent. What a
// fork of a conversation has of it is once.
func (s *Server) typedSince(ctx context.Context, since time.Time) ([]store.SaidPrompt, error) {
	typed, err := s.opts.Search.PromptsSince(ctx, since, maxReviewed)
	type once struct {
		at   int64
		text string
	}
	had := map[once]bool{}
	return slices.DeleteFunc(typed, func(p store.SaidPrompt) bool {
		o := once{p.At.UnixNano(), p.Text}
		if had[o] {
			return true
		}
		had[o] = true
		return bareCommand(p.Text) || chief.FromAgent(p.Text) || chief.IsFirstMessage(p.Text) || s.opts.State.AttnTyped(p.Text)
	}), err
}

// reviewOf is typed, newest first, as the chief reads it: what you typed since, by
// conversation, and what in all of it you repeat.
func reviewOf(typed []store.SaidPrompt, since time.Time) model.SessionsReview {
	out := model.SessionsReview{Since: since, Conversations: []model.ReviewedConversation{}}
	all := make([]chief.Typing, 0, len(typed))
	at := map[store.ConversationKey]int{}
	room := reviewRoom
	for _, p := range typed {
		all = append(all, chief.Typing{Conversation: p.Host + "\x00" + p.Session, Folder: p.Folder, At: p.At, Text: p.Text})
		if p.At.Before(since) {
			continue
		}
		text := chief.Typed(p.Text)
		if text == "" {
			continue
		}
		out.Prompts++
		if room -= len(text) + reviewLine; room < 0 {
			out.Older++
			room = 0 // one that is short doesn't come in after
			continue
		}
		i, ok := at[p.ConversationKey]
		if !ok {
			i = len(out.Conversations)
			at[p.ConversationKey] = i
			out.Conversations = append(out.Conversations, model.ReviewedConversation{Harness: p.Harness, Host: p.Host, Title: p.Title, Folder: p.Folder})
		}
		out.Conversations[i].Said = append(out.Conversations[i].Said, model.YourLine{At: p.At, Text: text})
	}
	for i := range out.Conversations {
		slices.Reverse(out.Conversations[i].Said)
	}
	slices.SortStableFunc(out.Conversations, func(a, b model.ReviewedConversation) int { return strings.Compare(a.Folder, b.Folder) })
	out.Repeats = chief.Repeats(all)
	return out
}

// offerReview has the desk be told that a week of what you typed is there, where that
// is due and there is enough of it. RunNews's alone.
func (s *Server) offerReview(ctx context.Context) {
	if s.opts.Search == nil || !s.opts.Chief.Reviews() {
		s.opts.State.OfferReview(false)
		return
	}
	now := s.opts.Now()
	if now.Before(s.reviewLook) || !s.opts.State.ReviewDue(now) {
		return
	}
	s.reviewLook = now.Add(reviewLooks)
	typed, err := s.typedSince(ctx, now.AddDate(0, 0, -reviewDays))
	if err != nil || s.opts.Search.Status().State == model.SearchBuilding {
		if err != nil {
			s.log.Debug("attn can't tell whether there is a week of what you typed", "err", err)
		}
		s.reviewLook = now.Add(reviewLooksSoon)
		return
	}
	in := map[store.ConversationKey]bool{}
	for _, p := range typed {
		in[p.ConversationKey] = true
	}
	if len(typed) >= enoughPrompts && len(in) >= enoughConversations {
		s.opts.State.OfferReview(true)
	}
}

// saidInSessions reports whether text is your own words in a session of yours on this
// Mac, as its transcript, which alone tells a prompt you typed from one the harness
// suggested, has them.
func (s *Server) saidInSessions(ctx context.Context, text string) bool {
	if s.opts.Search == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, deskWait)
	defer cancel()
	typed, err := s.typedSince(ctx, s.opts.Now().AddDate(0, 0, -repeatDays))
	if err != nil {
		return false // as the chief's, they only advise
	}
	looks := 0
	for _, p := range typed {
		// Nothing tells an OpenCode or Antigravity session a script ran from yours.
		if p.Host != "" || p.Harness != model.HarnessClaude && p.Harness != model.HarnessCodex || !chief.OwnWords(text, []string{p.Text}) {
			continue
		}
		if looks++; looks > saidLooks {
			return false
		}
		t, err := s.opts.Node.Transcript(ctx, node.TranscriptQuery{Harness: p.Harness, SessionID: p.Session, Cwd: p.Folder, At: p.Record, Limit: askedRecords})
		if err != nil {
			continue
		}
		if slices.ContainsFunc(t.Records, func(r model.Record) bool {
			return r.ID == p.Record && r.Kind == model.RecordPrompt && !r.Suggested && chief.OwnWords(text, []string{r.Text})
		}) {
			return true
		}
	}
	return false
}

// readDraft is d as attn takes it for your library, which has nothing of that name or
// title yet.
func (s *Server) readDraft(d model.LibraryDraft) (model.LibraryDraft, error) {
	if s.opts.Library == nil {
		return d, errors.New("this daemon keeps no library")
	}
	d, err := chief.Draft(d)
	if err != nil {
		return d, err
	}
	has, err := s.libraryHas(d)
	if err == nil && has != "" {
		err = fmt.Errorf("the person's library has a %s called %s already, which is theirs to change", d.Kind, has)
	}
	return d, err
}

// libraryHas is the name of the item your library has of d's name or title; "" for none.
func (s *Server) libraryHas(d model.LibraryDraft) (string, error) {
	has, err := s.opts.Library.List("")
	if err != nil {
		return "", err
	}
	title := library.Title(d.Name, d.Text)
	for _, it := range has.Items {
		if it.Kind == d.Kind && (strings.EqualFold(it.Name, d.Name) || strings.EqualFold(it.Title, title)) {
			return it.Name, nil
		}
	}
	return "", nil
}

// keepDraft puts the draft of proposal p in your library, then accepts p. One put there
// before by a daemon that stopped between the two is accepted as it is.
func (s *Server) keepDraft(p model.Proposal) (model.ProposalAnswer, error) {
	if d := p.Library; p.State == model.ProposalOpen && d != nil {
		if s.opts.Library == nil {
			return model.ProposalAnswer{}, &state.Refusal{Kind: state.ErrInvalid, Reason: "this daemon keeps no library"}
		}
		has, err := s.libraryHas(*d)
		if err != nil {
			return model.ProposalAnswer{}, err
		}
		if has != "" && has != d.Name {
			return model.ProposalAnswer{}, &state.Refusal{Kind: state.ErrInvalid, Reason: fmt.Sprintf("your library has a %s of that title already, %s", d.Kind, has)}
		}
		_, err = s.opts.Library.Write(d.Kind, d.Name, d.Text, "")
		if errors.Is(err, library.ErrExists) {
			if has, readErr := s.opts.Library.Read(d.Kind, d.Name); readErr == nil && has.Text == d.Text {
				err = nil
			}
		}
		switch {
		case errors.Is(err, library.ErrExists), errors.Is(err, library.ErrRefused):
			return model.ProposalAnswer{}, &state.Refusal{Kind: state.ErrInvalid, Reason: err.Error()}
		case err != nil:
			return model.ProposalAnswer{}, err
		}
	}
	return s.opts.State.KeepDraft(p.ID, s.opts.Now())
}
