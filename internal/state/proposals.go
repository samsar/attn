package state

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/textutil"
)

// The chief's proposals: what it may not change itself (a field you wrote, a
// title, a done-when, a status), which waits on you. Each is made against
// what it would change, and expires as that moves on (the field written, the
// status set, a turn of the agent's own, the agent off the board) in the same
// write as what moved it, or after a day by the timer. Accepting one does what
// it shows, once, as you, in one write with its acceptance.

// Bounds on proposals, and the caps on the chief's proposals and its desk's
// card writes: per desk turn, per local day, and open at once.
const (
	proposalLife    = 24 * time.Hour
	declinedFor     = 7 * 24 * time.Hour
	maxWhyRunes     = 300
	maxEvidence     = 5
	proposalsATurn  = 40
	proposalsADay   = 100
	proposalsAtOnce = 50
	deskWritesATurn = 40
	deskWritesADay  = 300
)

// Kinds of refusal of a proposal or an answer to one, each wrapped in a
// *Refusal, besides ErrNotFound and ErrInvalid.
var (
	// ErrNotYours refuses a field proposal on a field the chief writes
	// itself: you didn't write it.
	ErrNotYours = errors.New("not yours")
	// ErrDeclined refuses a proposal you declined in the last 7 days.
	ErrDeclined = errors.New("declined recently")
	// ErrCapped refuses a proposal or a desk's write past a cap.
	ErrCapped = errors.New("past a cap")
	// ErrProposalEnded refuses an answer to a proposal declined, expired
	// or superseded.
	ErrProposalEnded = errors.New("the proposal ended")
	// ErrProposalStale refuses accepting a proposal whose field or agent
	// moved on, which is expired as it is refused.
	ErrProposalStale = errors.New("the proposal moved on")
)

// FromDesk is where a proposal, a card write or a task of the chief's desk
// came from: its conversation, and when its turn began, which the caps count
// from (zero when it isn't running a turn). Prompt is when the prompt of yours
// that the turn answers was written, zero where attn couldn't tell.
type FromDesk struct {
	Ref    string
	Turn   time.Time
	Prompt time.Time
}

// proposalPayload is a proposal event's payload: the proposal, its kind and
// target, and attn's words; never a value, the chief's why or a title.
type proposalPayload struct {
	Proposal string             `json:"proposal"`
	Kind     model.ProposalKind `json:"kind"`
	Target   string             `json:"target,omitempty"`
	Words    string             `json:"words,omitempty"`
}

// proposalEvents is each ended state's event.
var proposalEvents = map[model.ProposalState]string{
	model.ProposalAccepted:   store.EventProposalAccepted,
	model.ProposalDeclined:   store.EventProposalDeclined,
	model.ProposalExpired:    store.EventProposalExpired,
	model.ProposalSuperseded: store.EventProposalSuperseded,
}

// loadProposals reads the open proposals. Callers own s.
func (s *State) loadProposals(ctx context.Context) error {
	open, err := s.store.OpenProposals(ctx)
	if err != nil {
		return fmt.Errorf("load the open proposals: %w", err)
	}
	for _, p := range open {
		s.proposals[p.ID] = p
	}
	return nil
}

// ProposalsNow is the proposals open, and the last refusal past a cap if
// it came today.
func (s *State) ProposalsNow(now time.Time) model.ChiefProposals {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := model.ChiefProposals{Open: len(s.proposals)}
	if !s.capped.At.IsZero() && !s.capped.At.Before(midnight(now)) {
		c := s.capped
		out.Capped = &c
	}
	return out
}

// Propose keeps a proposal of the chief's desk. One the same as the open one
// for its agent and target is answered as kept already (Repeat); a different
// one takes its place.
func (s *State) Propose(req model.ProposeRequest, from FromDesk, now time.Time) (model.Proposed, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	b := newBatch()
	made, err := s.propose(b, req, from, now)
	if err != nil {
		return model.Proposed{}, err
	}
	if !made.repeat {
		if err := s.commit(b, now); err != nil {
			s.settle(false, now)
			return model.Proposed{}, fmt.Errorf("keep the proposal: %w", err)
		}
		s.settle(true, now)
	}
	v, err := s.proposalNow(made.p)
	if err != nil {
		return model.Proposed{}, err
	}
	return model.Proposed{Proposal: v, Repeat: made.repeat, Superseded: made.superseded}, nil
}

// made is a proposal as propose left it: new or Repeat of the open one, and
// the one it superseded.
type made struct {
	p          store.Proposal
	repeat     bool
	superseded string
}

// propose checks req, scrubs and cleans its words, and writes it to b with
// its event, superseding the open one for its agent and target; a repeat of
// that one writes nothing. Callers hold mu.
func (s *State) propose(b *batch, req model.ProposeRequest, from FromDesk, now time.Time) (made, error) {
	if req.Kind.OfNoAgent() {
		return s.proposeOwn(b, req, from, now)
	}
	a, err := s.onBoard(req.Agent)
	if err != nil {
		return made{}, err
	}
	rec := recOf(b, a)
	p := store.Proposal{AgentID: rec.ID, Kind: req.Kind, By: model.AuthorChief, Ref: from.Ref, CardVersion: rec.Card.Version, MadeAt: now,
		ExpiresAt: now.Add(proposalLife), State: model.ProposalOpen}
	var payload any
	switch req.Kind {
	case model.ProposalField:
		var to model.FieldValue
		if req.Status != nil {
			return made{}, refuse(ErrInvalid, "a field proposal sets no status")
		}
		if p.Target, to, p.Against, p.Scrubbed, err = s.proposedField(b, rec, req); err != nil {
			return made{}, err
		}
		payload = to
	case model.ProposalStatus:
		var st model.StatusChange
		if st, p.Against, err = proposedStatus(rec, req, now); err != nil {
			return made{}, err
		}
		if !st.Until.IsZero() && st.Until.Before(p.ExpiresAt) {
			p.ExpiresAt = st.Until
		}
		payload = st
	case model.ProposalLesson, model.ProposalInstructions, model.ProposalLibrary: // proposeOwn's
		fallthrough
	default:
		return made{}, refuse(ErrInvalid, "attn takes field, status, lesson and instructions proposals, not %q", textutil.Clean(string(req.Kind), 20))
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return made{}, fmt.Errorf("encode a proposal: %w", err)
	}
	p.Payload = string(raw)
	p.Hash = proposalHash(p)
	if err := s.sayWhy(&p, req.Why); err != nil {
		return made{}, err
	}
	if p.Evidence, err = s.evidence(rec.ID, req.Events); err != nil {
		return made{}, err
	}
	if err := s.declinedLately(p.Hash, now); err != nil {
		return made{}, err
	}
	old, open := s.openFor(b, p.AgentID, p.Kind, p.Target)
	if open && old.Hash == p.Hash {
		return made{p: old, repeat: true}, nil
	}
	if err := s.proposalRoom(b, from, open, now); err != nil {
		return made{}, err
	}
	p.ID = newProposalID()
	out := made{p: p}
	if open {
		old.SupersededBy, out.superseded = p.ID, old.ID
		if err := endProposal(b, rec, old, model.ProposalSuperseded, "another proposal took its place", store.SourceChief, now); err != nil {
			return made{}, err
		}
	}
	b.proposals = append(b.proposals, p)
	return out, b.event(rec, now, store.SourceChief, store.EventProposalMade, proposalEvent(p, doesWords(p)))
}

// sayWhy gives p its why, scrubbed and cut to a line.
func (s *State) sayWhy(p *store.Proposal, why string) error {
	why, scrubbed := s.scrub(why)
	if p.Why = textutil.Clean(why, maxWhyRunes); p.Why == "" {
		return refuse(ErrInvalid, "a proposal says why, in a line")
	}
	p.Scrubbed += scrubbed
	return nil
}

// onBoard returns agent id where it is on the board and isn't the chief's
// desk: what a proposal may be made for. Callers hold mu.
func (s *State) onBoard(id string) (agent, error) {
	a, err := s.followed(id)
	switch {
	case err != nil:
		return agent{}, err
	case s.isChief(id):
		return agent{}, refuse(ErrInvalid, "that is your own desk: propose changes to the agents on the board")
	case !s.view(a).State.OnBoard():
		return agent{}, refuse(ErrInvalid, "it is off the board (%s): attn proposes changes only for agents on it", s.view(a).State)
	}
	return a, nil
}

// recOf is a's row as b leaves it. Callers hold mu.
func recOf(b *batch, a agent) store.Agent {
	if rec, ok := b.agents[a.rec.ID]; ok {
		return rec
	}
	return a.rec
}

// proposedField checks a field proposal against rec's card: a field you
// wrote, or the title or done-when whoever wrote them, set to a value it
// doesn't hold already, cleaned to a card's bounds and scrubbed. It returns
// the field, the value, what it is made against and the secrets scrubbed.
// Callers hold mu.
func (s *State) proposedField(b *batch, rec store.Agent, req model.ProposeRequest) (string, model.FieldValue, string, int, error) {
	name := req.Field
	if err := proposable(name); err != nil {
		return "", model.FieldValue{}, "", 0, err
	}
	was, err := s.cardFields(rec.ID)
	if err != nil {
		return "", model.FieldValue{}, "", 0, err
	}
	for _, f := range b.cardFields {
		if f.agentID == rec.ID {
			was[f.field.Name] = f.field
		}
	}
	cur, written := was[name]
	if yours := written && cur.By == model.AuthorYou && !emptyValue(cur.Value); chiefWrites(name) && !yours {
		return "", model.FieldValue{}, "", 0, refuse(ErrNotYours, "the person didn't write its %s: write it yourself with write_card", model.FieldLabel(name))
	}
	to, scrubbed, err := s.fieldValue(name, req)
	if err != nil {
		return "", model.FieldValue{}, "", 0, err
	}
	writes, err := fieldWrites(patchOf(name, to), rec.Title)
	if err != nil {
		return "", model.FieldValue{}, "", 0, err
	}
	if writes[0].value == valueOf(cur, written, name) {
		return "", model.FieldValue{}, "", 0, refuse(ErrInvalid, "its %s says that already", model.FieldLabel(name))
	}
	return name, valueIn(name, writes[0].value), fieldAgainst(name, was), scrubbed, nil
}

// proposable refuses a field no proposal changes.
func proposable(name string) error {
	switch name {
	case model.FieldTitle, model.FieldGoal, model.FieldDoneWhen, model.FieldStands, model.FieldNextStep, model.FieldNeeds, model.FieldDecisions:
		return nil
	case model.FieldLinks:
		return refuse(ErrInvalid, "attn takes no proposals of links yet")
	}
	return refuse(ErrInvalid, "a card has no field %q", textutil.Clean(name, 20))
}

// chiefWrites reports whether the chief writes field name itself where you
// haven't: every field but the title and done-when, which it only proposes.
func chiefWrites(name string) bool { return name != model.FieldTitle && name != model.FieldDoneWhen }

// fieldValue is req's value for field name, scrubbed, and how many secrets
// the scrubber took: items for decisions, a value for any other field.
func (s *State) fieldValue(name string, req model.ProposeRequest) (model.FieldValue, int, error) {
	if name == model.FieldDecisions {
		switch {
		case req.Value != nil:
			return model.FieldValue{}, 0, refuse(ErrInvalid, "decisions take items, not a value")
		case req.Items == nil:
			// A forgotten argument would read as clearing them all.
			return model.FieldValue{}, 0, refuse(ErrInvalid, "give the items decisions would hold: an empty list clears them")
		}
		items, total := make([]string, 0, len(req.Items)), 0
		for _, item := range req.Items {
			clean, n := s.scrub(item)
			items, total = append(items, clean), total+n
		}
		return model.FieldValue{Items: items}, total, nil
	}
	switch {
	case req.Items != nil:
		return model.FieldValue{}, 0, refuse(ErrInvalid, "items go with decisions; its %s takes a value", model.FieldLabel(name))
	case req.Value == nil:
		return model.FieldValue{}, 0, refuse(ErrInvalid, "a field proposal gives the value it would write")
	}
	text, n := s.scrub(*req.Value)
	return model.FieldValue{Text: text}, n, nil
}

// patchOf is a card write of v to field name.
func patchOf(name string, v model.FieldValue) model.CardPatch {
	var p model.CardPatch
	text := v.Text
	switch name {
	case model.FieldDecisions:
		items := append([]string{}, v.Items...)
		p.Decisions = &items
	case model.FieldTitle:
		p.Title = &text
	case model.FieldGoal:
		p.Goal = &text
	case model.FieldDoneWhen:
		p.DoneWhen = &text
	case model.FieldStands:
		p.Stands = &text
	case model.FieldNextStep:
		p.NextStep = &text
	case model.FieldNeeds:
		p.Needs = &text
	}
	return p
}

// valueIn is field name's stored value as a proposal shows it.
func valueIn(name, value string) model.FieldValue {
	if name != model.FieldDecisions {
		return model.FieldValue{Text: value}
	}
	var items []string
	if json.Unmarshal([]byte(value), &items) != nil || len(items) == 0 {
		return model.FieldValue{}
	}
	return model.FieldValue{Items: items}
}

// fieldAgainst is what a field proposal is made against: the field's own
// version (0 where never written), which only a write of that field moves.
func fieldAgainst(name string, was map[string]store.CardField) string {
	return fmt.Sprintf("field:%s@%d", name, was[name].Version)
}

// statusAgainst is what a status proposal is made against: the agent's
// status, when it was set, and its conversation.
func statusAgainst(rec store.Agent) string { return statusOf(rec) + ":" + rec.SessionID }

// statusOf is the status part of statusAgainst.
func statusOf(rec store.Agent) string {
	return fmt.Sprintf("status:%s@%d", rec.Intent.Kind, rec.Intent.At.UnixMilli())
}

// statusMoved says how status proposal p no longer holds for rec: a status
// set since, or another conversation; "" while it holds. Conversations are
// told apart only where both are named: a run naming none for now, as the
// proposal was made or since, moves nothing.
func statusMoved(rec store.Agent, p store.Proposal) string {
	session, ok := strings.CutPrefix(p.Against, statusOf(rec)+":")
	switch {
	case !ok:
		return statusWords(rec)
	case session != "" && rec.SessionID != "" && session != rec.SessionID:
		return "it began another conversation since"
	}
	return ""
}

// proposedStatus checks a status proposal as its action would check it, and
// that it changes rec's status. It returns the change, cleaned, and what it
// is made against.
func proposedStatus(rec store.Agent, req model.ProposeRequest, now time.Time) (model.StatusChange, string, error) {
	switch {
	case req.Status == nil:
		return model.StatusChange{}, "", refuse(ErrInvalid, "a status proposal gives its status: done, drop or wait")
	case req.Field != "" || req.Value != nil || req.Items != nil:
		return model.StatusChange{}, "", refuse(ErrInvalid, "a status proposal changes no field")
	}
	st := *req.Status
	switch st.Action {
	case model.ActionDone, model.ActionDrop, model.ActionWait:
	default:
		return model.StatusChange{}, "", refuse(ErrInvalid, "a status proposal is done, drop or wait, not %q", textutil.Clean(st.Action, 20))
	}
	to, err := intentFor(st.Action, st.Request(), now)
	if err != nil {
		return model.StatusChange{}, "", err
	}
	if rec.Intent.Same(to) {
		return model.StatusChange{}, "", refuse(ErrInvalid, "it is %s already", model.StateOf(to.Kind, model.ActivityUnknown))
	}
	return model.StatusChange{Action: st.Action, On: to.WaitingOn, Until: to.Until, Note: to.Note}, statusAgainst(rec), nil
}

// scrub is s with the secrets the scrubber knows removed, and how many.
func (s *State) scrub(text string) (string, int) {
	if s.opts.Scrub == nil {
		return text, 0
	}
	return s.opts.Scrub(text)
}

// evidence checks the events a proposal names: 5 at most, each one of agent
// id's.
func (s *State) evidence(id string, seqs []int64) ([]int64, error) {
	seqs = slices.Compact(slices.Sorted(slices.Values(seqs)))
	if len(seqs) > maxEvidence {
		return nil, refuse(ErrInvalid, "a proposal names %d events at most, not %d", maxEvidence, len(seqs))
	}
	ctx, cancel := storeCtx()
	defer cancel()
	events, err := s.store.EventsAt(ctx, seqs)
	if err != nil {
		return nil, err
	}
	for _, seq := range seqs {
		if !slices.ContainsFunc(events, func(e store.Event) bool { return e.Seq == seq && e.AgentID == id }) {
			return nil, refuse(ErrInvalid, "event %d isn't one of its events", seq)
		}
	}
	return seqs, nil
}

// declinedLately refuses a proposal with hash you declined in the last 7
// days.
func (s *State) declinedLately(hash string, now time.Time) error {
	ctx, cancel := storeCtx()
	defer cancel()
	at, err := s.store.Declined(ctx, hash, now.Add(-declinedFor))
	if err != nil || at.IsZero() {
		return err
	}
	return refuse(ErrDeclined, "the person declined this on %s: don't propose it again before %s",
		at.Local().Format("Jan 2 15:04"), at.Add(declinedFor).Local().Format("Jan 2 15:04"))
}

// proposalRoom refuses a proposal past a cap: those made this desk turn and
// today (with b's), and those open at once, unless it supersedes one.
// Callers hold mu.
func (s *State) proposalRoom(b *batch, from FromDesk, superseding bool, now time.Time) error {
	fresh := 0
	for _, p := range b.proposals {
		if p.State == model.ProposalOpen {
			fresh++
		}
	}
	day, turn, err := counted(s.store.ProposalsMade, from, now)
	if err != nil {
		return err
	}
	var why string
	switch {
	case day+fresh >= proposalsADay:
		why = fmt.Sprintf("you made %d proposals today, the most a day: propose it tomorrow", proposalsADay)
	case turn+fresh >= proposalsATurn:
		why = fmt.Sprintf("you made %d proposals this turn, the most a turn: propose what matters most", proposalsATurn)
	case !superseding && len(s.openNow(b)) >= proposalsAtOnce:
		why = fmt.Sprintf("%d proposals wait on the person, the most open at once: wait for their answers", proposalsAtOnce)
	default:
		return nil
	}
	return s.capRefused("proposals", why, day+fresh, now)
}

// deskRoom refuses a card write of the desk's past a cap: this desk turn's
// and today's. Callers hold mu.
func (s *State) deskRoom(from FromDesk, now time.Time) error {
	day, turn, err := counted(s.store.DeskCardWrites, from, now)
	if err != nil {
		return err
	}
	var why string
	switch {
	case day >= deskWritesADay:
		why = fmt.Sprintf("you wrote cards %d times today, the most a day: write it tomorrow", deskWritesADay)
	case turn >= deskWritesATurn:
		why = fmt.Sprintf("you wrote cards %d times this turn, the most a turn: write what matters most", deskWritesATurn)
	default:
		return nil
	}
	return s.capRefused("write_card", why, day, now)
}

// counted is count since local midnight and since the desk's turn began
// (none when it runs no turn).
func counted(count func(context.Context, time.Time) (int, error), from FromDesk, now time.Time) (int, int, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	day, err := count(ctx, midnight(now))
	if err != nil || from.Turn.IsZero() {
		return day, 0, err
	}
	turn, err := count(ctx, from.Turn)
	return day, turn, err
}

// capRefused refuses past a cap, saying why, noted for the chief's view and
// logged once a day for each cap, by counts alone. Callers hold mu.
func (s *State) capRefused(which, why string, today int, now time.Time) error {
	s.capped = model.ProposalsCapped{At: now, Why: why}
	if at, ok := s.capLogged[which]; !ok || at.Before(midnight(now)) {
		s.capLogged[which] = now
		s.log.Warn("refused the chief past a cap", "cap", which, "today", today, "open", len(s.proposals))
	}
	return refuse(ErrCapped, "%s", why)
}

// midnight is the local day's start at t.
func midnight(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}

// proposalHash is what a repeat of p is known by: its agent, kind, target
// and payload.
func proposalHash(p store.Proposal) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{"attn/proposal/v1", p.AgentID, string(p.Kind), p.Target, p.Payload}, "\x00")))
	return hex.EncodeToString(sum[:])
}

func newProposalID() string {
	var b [6]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails
	return "p-" + hex.EncodeToString(b[:])
}

// openNow is the open proposals as b leaves them, oldest first. Callers
// hold mu.
func (s *State) openNow(b *batch) []store.Proposal {
	open := maps.Clone(s.proposals)
	for _, p := range b.proposals {
		if p.State == model.ProposalOpen {
			open[p.ID] = p
		} else {
			delete(open, p.ID)
		}
	}
	out := slices.Collect(maps.Values(open))
	slices.SortFunc(out, cmpProposals)
	return out
}

func cmpProposals(x, y store.Proposal) int {
	if c := x.MadeAt.Compare(y.MadeAt); c != 0 {
		return c
	}
	return strings.Compare(x.ID, y.ID)
}

// openFor is the open proposal of agent id for kind and target, as b leaves
// them. Callers hold mu.
func (s *State) openFor(b *batch, id string, kind model.ProposalKind, target string) (store.Proposal, bool) {
	for _, p := range s.openNow(b) {
		if p.AgentID == id && p.Kind == kind && p.Target == target {
			return p, true
		}
	}
	return store.Proposal{}, false
}

// endProposal ends p in state, with attn's words why, by source, on rec, to
// b with its event, which one of no agent has none of.
func endProposal(b *batch, rec store.Agent, p store.Proposal, state model.ProposalState, detail string, source store.Source, now time.Time) error {
	p.State, p.Detail, p.EndedAt = state, detail, now
	b.proposals = append(b.proposals, p)
	if p.Kind.OfNoAgent() {
		return nil
	}
	words := detail
	switch state {
	case model.ProposalAccepted:
		words = didWords(p)
	case model.ProposalDeclined:
		words = doesWords(p)
	case model.ProposalOpen, model.ProposalExpired, model.ProposalSuperseded:
	}
	return b.event(rec, now, source, proposalEvents[state], proposalEvent(p, words))
}

func proposalEvent(p store.Proposal, words string) proposalPayload {
	return proposalPayload{Proposal: p.ID, Kind: p.Kind, Target: p.Target, Words: words}
}

// keepProposals takes in the proposals b wrote. Callers hold mu.
func (s *State) keepProposals(b *batch) {
	for _, p := range b.proposals {
		if p.State == model.ProposalOpen {
			s.proposals[p.ID] = p
		} else {
			delete(s.proposals, p.ID)
		}
	}
}

// moveProposals gives agent from's open proposals to into, which it merged
// into, as attn.db does.
func (s *State) moveProposals(from, into string) {
	for id, p := range s.proposals {
		if p.AgentID == from {
			p.AgentID = into
			s.proposals[id] = p
		}
	}
}

// proposalsMoved expires, to b, the open proposals what b writes moves on: a
// field proposal on a field it writes, and a status proposal of an agent
// whose status it sets, every one of an agent it marks done or drops. The
// proposal b accepts is left to its acceptance. Callers hold mu.
func (s *State) proposalsMoved(b *batch, now time.Time) error {
	if len(s.proposals) == 0 {
		return nil
	}
	for _, f := range b.cardFields {
		for _, p := range s.openNow(b) {
			if p.AgentID != f.agentID || p.Kind != model.ProposalField || p.Target != f.field.Name || p.ID == b.accepting {
				continue
			}
			if err := endProposal(b, b.agents[p.AgentID], p, model.ProposalExpired, writtenWords(f.field), store.SourceAttn, now); err != nil {
				return err
			}
		}
	}
	for _, id := range b.intents {
		rec := b.agents[id]
		for _, p := range s.openNow(b) {
			if p.AgentID != id || p.ID == b.accepting || (p.Kind != model.ProposalStatus && !archived(rec)) {
				continue
			}
			if err := endProposal(b, rec, p, model.ProposalExpired, statusWords(rec), store.SourceAttn, now); err != nil {
				return err
			}
		}
	}
	return nil
}

// observedProposals expires, to b, the open proposals of agents next shows
// off the board, and the status proposals of agents that began a turn of
// their own, or whose status or conversation moved, since they were made. A
// merged agent's proposals are judged, and expired, as the agent it merges
// into, which they move to with it: never on its own row, which the merge
// drops. A restart's first observation has nothing to judge a turn from, so
// it expires none for that. Callers hold mu.
func (s *State) observedProposals(b *batch, next map[string]agent, now time.Time) error {
	merged := make(map[string]string, len(b.merges))
	for _, m := range b.merges {
		merged[m.from] = m.into
	}
	for _, p := range s.openNow(b) {
		if p.Kind.OfNoAgent() {
			continue
		}
		if into, ok := merged[p.AgentID]; ok {
			p.AgentID = into
		}
		a, ok := next[p.AgentID]
		var why string
		switch {
		case !ok || !s.view(a).State.OnBoard():
			why = "it left the board"
		case p.Kind != model.ProposalStatus:
			continue
		case s.beganTurn(a, p.MadeAt):
			why = "it began a turn of its own since"
		default:
			if why = statusMoved(a.rec, p); why == "" {
				continue
			}
		}
		rec, err := s.observedRec(b, next, p.AgentID)
		if err != nil {
			return err
		}
		if err := endProposal(b, rec, p, model.ProposalExpired, why, store.SourceAttn, now); err != nil {
			return err
		}
	}
	return nil
}

// observedRec is agent id's row as an observation leaves it: as b writes
// it, as next holds it, as the state follows it, or as attn.db keeps it.
// Callers hold mu.
func (s *State) observedRec(b *batch, next map[string]agent, id string) (store.Agent, error) {
	if rec, ok := b.agents[id]; ok {
		return rec, nil
	}
	if a, ok := next[id]; ok {
		return a.rec, nil
	}
	a, err := s.followed(id)
	return a.rec, err
}

// expireProposals expires the proposals whose time has come and reports
// whether any did. One whose agent attn.db no longer has ends with no event
// to tell, so it can't hold up the rest. Callers hold mu.
func (s *State) expireProposals(now time.Time) bool {
	b := newBatch()
	var orphans []store.Proposal
	for _, p := range s.openNow(b) {
		if p.ExpiresAt.After(now) {
			continue
		}
		if p.Kind.OfNoAgent() {
			_ = endProposal(b, store.Agent{}, p, model.ProposalExpired, agedWords(p), store.SourceAttn, now) // it writes no event, so it can't fail
			continue
		}
		a, err := s.followed(p.AgentID)
		switch {
		case errors.Is(err, ErrNotFound):
			gone := endedNow(p, model.ProposalExpired, now)
			gone.Detail = agedWords(p)
			b.proposals, orphans = append(b.proposals, gone), append(orphans, p)
			continue
		case err == nil:
			err = endProposal(b, recOf(b, a), p, model.ProposalExpired, agedWords(p), store.SourceAttn, now)
		}
		if err != nil {
			s.stored(err, now)
			return false
		}
	}
	if len(b.proposals) == 0 {
		return false
	}
	if err := s.commit(b, now); err != nil {
		return false
	}
	for _, p := range orphans {
		s.log.Warn("expired a proposal of an agent attn no longer has", "proposal", p.ID, "agent", p.AgentID)
	}
	return true
}

// nextProposalExpiry is when the next open proposal expires; zero for none.
// Callers hold mu.
func (s *State) nextProposalExpiry() time.Time {
	var next time.Time
	for _, p := range s.proposals {
		if next.IsZero() || p.ExpiresAt.Before(next) {
			next = p.ExpiresAt
		}
	}
	return next
}

// AcceptProposal does what proposal id shows, once, as you, in one write
// with its acceptance: a field written as yours at the card's version now,
// or a status through its action under the key proposal:<id>, process
// saying what becomes of a hosted agent's Claude. One accepted already is
// answered as it is; one ended otherwise is ErrProposalEnded; one whose
// field or agent moved on is expired and ErrProposalStale. The action's own
// refusals leave it open.
func (s *State) AcceptProposal(id string, process model.ProcessChoice, now time.Time) (model.ProposalAnswer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	p, err := s.answerable(id, model.ProposalAccepted)
	if err != nil || p.State != model.ProposalOpen {
		return s.answered(p, err)
	}
	if p.Kind.OfNoAgent() {
		return model.ProposalAnswer{}, refuse(ErrInvalid, "proposal %s is about no agent", p.ID)
	}
	if err := s.stillBound(p, now); err != nil {
		return model.ProposalAnswer{}, err
	}
	if p.Kind == model.ProposalStatus {
		var st model.StatusChange
		if err := json.Unmarshal([]byte(p.Payload), &st); err != nil {
			return model.ProposalAnswer{}, fmt.Errorf("read proposal %s: %w", p.ID, err)
		}
		req := st.Request()
		req.Process = process
		res, err := s.act(p.AgentID, st.Action, req, "proposal:"+p.ID, now, acting{source: store.SourceYou, accepting: &p})
		if err != nil {
			return model.ProposalAnswer{}, err
		}
		v, err := s.proposalNow(endedNow(p, model.ProposalAccepted, now))
		return model.ProposalAnswer{Proposal: v, Action: &res}, err
	}
	if process != "" {
		return model.ProposalAnswer{}, refuse(ErrInvalid, "a field proposal takes no process: it goes with done and drop")
	}
	c, err := s.acceptField(p, now)
	if err != nil {
		return model.ProposalAnswer{}, err
	}
	v, err := s.proposalNow(endedNow(p, model.ProposalAccepted, now))
	return model.ProposalAnswer{Proposal: v, Card: &c}, err
}

// DeclineProposal declines proposal id, changing nothing on its agent; one
// declined already is answered as it is, and one ended otherwise is
// ErrProposalEnded.
func (s *State) DeclineProposal(id string, now time.Time) (model.ProposalAnswer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	p, err := s.answerable(id, model.ProposalDeclined)
	if err != nil || p.State != model.ProposalOpen {
		return s.answered(p, err)
	}
	var a agent
	if !p.Kind.OfNoAgent() {
		if a, err = s.followed(p.AgentID); err != nil {
			return model.ProposalAnswer{}, err
		}
	}
	b := newBatch()
	if err := endProposal(b, a.rec, p, model.ProposalDeclined, "", store.SourceYou, now); err != nil {
		return model.ProposalAnswer{}, err
	}
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
		return model.ProposalAnswer{}, fmt.Errorf("decline proposal %s: %w", p.ID, err)
	}
	s.settle(true, now)
	v, err := s.proposalNow(endedNow(p, model.ProposalDeclined, now))
	return model.ProposalAnswer{Proposal: v}, err
}

// answerable is proposal id: open, or ended as answer would end it (which
// answers as it is); ended any other way, ErrProposalEnded. Callers hold mu.
func (s *State) answerable(id string, answer model.ProposalState) (store.Proposal, error) {
	if p, ok := s.proposals[id]; ok {
		return p, nil
	}
	ctx, cancel := storeCtx()
	defer cancel()
	p, err := s.store.Proposal(ctx, id)
	switch {
	case isNotFound(err):
		return store.Proposal{}, refuse(ErrNotFound, "no proposal %s", id)
	case err != nil:
		return store.Proposal{}, err
	case p.State != answer:
		return store.Proposal{}, refuse(ErrProposalEnded, "it was %s already: %s", p.State, endedWords(p))
	}
	return p, nil
}

// answered is the answer to a proposal answered already, or err. Callers
// hold mu.
func (s *State) answered(p store.Proposal, err error) (model.ProposalAnswer, error) {
	if err != nil {
		return model.ProposalAnswer{}, err
	}
	v, err := s.proposalNow(p)
	return model.ProposalAnswer{Proposal: v}, err
}

// endedNow is p as answering it at now leaves it.
func endedNow(p store.Proposal, state model.ProposalState, now time.Time) store.Proposal {
	p.State, p.EndedAt = state, now
	return p
}

// stillBound checks, as a backstop, that what p was made against still
// stands: its agent on the board, and its field's version or its agent's
// status and conversation as they were. One moved on is expired, saying
// why, and refused. Callers hold mu.
func (s *State) stillBound(p store.Proposal, now time.Time) error {
	a, err := s.followed(p.AgentID)
	if err != nil {
		return err
	}
	why := ""
	switch {
	case !s.view(a).State.OnBoard():
		why = "it left the board"
	case p.Kind == model.ProposalStatus:
		why = statusMoved(a.rec, p)
	case p.Kind == model.ProposalField:
		was, err := s.cardFields(p.AgentID)
		if err != nil {
			return err
		}
		if fieldAgainst(p.Target, was) != p.Against {
			why = writtenWords(was[p.Target])
		}
	}
	if why == "" {
		return nil
	}
	b := newBatch()
	if err := endProposal(b, a.rec, p, model.ProposalExpired, why, store.SourceAttn, now); err != nil {
		return err
	}
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
		return fmt.Errorf("expire proposal %s: %w", p.ID, err)
	}
	s.settle(true, now)
	return refuse(ErrProposalStale, "%s", why)
}

// acceptField writes p's field as yours at the card's version now, with p's
// acceptance, and returns the card. Callers hold mu.
func (s *State) acceptField(p store.Proposal, now time.Time) (model.Card, error) {
	var v model.FieldValue
	if err := json.Unmarshal([]byte(p.Payload), &v); err != nil {
		return model.Card{}, fmt.Errorf("read proposal %s: %w", p.ID, err)
	}
	a, err := s.followed(p.AgentID)
	if err != nil {
		return model.Card{}, err
	}
	was, err := s.cardFields(p.AgentID)
	if err != nil {
		return model.Card{}, err
	}
	b := newBatch()
	if a.rec, err = writeCard(b, a.rec, was, model.AuthorYou, writeNote{proposal: p.ID}, patchOf(p.Target, v), now); err != nil {
		return model.Card{}, err
	}
	if err := accept(b, p, a.rec, now); err != nil {
		return model.Card{}, err
	}
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
		return model.Card{}, fmt.Errorf("accept proposal %s: %w", p.ID, err)
	}
	if written, ok := b.agents[a.rec.ID]; ok {
		a.rec = written
	}
	s.take(a)
	s.settle(true, now)
	fields := maps.Clone(was)
	for _, f := range b.cardFields {
		fields[f.field.Name] = f.field
	}
	return cardOf(a.rec, slices.Collect(maps.Values(fields)), b.cardVersions, a.rec.CardSeen)
}

// accept writes p's acceptance to b, beside the effect b writes, which then
// leaves p alone.
func accept(b *batch, p store.Proposal, rec store.Agent, now time.Time) error {
	b.accepting = p.ID
	return endProposal(b, rec, p, model.ProposalAccepted, "", store.SourceYou, now)
}

// Proposals is a page of the proposals, newest first, each as clients show
// it.
func (s *State) Proposals(q model.ProposalsQuery) (model.Proposals, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	rows, err := s.store.ProposalList(ctx, q.State, q.Agent, q.Before, q.Limit+1)
	if isNotFound(err) {
		return model.Proposals{}, refuse(ErrNotFound, "no proposal %s to read on from", q.Before)
	}
	if err != nil {
		return model.Proposals{}, err
	}
	out := model.Proposals{Seq: s.Seq(), Proposals: make([]model.Proposal, 0, min(len(rows), q.Limit))}
	if len(rows) > q.Limit {
		rows = rows[:q.Limit]
		out.Before = rows[len(rows)-1].ID
	}
	views, err := s.proposalViews(rows)
	out.Proposals = append(out.Proposals, views...)
	return out, err
}

// agentShown returns agent id as clients see it, zero when attn no longer keeps
// it. Callers hold mu.
func (s *State) agentShown(id string) model.Agent {
	a, err := s.followed(id)
	if err != nil {
		return model.Agent{}
	}
	return s.view(a)
}

// proposalNow is p as clients show it. Callers hold mu, which it keeps.
func (s *State) proposalNow(p store.Proposal) (model.Proposal, error) {
	views, err := s.viewsOf([]store.Proposal{p}, s.agentShown)
	if err != nil {
		return model.Proposal{}, err
	}
	return views[0], nil
}

// proposalViews is rows as clients show them.
func (s *State) proposalViews(rows []store.Proposal) ([]model.Proposal, error) {
	return s.viewsOf(rows, func(id string) model.Agent {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.agentShown(id)
	})
}

// viewsOf is rows as clients show them: each agent's title, a field's value
// now beside the one proposed, and the evidence in words.
func (s *State) viewsOf(rows []store.Proposal, agent func(string) model.Agent) ([]model.Proposal, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	var seqs []int64
	var agents []string
	for _, p := range rows {
		seqs = append(seqs, p.Evidence...)
		if p.Kind == model.ProposalField && !slices.Contains(agents, p.AgentID) {
			agents = append(agents, p.AgentID)
		}
	}
	read, err := s.store.CardFieldsOf(ctx, agents)
	if err != nil {
		return nil, err
	}
	fields := make(map[string]map[string]store.CardField, len(read))
	for id, fs := range read {
		fields[id] = make(map[string]store.CardField, len(fs))
		for _, f := range fs {
			fields[id][f.Name] = f
		}
	}
	events, err := s.store.EventsAt(ctx, seqs)
	if err != nil {
		return nil, err
	}
	shown := map[string]model.Agent{}
	out := make([]model.Proposal, 0, len(rows))
	for _, p := range rows {
		if p.Kind.OfNoAgent() {
			v, err := s.ownView(ctx, p)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
			continue
		}
		if _, ok := shown[p.AgentID]; !ok {
			shown[p.AgentID] = agent(p.AgentID)
		}
		v, err := proposalView(p, shown[p.AgentID], fields[p.AgentID], events)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// proposalView is p, on agent a, as clients show it.
func proposalView(p store.Proposal, a model.Agent, was map[string]store.CardField, events []store.Event) (model.Proposal, error) {
	v := model.Proposal{
		ID: p.ID, Agent: p.AgentID, Title: a.Title, Kind: p.Kind, Target: p.Target, Does: doesWords(p), Why: p.Why,
		Evidence: []model.Evidence{}, By: p.By, MadeAt: stamp(p.MadeAt), ExpiresAt: stamp(p.ExpiresAt), State: p.State,
		Detail: p.Detail, EndedAt: stamp(p.EndedAt),
	}
	switch p.Kind {
	case model.ProposalField:
		var to model.FieldValue
		if err := json.Unmarshal([]byte(p.Payload), &to); err != nil {
			return model.Proposal{}, fmt.Errorf("read proposal %s: %w", p.ID, err)
		}
		cur, written := was[p.Target]
		v.Field = &model.FieldChange{Name: p.Target, To: to, Now: valueIn(p.Target, valueOf(cur, written, p.Target)), NowBy: cur.By}
		if p.Target == model.FieldTitle && emptyValue(cur.Value) {
			// No title of yours: the card shows its harness's own.
			v.Field.Now, v.Field.NowBy = model.FieldValue{Text: a.Title}, model.AuthorClaude
		}
	case model.ProposalStatus:
		var st model.StatusChange
		if err := json.Unmarshal([]byte(p.Payload), &st); err != nil {
			return model.Proposal{}, fmt.Errorf("read proposal %s: %w", p.ID, err)
		}
		st.Until = stamp(st.Until)
		v.Status, v.Does = &st, st.Does()
	case model.ProposalLesson, model.ProposalInstructions, model.ProposalLibrary: // ownView's
	}
	for _, e := range events {
		if slices.Contains(p.Evidence, e.Seq) {
			v.Evidence = append(v.Evidence, model.Evidence{Seq: e.Seq, Words: summary(e, a.Harness)})
		}
	}
	return v, nil
}

// doesWords is what p would do, in attn's words, never its value: "a new
// title", "mark it done", "waiting on CI".
func doesWords(p store.Proposal) string {
	switch p.Kind {
	case model.ProposalField:
		return fieldDoes(p.Target)
	case model.ProposalLesson:
		return "keep a lesson for future work"
	case model.ProposalInstructions:
		return "change the chief's instructions"
	case model.ProposalLibrary:
		if strings.HasPrefix(p.Target, model.LibraryFolder(model.LibraryRule)+"/") {
			return "add a rule to your library"
		}
		return "add a workflow to your library"
	case model.ProposalStatus:
	}
	var st model.StatusChange
	if json.Unmarshal([]byte(p.Payload), &st) != nil {
		return "a new status"
	}
	switch st.On {
	case model.WaitingOnTime:
		return "waiting until a time"
	case model.WaitingOnOther:
		return "waiting on something else"
	case model.WaitingOnCI, model.WaitingOnReview, model.WaitingOnAgent, model.WaitingOnQuota:
	}
	return st.Does()
}

// didWords is what p did once accepted: "a new title", "marked done".
func didWords(p store.Proposal) string {
	switch doesWords(p) {
	case "mark it done":
		return "marked done"
	case "drop it":
		return "dropped"
	}
	return doesWords(p)
}

// fieldDoes is a field proposal in words.
func fieldDoes(name string) string {
	switch name {
	case model.FieldStands:
		return "a new line on where it stands"
	case model.FieldNeeds:
		return "a new line on what it needs from you"
	case model.FieldDecisions:
		return "new decisions"
	case model.FieldDoneWhen:
		return "a new done-when"
	}
	return "a new " + model.FieldLabel(name)
}

// writtenWords says who wrote field f, which moved a proposal on.
func writtenWords(f store.CardField) string {
	label := model.FieldLabel(f.Name)
	switch {
	case f.By == model.AuthorYou && emptyValue(f.Value):
		return "you cleared its " + label
	case f.By == model.AuthorYou:
		return "you wrote its " + label + " since"
	}
	return "the chief wrote its " + label + " since"
}

// statusWords says how rec's status moved a proposal on.
func statusWords(rec store.Agent) string {
	switch rec.Intent.Kind {
	case model.IntentDone:
		return "it was marked done"
	case model.IntentDropped:
		return "it was dropped"
	case model.IntentActive, model.IntentWaiting, model.IntentPaused:
	}
	return "its status changed since"
}

// agedWords says p expired by age: a day unanswered, or the time it would
// wait until came first.
func agedWords(p store.Proposal) string {
	if p.Kind.OfNoAgent() {
		return "a week passed unanswered"
	}
	if p.ExpiresAt.Before(p.MadeAt.Add(proposalLife)) {
		return "the time it would wait until came"
	}
	return "a day passed unanswered"
}

// endedWords is why p ended, in words.
func endedWords(p store.Proposal) string {
	switch {
	case p.Detail != "":
		return p.Detail
	case p.State == model.ProposalDeclined:
		return "you declined it"
	}
	return "you accepted it"
}

// proposalWords describes a proposal's event: made, superseded, accepted,
// declined or expired.
func proposalWords(e store.Event) string {
	var p proposalPayload
	if json.Unmarshal(e.Payload, &p) != nil {
		return strings.ReplaceAll(e.Type, ".", " ")
	}
	switch e.Type {
	case store.EventProposalMade:
		return "the chief proposed " + p.Words
	case store.EventProposalSuperseded:
		return "the chief's proposal was superseded by another"
	case store.EventProposalAccepted:
		return "you accepted the chief's proposal: " + p.Words
	case store.EventProposalDeclined:
		return "you declined the chief's proposal: " + p.Words
	}
	return "the chief's proposal expired: " + p.Words
}
