package tui

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

func (f *fakeAPI) Proposals(context.Context, model.ProposalsQuery) (model.Proposals, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.noProposals {
		return model.Proposals{}, &client.APIError{Status: http.StatusNotFound}
	}
	return model.Proposals{Proposals: slices.Clone(f.proposals)}, nil
}

func (f *fakeAPI) AcceptProposal(_ context.Context, id string, req model.AcceptRequest) (model.ProposalAnswer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers = append(f.answers, strings.TrimSpace("accept "+id+" "+string(req.Process)+req.Text))
	return model.ProposalAnswer{Action: &f.result}, f.answerErr
}

func (f *fakeAPI) DeclineProposal(_ context.Context, id string) (model.ProposalAnswer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers = append(f.answers, "decline "+id)
	return model.ProposalAnswer{}, f.answerErr
}

func (f *fakeAPI) UndoInstructions(_ context.Context, version int64) (model.Chief, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers = append(f.answers, fmt.Sprintf("take back %d", version))
	return model.Chief{}, f.answerErr
}

func (f *fakeAPI) answered() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.answers)
}

// proposalsFor are proposals for the race agent, newest first: a line of
// yours, a goal too long for a line, a status, and a wait with its note.
func proposalsFor(race model.Agent) []model.Proposal {
	at := func(ago time.Duration) time.Time { return testNow.Add(-ago) }
	field := func(id, name, now, to string, by model.Author, ago time.Duration) model.Proposal {
		return model.Proposal{
			ID: id, Agent: race.ID, Title: race.Title, Kind: model.ProposalField, Target: name, Does: "a new " + name,
			Field: &model.FieldChange{Name: name, To: model.FieldValue{Text: to}, Now: model.FieldValue{Text: now}, NowBy: by},
			Why:   "the soak test failed twice since", MadeAt: at(ago), ExpiresAt: at(ago).Add(24 * time.Hour), State: model.ProposalOpen,
		}
	}
	stands := field("p-00000000000a", model.FieldStands, "pushed; the soak test runs", "the soak test fails the same way twice", model.AuthorYou, 5*time.Minute)
	stands.Evidence = []model.Evidence{{Seq: 812, Words: "its process ended: it exited"}, {Seq: 815, Words: "a new process: its conversation resumed"}}
	goal := field("p-00000000000b", model.FieldGoal, "Refresh tokens without the race.",
		"Refresh tokens without the race between two tabs that both see an expired one, and keep the old token valid for thirty seconds so a request in flight never fails.",
		model.AuthorYou, 40*time.Minute)
	return []model.Proposal{stands, goal,
		{ID: "p-00000000000c", Agent: race.ID, Title: race.Title, Kind: model.ProposalStatus, Does: "waiting on the design review",
			Status: &model.StatusChange{Action: model.ActionWait, On: model.WaitingOnOther, Note: "the design review"},
			Why:    "it asked for a design review and stopped", MadeAt: at(2 * time.Hour), ExpiresAt: at(2 * time.Hour).Add(24 * time.Hour), State: model.ProposalOpen},
	}
}

// withProposals has api serve ps as the chief's open proposals, counted.
func withProposals(api *fakeAPI, ps []model.Proposal) {
	api.proposals = ps
	api.chief.Proposals = &model.ChiefProposals{Open: len(ps)}
}

// proposalsModel is the race agent's view at w×h with its proposals open,
// once a fetch has read them.
func proposalsModel(t *testing.T, w, h int, ps func(model.Agent) []model.Proposal) (Model, *fakeAPI) {
	t.Helper()
	f := cardFixture(t)
	race := f.Board.Columns[0].Rows[1]
	return openWithProposals(t, f, w, h, func(api *fakeAPI) { withProposals(api, ps(race)) })
}

// openWithProposals is the race agent's view in f, set up by setup, once a
// fetch has read the proposals.
func openWithProposals(t *testing.T, f fixture, w, h int, setup func(*fakeAPI)) (Model, *fakeAPI) {
	t.Helper()
	m, api := openModelWith(t, f, w, h, 0, 1, setup)
	return settle(t, m, m.fetchCmd()), api
}

// The agent's view shows its open proposals in full under the header, both
// texts whole, the first with its keys; the chief's view lists them first;
// the app bar counts them.
func TestProposalsGolden(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {120, 32}, {160, 40}, {200, 50}} {
		name := "agent_proposals_" + sizeName(size)
		t.Run(name, func(t *testing.T) {
			m, _ := proposalsModel(t, size[0], size[1], proposalsFor)
			golden(t, name, m)
		})
		name = "chief_proposals_" + sizeName(size)
		t.Run(name, func(t *testing.T) {
			desk := deskAgent(true)
			m, api, _ := chiefModel(t, chiefOf(&desk, true), size[0], size[1])
			withProposals(api, proposalsFor(m.board.Columns[0].Rows[1]))
			golden(t, name, chiefRead(t, m))
		})
	}
}

func sizeName(size [2]int) string { return fmt.Sprintf("%dx%d", size[0], size[1]) }

// y accepts the agent's first proposal, the oldest, a field at once, toasting
// its words, though a newer one came since; x declines the next; each fetches
// again, and one that moved on leaves with the daemon's words.
func TestAnswerOnTheOverview(t *testing.T) {
	fields := func(race model.Agent) []model.Proposal { return proposalsFor(race)[:2] }
	m, api := proposalsModel(t, 120, 32, fields)
	newer := api.proposals[0]
	newer.ID, newer.Target, newer.MadeAt = "p-00000000000f", model.FieldNeeds, testNow
	newer.Field = &model.FieldChange{Name: model.FieldNeeds, To: model.FieldValue{Text: "a look at the soak test"}}
	withProposals(api, append([]model.Proposal{newer}, api.proposals...))
	m = settle(t, m, m.fetchCmd())
	m, cmd := pressCmd(t, m, "y")
	m = settle(t, m, cmd)
	if got := api.answered(); !slices.Equal(got, []string{"accept p-00000000000b"}) {
		t.Errorf("answers %q", got)
	}
	if !hasToast(m, "accepted: the goal is now “"+api.proposals[2].Field.To.Text+"”") {
		t.Errorf("toasts %+v", m.toasts)
	}
	withProposals(api, api.proposals[:2])
	m = settle(t, m, m.fetchCmd())
	m, cmd = pressCmd(t, m, "x")
	m = settle(t, m, cmd)
	if got := api.answered(); len(got) != 2 || got[1] != "decline p-00000000000a" || !hasToast(m, "declined") {
		t.Errorf("answers %q, toasts %+v", got, m.toasts)
	}
	api.answerErr = &client.APIError{Status: http.StatusConflict, Problem: model.Problem{Type: model.ProblemProposalStale, Detail: "you wrote where it stands since"}}
	m, cmd = pressCmd(t, m, "y")
	m = settle(t, m, cmd)
	if !hasToast(m, "the chief's proposal moved on: you wrote where it stands since") {
		t.Errorf("a stale one's toast: %+v", m.toasts)
	}
}

// y on a status asks what its action's key asks: drop's confirmation, then
// accepts; a wait with its note accepts at once.
func TestAcceptAStatus(t *testing.T) {
	drop := func(race model.Agent) []model.Proposal {
		return []model.Proposal{{ID: "p-00000000000d", Agent: race.ID, Title: race.Title, Kind: model.ProposalStatus, Does: "drop it",
			Status: &model.StatusChange{Action: model.ActionDrop}, Why: "superseded by another PR", MadeAt: testNow, State: model.ProposalOpen}}
	}
	m, api := proposalsModel(t, 120, 32, drop)
	race := m.board.Columns[0].Rows[1]
	api.result = model.ActionResult{Agent: archivedAs(race, model.ActionDrop), Change: 9}
	m = press(t, m, "y")
	if m.form == nil || m.form.proposal == nil || m.form.action.Name != model.ActionDrop || len(api.answered()) != 0 {
		t.Fatalf("y on a drop: form %+v, answers %q", m.form, api.answered())
	}
	m, cmd := pressCmd(t, m, "y")
	m = settle(t, m, cmd)
	if got := api.answered(); !slices.Equal(got, []string{"accept p-00000000000d"}) || slices.ContainsFunc(api.acts, func(a act) bool { return a.action == model.ActionDrop }) ||
		!hasToast(m, "accepted: “token refresh, safely” → dropped") {
		t.Errorf("answers %q, acts %+v, toasts %+v", got, api.acts, m.toasts)
	}

	m, api = proposalsModel(t, 120, 32, func(race model.Agent) []model.Proposal { return proposalsFor(race)[2:] })
	m, cmd = pressCmd(t, m, "y")
	settle(t, m, cmd)
	if got := api.answered(); !slices.Equal(got, []string{"accept p-00000000000c"}) {
		t.Errorf("a wait: answers %q", got)
	}
}

// Done on an attn-hosted agent whose Claude works asks whether to end it, as
// D does, and sends the answer as the accept's process; one the board saw
// idle that the daemon finds working asks then.
func TestAcceptDoneOnAWorkingClaude(t *testing.T) {
	done := func(race model.Agent) []model.Proposal {
		return []model.Proposal{{ID: "p-00000000000e", Agent: race.ID, Title: race.Title, Kind: model.ProposalStatus, Does: "mark it done",
			Status: &model.StatusChange{Action: model.ActionDone}, Why: "merged", MadeAt: testNow, State: model.ProposalOpen}}
	}
	f := hostedFixture(t)
	race := &f.Board.Columns[0].Rows[1]
	race.Busy = "is working"
	m, api := openWithProposals(t, f, 120, 32, func(api *fakeAPI) { withProposals(api, done(*race)) })
	m = press(t, m, "y")
	if m.form == nil || m.form.busy != "“token refresh, safely” is working" {
		t.Fatalf("form %+v", m.form)
	}
	m, cmd := pressCmd(t, m, keyEndIt)
	settle(t, m, cmd)
	if got := api.answered(); !slices.Equal(got, []string{"accept p-00000000000e end"}) {
		t.Errorf("answers %q", got)
	}

	race.Busy = ""
	m, api = openWithProposals(t, f, 120, 32, func(api *fakeAPI) { withProposals(api, done(*race)) })
	api.answerErr = &client.APIError{Status: http.StatusConflict, Problem: model.Problem{Type: model.ProblemWorking, Detail: "“token refresh, safely” is working"}}
	m, cmd = pressCmd(t, m, "y")
	m = settle(t, m, cmd)
	if m.form == nil || m.form.proposal == nil || m.form.busy == "" {
		t.Errorf("refused as working: form %+v", m.form)
	}
}

// A daemon that serves no proposals shows none and neither key does
// anything; one counting none isn't asked.
func TestNoProposals(t *testing.T) {
	for _, tt := range []struct {
		name  string
		setup func(api *fakeAPI)
	}{
		{"counting none", func(*fakeAPI) {}},
		{"an older daemon", func(api *fakeAPI) {
			withProposals(api, proposalsFor(model.Agent{ID: "a-x"}))
			api.noProposals = true
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := cardFixture(t)
			m, api := openWithProposals(t, f, 120, 32, tt.setup)
			frame := m.View().Content
			if strings.Contains(frame, "PROPOSALS") || len(m.proposals.list) != 0 || m.proposals.err != "" {
				t.Errorf("proposals shown: %+v", m.proposals)
			}
			for _, k := range []string{"y", "x"} {
				if _, cmd := pressCmd(t, m, k); cmd != nil {
					t.Errorf("%s did something", k)
				}
			}
			if len(api.answered()) != 0 {
				t.Errorf("answers %q", api.answered())
			}
		})
	}
}

// chiefRead is m in the chief's view, once a fetch has read the proposals, on the
// first of them.
func chiefRead(t *testing.T, m Model) Model {
	t.Helper()
	m, _ = m.openChief()
	m = settle(t, m, m.fetchCmd())
	if i := slices.IndexFunc(m.cards(), func(c chiefCard) bool { return c.proposal != nil }); i > 0 {
		m.chiefRow = i
	}
	return m
}

// The chief's proposals are the last of the cards for you, before the work; y and x
// answer the one shown, and Enter opens its agent.
func TestChiefViewSelectsProposals(t *testing.T) {
	desk := deskAgent(true)
	m, api, _ := chiefModel(t, chiefOf(&desk, true), 120, 32)
	withProposals(api, proposalsFor(m.board.Columns[0].Rows[1]))
	api.tasks = tasksFixture()
	m = chiefRead(t, m)
	if p, ok := m.proposalSelected(); !ok || p.ID != "p-00000000000a" {
		t.Fatalf("selected %+v", p)
	}
	m = press(t, m, "j", "j", "j")
	if got, want := selectedItem(m), "find the importer's leak"; got != want {
		t.Errorf("after the proposals: %s, want %s", got, want)
	}
	if m = press(t, m, "G", "j"); m.chiefRow != m.chiefRows()-1 {
		t.Errorf("past the last: row %d of %d", m.chiefRow, m.chiefRows())
	}
	m = press(t, m, "esc", "j", "j", "j")
	m, cmd := pressCmd(t, m, "x")
	settle(t, m, cmd)
	if got := api.answered(); !slices.Equal(got, []string{"decline p-00000000000b"}) {
		t.Errorf("answers %q", got)
	}
	if hints := statusRow(m); !strings.Contains(hints, "y  accept") || !strings.Contains(hints, "x  decline") {
		t.Errorf("the status bar %q", hints)
	}
	m, cmd = pressCmd(t, m, "enter")
	m = settle(t, m, cmd)
	if m.open.id != m.board.Columns[0].Rows[1].ID {
		t.Errorf("enter opened %q", m.open.id)
	}
}

// A refresh keeps the chief view's selection on what it was on: the same
// proposal as newer ones come and older ones go above it, so y answers the
// one you were reading; the one below it once you answered it, which y and
// x then answer at once; the same request below them.
func TestChiefViewSelectionHolds(t *testing.T) {
	desk := deskAgent(true)
	m, api, _ := chiefModel(t, chiefOf(&desk, true), 120, 32)
	api.tasks = tasksFixture()
	race := m.board.Columns[0].Rows[1]
	ps := proposalsFor(race)
	withProposals(api, ps)
	m = chiefRead(t, m)
	m = press(t, m, "j")
	refresh := func(ps []model.Proposal) {
		t.Helper()
		withProposals(api, ps)
		m = settle(t, m, m.fetchCmd())
	}
	newer := ps[0]
	newer.ID, newer.MadeAt = "p-00000000000f", testNow
	refresh(append([]model.Proposal{newer}, ps...))
	if p, ok := m.proposalSelected(); !ok || p.ID != "p-00000000000b" {
		t.Fatalf("after a newer one came: %+v", p)
	}
	refresh([]model.Proposal{newer, ps[1], ps[2]})
	if p, ok := m.proposalSelected(); !ok || p.ID != "p-00000000000b" {
		t.Fatalf("after one above it went: %+v", p)
	}
	m, cmd := pressCmd(t, m, "y")
	m = settle(t, m, cmd)
	if got := api.answered(); !slices.Equal(got, []string{"accept p-00000000000b"}) {
		t.Errorf("answers %q", got)
	}

	refresh([]model.Proposal{newer, ps[2]})
	if p, ok := m.proposalSelected(); !ok || p.ID != ps[2].ID {
		t.Errorf("the one answered gone: %+v; want the next", p)
	}
	m, cmd = pressCmd(t, m, "x")
	m = settle(t, m, cmd)
	if got := api.answered(); !slices.Equal(got, []string{"accept p-00000000000b", "decline p-00000000000c"}) {
		t.Errorf("x on the next: answers %q", got)
	}
	m = press(t, m, "j")
	was := selectedItem(m)
	refresh(ps)
	if now := selectedItem(m); was == "" || now != was {
		t.Errorf("on %s as one more came: %s (row %d)", was, now, m.chiefRow)
	}
}

// In the chief's view, a refresh that takes away the proposal selected
// moves the selection to the one superseding it, else to the one below;
// the next y or x answers nothing and says so, and the one after answers
// it. Moving the selection clears that.
func TestChiefViewAnswersNothingUnread(t *testing.T) {
	desk := deskAgent(true)
	for _, tt := range []struct {
		name  string
		down  int
		after func(ps []model.Proposal) []model.Proposal
		want  string
	}{
		{"superseded", 2, func(ps []model.Proposal) []model.Proposal {
			again := ps[2]
			again.ID, again.MadeAt, again.Does = "p-00000000000f", testNow, "waiting on CI"
			again.Status = &model.StatusChange{Action: model.ActionWait, On: model.WaitingOnCI}
			return []model.Proposal{again, ps[0], ps[1]}
		}, "p-00000000000f"},
		{"expired", 1, func(ps []model.Proposal) []model.Proposal { return []model.Proposal{ps[0], ps[2]} }, "p-00000000000c"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, api, _ := chiefModel(t, chiefOf(&desk, true), 120, 32)
			ps := proposalsFor(m.board.Columns[0].Rows[1])
			withProposals(api, ps)
			m = chiefRead(t, m)
			for range tt.down {
				m = press(t, m, "j")
			}
			withProposals(api, tt.after(ps))
			m = settle(t, m, m.fetchCmd())
			if p, ok := m.proposalSelected(); !ok || p.ID != tt.want {
				t.Fatalf("selected %+v; want %s", p, tt.want)
			}
			m, cmd := pressCmd(t, m, "y")
			m = settle(t, m, cmd)
			if got := api.answered(); len(got) != 0 || !hasToast(m, "the proposal here just changed: read it, then answer") {
				t.Fatalf("the first y: answers %q, toasts %+v", got, m.toasts)
			}
			m, cmd = pressCmd(t, m, "y")
			settle(t, m, cmd)
			if got := api.answered(); !slices.Equal(got, []string{"accept " + tt.want}) {
				t.Errorf("the second y: answers %q", got)
			}
		})
	}
	t.Run("moving clears it", func(t *testing.T) {
		m, api, _ := chiefModel(t, chiefOf(&desk, true), 120, 32)
		ps := proposalsFor(m.board.Columns[0].Rows[1])
		withProposals(api, ps)
		m = chiefRead(t, m)
		withProposals(api, ps[1:])
		m = settle(t, m, m.fetchCmd())
		m = press(t, m, "j", "k")
		m, cmd := pressCmd(t, m, "x")
		settle(t, m, cmd)
		if got := api.answered(); !slices.Equal(got, []string{"decline p-00000000000b"}) {
			t.Errorf("answers %q", got)
		}
	})
}

// In the chief's view, only the one below a proposal you answered, as you
// answered it, takes its place unmarked. Where that one went too (superseded
// or expired with it, or before the answer landed), or none was below, the
// selection lands on another, and the next y answers nothing and says so.
func TestChiefViewMovesUpOnlyTheNext(t *testing.T) {
	desk := deskAgent(true)
	// Newest first: a, b (selected), c (a status), d.
	for _, tt := range []struct {
		name   string
		down   int
		before func(ps []model.Proposal) []model.Proposal // a refresh before the answer lands
		after  func(ps []model.Proposal) []model.Proposal
		want   string
	}{
		{"the next superseded with it", 1, nil, func(ps []model.Proposal) []model.Proposal {
			return []model.Proposal{supersede(ps[2], "p-000000000012"), ps[0], ps[3]}
		}, "p-000000000012"},
		{"the next expired with it", 1, nil, func(ps []model.Proposal) []model.Proposal { return []model.Proposal{ps[0], ps[3]} }, "p-000000000011"},
		{"the next expired before it landed", 1, func(ps []model.Proposal) []model.Proposal {
			return []model.Proposal{ps[0], ps[1], ps[3]}
		}, func(ps []model.Proposal) []model.Proposal { return []model.Proposal{ps[0], ps[3]} }, "p-000000000011"},
		{"none below it", 3, nil, func(ps []model.Proposal) []model.Proposal { return ps[:3] }, "p-00000000000c"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, api, _ := chiefModel(t, chiefOf(&desk, true), 120, 32)
			ps := fourProposals(m.board.Columns[0].Rows[1])
			withProposals(api, ps)
			m = chiefRead(t, m)
			for range tt.down {
				m = press(t, m, "j")
			}
			answered := ps[tt.down].ID
			m, cmd := pressCmd(t, m, "y")
			if tt.before != nil {
				withProposals(api, tt.before(ps))
				m = settle(t, m, m.fetchCmd())
			}
			m = settle(t, m, cmd)
			withProposals(api, tt.after(ps))
			m = settle(t, m, m.fetchCmd())
			if p, ok := m.proposalSelected(); !ok || p.ID != tt.want {
				t.Fatalf("selected %+v; want %s", p, tt.want)
			}
			m, cmd = pressCmd(t, m, "y")
			m = settle(t, m, cmd)
			if got := api.answered(); !slices.Equal(got, []string{"accept " + answered}) || !hasToast(m, "the proposal here just changed: read it, then answer") {
				t.Fatalf("y next: answers %q, toasts %+v", got, m.toasts)
			}
			m, cmd = pressCmd(t, m, "y")
			settle(t, m, cmd)
			if got := api.answered(); !slices.Equal(got, []string{"accept " + answered, "accept " + tt.want}) {
				t.Errorf("y after: answers %q", got)
			}
		})
	}
}

// fourProposals are proposalsFor's three, then an older next step.
func fourProposals(race model.Agent) []model.Proposal {
	ps := proposalsFor(race)
	next := ps[1]
	next.ID, next.Target, next.MadeAt = "p-000000000011", model.FieldNextStep, testNow.Add(-3*time.Hour)
	next.Field = &model.FieldChange{Name: model.FieldNextStep, To: model.FieldValue{Text: "run the soak test overnight"}}
	return append(ps, next)
}

// supersede is the proposal that takes p's place as id, made now.
func supersede(p model.Proposal, id string) model.Proposal {
	p.ID, p.MadeAt = id, testNow
	return p
}

// On the Overview, a refresh that puts another first, in place of the one
// y and x answer, has their next press answer nothing and say so: the first
// superseded, the next after one you answered superseded with it, or one
// that came as you answered the last.
func TestOverviewAnswersNothingUnread(t *testing.T) {
	fields := func(race model.Agent) []model.Proposal { return proposalsFor(race)[:2] }
	m, api := proposalsModel(t, 120, 32, fields)
	ps := api.proposals
	again := ps[1]
	again.ID, again.MadeAt = "p-000000000010", testNow
	again.Field = &model.FieldChange{Name: model.FieldGoal, To: model.FieldValue{Text: "Refresh tokens once."}, Now: ps[1].Field.Now, NowBy: ps[1].Field.NowBy}
	withProposals(api, []model.Proposal{again, ps[0]})
	m = settle(t, m, m.fetchCmd())
	m, cmd := pressCmd(t, m, "x")
	m = settle(t, m, cmd)
	if got := api.answered(); len(got) != 0 || !hasToast(m, "the proposal here just changed: read it, then answer") {
		t.Fatalf("x after the first was superseded: answers %q, toasts %+v", got, m.toasts)
	}
	m, cmd = pressCmd(t, m, "y")
	settle(t, m, cmd)
	if got := api.answered(); !slices.Equal(got, []string{"accept " + ps[0].ID}) {
		t.Fatalf("y then: answers %q", got)
	}

	// Oldest first: the goal, where it stands, the needs.
	m, api = proposalsModel(t, 120, 32, fields)
	needs := supersede(ps[0], "p-00000000000f")
	needs.Target, needs.Field = model.FieldNeeds, &model.FieldChange{Name: model.FieldNeeds, To: model.FieldValue{Text: "a look at the soak test"}}
	withProposals(api, []model.Proposal{needs, ps[0], ps[1]})
	m = settle(t, m, m.fetchCmd())
	m, cmd = pressCmd(t, m, "x")
	m = settle(t, m, cmd)
	withProposals(api, []model.Proposal{supersede(ps[0], "p-000000000012"), needs})
	m = settle(t, m, m.fetchCmd())
	m, cmd = pressCmd(t, m, "x")
	m = settle(t, m, cmd)
	if got := api.answered(); !slices.Equal(got, []string{"decline " + ps[1].ID}) || !hasToast(m, "the proposal here just changed: read it, then answer") {
		t.Fatalf("x as the next was superseded with the first: answers %q, toasts %+v", got, m.toasts)
	}
	m, cmd = pressCmd(t, m, "x")
	settle(t, m, cmd)
	if got := api.answered(); !slices.Equal(got, []string{"decline " + ps[1].ID, "decline " + needs.ID}) {
		t.Fatalf("x then: answers %q", got)
	}

	m, api = proposalsModel(t, 120, 32, func(race model.Agent) []model.Proposal { return proposalsFor(race)[1:2] })
	m, cmd = pressCmd(t, m, "y")
	m = settle(t, m, cmd)
	withProposals(api, []model.Proposal{again})
	m = settle(t, m, m.fetchCmd())
	m, cmd = pressCmd(t, m, "y")
	m = settle(t, m, cmd)
	if got := api.answered(); !slices.Equal(got, []string{"accept " + ps[1].ID}) || !hasToast(m, "the proposal here just changed: read it, then answer") {
		t.Errorf("y on one that came as you answered the last: answers %q, toasts %+v", got, m.toasts)
	}
}

// The app bar counts the open proposals at its top right, after the chief's
// word and before the counts; narrowing, the count shortens, then the word; in zen too; nothing while the data is stale.
func TestProposalsBadge(t *testing.T) {
	waiting := deskAgent(false)
	for _, tt := range []struct {
		name string
		w    int
		want string
	}{
		{"wide", 160, "chief replied ◇ 3 proposals"},
		{"80 wide", 80, "chief replied ◇ 3 proposals"},
		{"the count short", 52, "chief replied ◇ 3"},
		{"the word short", 40, "chief ◇ 3"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, api, _ := chiefModel(t, chiefOf(&waiting, true), tt.w, 24)
			withProposals(api, proposalsFor(m.board.Columns[0].Rows[1]))
			m = send(t, m, dataMsg{board: api.f.Board, status: api.f.Status, usage: &api.f.Usage, chief: &api.chief, at: testNow})
			m, _ = m.openChief()
			if got := topWords(m); !strings.Contains(got, tt.want) {
				t.Errorf("top %q, want %q", got, tt.want)
			}
		})
	}
	z, api := zenModel(t, cardFixture(t), 120, 32)
	withProposals(api, proposalsFor(z.board.Columns[0].Rows[1])[:1])
	z = send(t, z, dataMsg{board: api.f.Board, status: api.f.Status, usage: &api.f.Usage, chief: &api.chief, at: testNow})
	if got := topWords(z); !strings.Contains(got, "◇ 1 proposal") {
		t.Errorf("in zen: %q", got)
	}
	z = send(t, z, disconnectedMsg{err: "EOF", at: testNow})
	if got := topWords(z); strings.Contains(got, "◇") {
		t.Errorf("disconnected: %q", got)
	}
}

// The keys view lists y and x, on the chief's proposals.
func TestProposalKeysListed(t *testing.T) {
	m := press(t, boardModel(t, loadFixture(t, "mixed"), 160, 50), "?")
	frame := ansi.Strip(m.View().Content)
	if !strings.Contains(frame, "ON THE CHIEF'S PROPOSALS") || !strings.Contains(frame, "accept it") || !strings.Contains(frame, "decline it") {
		t.Errorf("the keys view:\n%s", frame)
	}
}

func hasToast(m Model, text string) bool {
	return slices.ContainsFunc(m.toasts, func(t toast) bool { return t.text == text })
}
