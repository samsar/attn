package state

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// An agent's view includes its conversations, each with how it ended, and
// its slice of the event log, from attn.db. A conversation's transcript is
// read through its node, which finds it by session and folder.

// MaxEvents is the most events one page of an agent's events holds.
const MaxEvents = 500

// Transcript locates agent id's conversation sessionID (the current one if
// empty) for the caller to read, or returns ErrNotFound.
func (s *State) Transcript(id, sessionID string) (node.TranscriptQuery, error) {
	a, err := s.readAgent(id)
	if err != nil {
		return node.TranscriptQuery{}, err
	}
	q := node.TranscriptQuery{Harness: a.rec.Harness, SessionID: sessionID, Cwd: a.rec.Cwd}
	if sessionID == "" {
		if a.rec.SessionID == "" {
			return node.TranscriptQuery{}, refuse(ErrNotFound, "%s has no conversation yet", id)
		}
		q.SessionID = a.rec.SessionID
		return q, nil
	}
	ctx, cancel := storeCtx()
	defer cancel()
	convs, err := s.store.Conversations(ctx, id)
	if err != nil {
		return node.TranscriptQuery{}, fmt.Errorf("read the conversations of %s: %w", id, err)
	}
	if !slices.ContainsFunc(convs, func(c store.Conversation) bool { return c.SessionID == sessionID }) {
		return node.TranscriptQuery{}, refuse(ErrNotFound, "%s has no conversation %s", id, sessionID)
	}
	return q, nil
}

// Conversations returns every conversation of agent id, most recent first,
// each with when it began and how it ended, as the event log tells.
func (s *State) Conversations(id string) (model.Conversations, error) {
	a, err := s.lookUp(id)
	if err != nil {
		return model.Conversations{}, err
	}
	ctx, cancel := storeCtx()
	defer cancel()
	convs, err := s.store.Conversations(ctx, id)
	if err != nil {
		return model.Conversations{}, fmt.Errorf("read the conversations of %s: %w", id, err)
	}
	life, err := s.store.Lifecycle(ctx, id)
	if err != nil {
		return model.Conversations{}, fmt.Errorf("read the lifecycle of %s: %w", id, err)
	}
	ends := conversationEnds(life)
	out := model.Conversations{Agent: id, Conversations: make([]model.Conversation, 0, len(convs))}
	for i, c := range slices.Backward(convs) {
		conv := model.Conversation{SessionID: c.SessionID, Number: i + 1, StartedAt: stamp(c.StartedAt), End: model.EndUnknown}
		end, ended := ends[c.SessionID]
		switch {
		case c.SessionID == a.rec.SessionID && a.run != "":
			conv.End = model.EndCurrent
		case ended:
			conv.End, conv.EndedAt = end.how, stamp(end.at)
		}
		out.Conversations = append(out.Conversations, conv)
	}
	return out, nil
}

// lookUp returns agent id as followed has it, for a store read that needs
// nothing else of the state: the read runs without holding mu, so the poll's
// Apply doesn't wait on it.
func (s *State) lookUp(id string) (agent, error) {
	return s.readAgent(id)
}

type ending struct {
	how model.ConversationEnd
	at  time.Time
}

// conversationEnds works out from the lifecycle events (oldest first) how each
// conversation ended: replaced in its process, parked, taken back from its job,
// or its process ended. A resumed conversation has ended only if it ended
// since.
func conversationEnds(life []store.Event) map[string]ending {
	ends := map[string]ending{}
	current := ""
	for _, e := range life {
		switch e.Type {
		case store.EventRunEnded:
			var p runPayload
			if json.Unmarshal(e.Payload, &p) != nil || p.Pane || e.SessionID == "" {
				continue // a pane that no longer shows the job: its conversation goes on
			}
			ends[e.SessionID] = ending{how: endOf(p.Exit), at: e.At}
			continue
		case store.EventConversationStarted:
			if current != "" && current != e.SessionID {
				ends[current] = ending{how: model.EndNext, at: e.At}
			}
		case store.EventRunParked:
			if current != "" && current != e.SessionID {
				ends[current] = ending{how: model.EndParked, at: e.At}
			}
		case store.EventRunUnparked:
			if current != "" && current != e.SessionID {
				ends[current] = ending{how: model.EndUnparked, at: e.At}
			}
		case store.EventAdopted, store.EventRunStarted, store.EventMerged:
		}
		if e.SessionID != "" {
			delete(ends, e.SessionID)
			current = e.SessionID
		}
	}
	return ends
}

// endOf maps how a process ended, as the hooks told, to how its conversation
// ended.
func endOf(exit model.Exit) model.ConversationEnd {
	switch exit {
	case model.ExitOnPurpose:
		return model.EndExited
	case model.ExitClosed:
		return model.EndClosed
	case model.ExitVanished:
		return model.EndVanished
	}
	return model.EndProcessEnded
}

// Events returns a page of agent id's events, most recent first: up to limit
// (at most MaxEvents) before seq before, or the newest when before is 0, each
// with a summary in words.
func (s *State) Events(id string, before int64, limit int) (model.AgentEvents, error) {
	a, err := s.lookUp(id)
	if err != nil {
		return model.AgentEvents{}, err
	}
	limit = min(max(limit, 1), MaxEvents)
	ctx, cancel := storeCtx()
	defer cancel()
	events, err := s.store.Events(ctx, id, before, limit+1)
	if err != nil {
		return model.AgentEvents{}, fmt.Errorf("read the events of %s: %w", id, err)
	}
	out := model.AgentEvents{Agent: id, Events: make([]model.AgentEvent, 0, min(len(events), limit)), More: len(events) > limit}
	for _, e := range events[:min(len(events), limit)] {
		out.Events = append(out.Events, model.AgentEvent{
			Seq: e.Seq, At: stamp(e.At), Source: string(e.Source), Type: e.Type, SessionID: e.SessionID,
			Summary: summary(e, a.rec.Harness), Payload: e.Payload,
		})
	}
	return out, nil
}

// summary describes event e of an agent of harness in words, as the Events tab
// shows it.
func summary(e store.Event, harness string) string {
	word := model.HarnessWord(harness)
	switch e.Type {
	case store.EventAdopted:
		var p adoptedPayload
		if json.Unmarshal(e.Payload, &p) == nil {
			return "attn found it: " + doingWords(p.Activity, p.Because, p.Background)
		}
	case store.EventActivity:
		var p activityPayload
		if json.Unmarshal(e.Payload, &p) == nil {
			return doingWords(p.Activity, p.Because, p.Background)
		}
	case store.EventRunStarted:
		var p runPayload
		switch err := json.Unmarshal(e.Payload, &p); {
		case err == nil && p.Afresh:
			return "a new process: attn started its conversation afresh"
		case err == nil && p.Again:
			return "its session is open again"
		}
		return "a new process: its conversation resumed"
	case store.EventRunEnded:
		var p runPayload
		if json.Unmarshal(e.Payload, &p) == nil {
			switch {
			case p.Pane:
				return "the pane showing its background job closed"
			case p.Restart:
				return "its process ended: attn ended it to restart it"
			case p.Move:
				return "its process ended: attn ended it to move it into its tmux"
			}
			return "its process ended: " + endOf(p.Exit).Words()
		}
	case store.EventRunParked:
		return model.EndParked.Words()
	case store.EventRunUnparked:
		return "its session took it back; the background job goes on as another agent"
	case store.EventMerged:
		return "merged with the agent attn had made of its background job"
	case store.EventConversationStarted:
		var p conversationPayload
		if json.Unmarshal(e.Payload, &p) == nil && p.First {
			return "it opened its conversation"
		}
		return "a new conversation in its process: /clear or /resume"
	case store.EventIntent:
		var p intentPayload
		if json.Unmarshal(e.Payload, &p) == nil {
			return intentWords(p)
		}
	case store.EventSeen:
		return "marked read"
	case store.EventUnread:
		return "marked unread"
	case store.EventCard:
		return cardWords(e)
	case store.EventProposalMade, store.EventProposalSuperseded, store.EventProposalAccepted, store.EventProposalDeclined,
		store.EventProposalExpired:
		return proposalWords(e)
	case store.EventReplySent, store.EventReplyDelivered, store.EventReplyUnconfirmed, store.EventReplyFailed:
		var p replyPayload
		if json.Unmarshal(e.Payload, &p) == nil {
			return replyWords(e.Type, p, model.HarnessWordsOf(harness))
		}
	case store.EventResumed, store.EventResumeFailed:
		var p resumePayload
		if json.Unmarshal(e.Payload, &p) == nil {
			return resumeWords(e.Type, p)
		}
	case store.EventRestartAsked, store.EventRestarted, store.EventRestartFailed, store.EventRestartSkipped:
		var p restartPayload
		if json.Unmarshal(e.Payload, &p) == nil {
			return restartWords(e.Type, p, word)
		}
	case store.EventMoveAsked, store.EventMoved, store.EventMoveFailed, store.EventMoveSkipped:
		var p movePayload
		if json.Unmarshal(e.Payload, &p) == nil {
			return moveWords(e.Type, p, harness)
		}
	}
	return strings.ReplaceAll(e.Type, ".", " ")
}

// replyWords describes what became of a reply, a command, or a restart's
// save prompt, sent to an agent of harness h.
func replyWords(typ string, p replyPayload, h model.HarnessWords) string {
	what, word := "your reply", h.Word
	sent, failed := "typed it at its prompt", " wasn't typed: "
	if h.Facts.Queues {
		sent, failed = "put it on "+word+"'s queue", " wasn't delivered: "
	}
	switch {
	case p.Save && typ == store.EventReplySent:
		return "attn asked it to save what it would keep before the restart, and waits for " + word + " to take that"
	case p.Save:
		what = "the save prompt"
	case p.Command:
		what = "your command"
	case p.Of == replyWake && typ == store.EventReplySent:
		return "attn told the chief news of its agents: it " + sent
	case p.Of == replyWake:
		what = "attn's news of its agents"
	case p.Of == replyMessage && typ == store.EventReplySent:
		return "the chief of staff wrote to it: attn " + sent + ", and waits for " + word + " to take it"
	case p.Of == replyMessage:
		what = "the chief's message"
	}
	switch typ {
	case store.EventReplySent:
		if p.Command {
			return "you sent a command: attn " + sent
		}
		return "you replied: attn " + sent + ", and waits for " + word + " to take it"
	case store.EventReplyDelivered:
		return word + " took " + what
	case store.EventReplyFailed:
		return what + failed + p.Detail
	}
	return what + " isn't confirmed: " + p.Detail
}

func doingWords(a model.Activity, b model.Because, background bool) string {
	words := strings.ReplaceAll(string(a), "_", " ")
	switch {
	case b != "":
		words += " · " + strings.ReplaceAll(string(b), "_", " ")
	case background:
		words += " · in the background"
	}
	return words
}

// intentWords describes an intent change: from what to what, why when you
// didn't make it, and, when you archived an agent attn hosts, what became of
// its Claude.
func intentWords(p intentPayload) string {
	to := string(p.To.Kind)
	if p.To.WaitingOn != "" {
		to += " on " + string(p.To.WaitingOn)
	}
	if !p.To.Until.IsZero() {
		to += " until " + p.To.Until.Local().Format("Jan 2 15:04")
	}
	words := string(p.From.Kind) + " → " + to
	if p.Why != "" {
		words += " · " + p.Why
	}
	switch p.Claude {
	case claudeEnded:
		words += " · attn ended its " + model.HarnessWord(p.Harness)
	case claudeKept:
		words += " · you left its " + model.HarnessWord(p.Harness) + " running"
	}
	if p.Turn != "" {
		words += " · " + p.Turn
	}
	return words
}

// cardWords describes a card write: who wrote it, which fields, and the
// version it made; for an edit from before cards had versions, which fields
// it changed.
func cardWords(e store.Event) string {
	who := "you"
	if e.Source == store.SourceChief {
		who = "the chief of staff"
	}
	if e.Source == store.SourceAgent {
		who = "it"
	}
	var p cardPayload
	if json.Unmarshal(e.Payload, &p) == nil && p.Version > 0 {
		labels := make([]string, len(p.Fields))
		for i, f := range p.Fields {
			labels[i] = model.FieldLabel(f)
		}
		return fmt.Sprintf("%s wrote on its card: %s · version %d", who, strings.Join(labels, ", "), p.Version)
	}
	var old editedPayload
	if json.Unmarshal(e.Payload, &old) != nil {
		return "you edited its card"
	}
	var fields []string
	for _, f := range []struct {
		name     string
		from, to string
	}{{"title", old.From.Title, old.To.Title}, {"goal", old.From.Goal, old.To.Goal}, {"done when", old.From.DoneWhen, old.To.DoneWhen}} {
		if f.from != f.to {
			fields = append(fields, f.name)
		}
	}
	if len(fields) == 0 {
		return "you edited its card"
	}
	return "you edited its card: " + strings.Join(fields, ", ")
}
