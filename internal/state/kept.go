package state

import (
	"fmt"
	"maps"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// Claude Code deletes a transcript that goes unused (internal/transcripts). The
// state says whose transcripts there are to keep, and puts on a card what
// only its agent's resume would tell otherwise: that the transcript is gone,
// or soon will be, with no copy of attn's.

// WhyNoTranscript is why attn can't resume a conversation that had begun and
// whose transcript its harness no longer has.
const WhyNoTranscript = "its conversation's transcript is gone"

// LocalConversation is a conversation of an agent on this machine.
type LocalConversation struct {
	SessionID string
	AgentID   string
	// Title is its agent's.
	Title   string
	Harness string
	Cwd     string
	// Current says its agent is in it now, so a resume goes on from it, and
	// Begun, of a current one, that something was said in it.
	Current bool
	Begun   bool
	OnBoard bool
}

// LocalConversations returns every conversation attn knows of the agents on
// this machine, archived ones' too, except the chief of staff's desks'.
func (s *State) LocalConversations() ([]LocalConversation, error) {
	return s.ConversationsOn(s.opts.NodeID)
}

// ConversationsOn is LocalConversations of the agents on host.
func (s *State) ConversationsOn(host string) ([]LocalConversation, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	convs, err := s.store.TokenConversations(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("read the conversations on %s: %w", host, err)
	}
	stored, err := s.loadArchived()
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	recs := make(map[string]store.Agent, len(stored)+len(s.agents))
	titles := make(map[string]string, len(stored)+len(s.agents))
	for _, r := range stored {
		recs[r.Agent.ID], titles[r.Agent.ID] = r.Agent, s.view(endedAgent(r.Agent, r.RunEnded)).Title
	}
	onBoard := map[string]bool{}
	for id, a := range s.agents {
		v := s.view(a)
		recs[id], titles[id], onBoard[id] = a.rec, v.Title, v.State.OnBoard()
	}
	out := make([]LocalConversation, 0, len(convs))
	for _, c := range convs {
		rec, known := recs[c.AgentID]
		if !known || s.isChief(c.AgentID) {
			continue
		}
		current := c.SessionID == rec.SessionID
		out = append(out, LocalConversation{
			SessionID: c.SessionID, AgentID: c.AgentID, Title: titles[c.AgentID], Harness: c.Harness, Cwd: c.Cwd,
			Current: current, Begun: current && rec.Begun, OnBoard: onBoard[c.AgentID],
		})
	}
	return out, nil
}

// LocalConversation returns the conversation agent id is in now, false for an
// agent on another host, one with no conversation yet and the chief of
// staff's desk.
func (s *State) LocalConversation(id string) (LocalConversation, bool) {
	a, err := s.readAgent(id)
	if err != nil || a.rec.SessionID == "" {
		return LocalConversation{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.remote(a) || s.isChief(id) {
		return LocalConversation{}, false
	}
	v := s.view(a)
	return LocalConversation{
		SessionID: a.rec.SessionID, AgentID: id, Title: v.Title, Harness: a.rec.Harness, Cwd: a.rec.Cwd,
		Current: true, Begun: a.rec.Begun, OnBoard: v.State.OnBoard(),
	}, true
}

// TranscriptNote is what a card says of a transcript attn has no copy of and
// won't make: that it is Gone, or how many days until its harness may delete
// it, 0 for today.
type TranscriptNote struct {
	Gone bool
	Days int
}

func (n TranscriptNote) words() string {
	switch {
	case n.Gone:
		return "transcript gone"
	case n.Days <= 0:
		return "transcript goes today"
	}
	return fmt.Sprintf("transcript goes in %dd", n.Days)
}

// NoteTranscripts makes notes, by session id, what cards say of their
// transcripts, reporting whether that changed anything.
func (s *State) NoteTranscripts(notes map[string]TranscriptNote) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if maps.Equal(s.transcriptNotes, notes) {
		return false
	}
	s.transcriptNotes = maps.Clone(notes)
	s.seq++
	return true
}

// transcriptDetail returns d, a's card line in state st, with what there is
// to say of its transcript: only of an agent on the board whose process has
// ended, since a live one keeps its transcript in use, and not after a line
// that says it already. Callers hold mu.
func (s *State) transcriptDetail(a agent, st model.State, d string) string {
	note, ok := s.transcriptNotes[a.rec.SessionID]
	if !ok || !st.OnBoard() || a.activity != model.ActivityEnded || a.rec.ResumeFailed == WhyNoTranscript {
		return d
	}
	if d == "" {
		return note.words()
	}
	return d + " · " + note.words()
}
