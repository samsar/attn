package stats

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/samsar/attn/internal/model"
)

// The answers counted from the event log, with closed days rolled up from
// agent_days.

// Notes every answer counted from the event log gives.
var eventNotes = []string{
	"attn counts only while its daemon runs: a stretch across a stop counts as the status before it, since a stop writes no event. A day attn holds no event of (before it ran, or its daemon off all day) is in missing_days, its numbers left out.",
	"attn keeps events 30 days: an agent whose earlier events are gone counts from its first one kept; a day rolled up before then keeps its numbers, and one that wasn't, or was partly pruned, is in missing_days.",
	"The chief of staff's desk is left out, as on the board.",
}

// What each answer counts; the first metric orders its rows.
var (
	timeMetrics  = []string{MetricRunningS, MetricNeedsYouS, MetricWaitingS, MetricPausedS, MetricUnknownS, MetricTurns}
	waitMetrics  = append([]string{MetricWaits}, needsCounts()...)
	agentMetrics = []string{
		MetricBegun, MetricLeftDone, MetricLeftDropped, MetricLeftEnded, MetricResumeFailed, MetricSeen, MetricIntents,
		MetricCardWritesYou, MetricCardWritesChief, MetricReplies, MetricResumes, MetricRestarts, MetricMoves,
	}
)

// needsCounts is the metrics of how often agents came to need you, by reason.
func needsCounts() []string {
	out := make([]string, len(whys))
	for i, w := range whys {
		out[i] = needs(w)
	}
	return out
}

// counting reads what every answer from the event log needs: q checked,
// the agents, the desk's agent ids, and the numbers of q's days.
func (s *Service) counting(ctx context.Context, sq model.StatsQuery, name string) (query, map[string]agent, map[string]bool, counted, error) {
	q, err := s.resolve(sq, name)
	if err != nil {
		return query{}, nil, nil, counted{}, err
	}
	agents, chief, err := s.agents(ctx)
	if err != nil {
		return query{}, nil, nil, counted{}, err
	}
	c, err := s.count(ctx, q, intentsOf(agents))
	if err != nil {
		return query{}, nil, nil, counted{}, err
	}
	return q, agents, chief, c, nil
}

// Time is how long agents spent in each status the board shows, and the
// turns they began.
func (s *Service) Time(ctx context.Context, sq model.StatsQuery) (model.TimeStats, error) {
	q, agents, chief, c, err := s.counting(ctx, sq, model.StatsTime)
	if err != nil {
		return model.TimeStats{}, err
	}
	rs, more := rows(c, q, agents, chief, timeMetrics)
	out := model.TimeStats{
		StatsHead: s.head(q, more, coveredBy(c), append([]string{
			"Seconds are as the board showed each status, split at local midnight; needs_you_s is the sum of the needs_ seconds by why.",
		}, eventNotes...)),
		Rows: make([]model.TimeRow, 0, len(rs)),
	}
	for _, r := range rs {
		n := r.numbers
		out.Rows = append(out.Rows, model.TimeRow{
			StatsKeys: r.keys, RunningS: n[MetricRunningS], NeedsYouS: n[MetricNeedsYouS],
			NeedsApprovalS: n[needsS(model.BecauseApproval)], NeedsQuestionS: n[needsS(model.BecauseQuestion)],
			NeedsDialogS: n[needsS(model.BecauseDialog)], NeedsTurnDoneS: n[needsS(model.BecauseTurnDone)],
			NeedsErrorS: n[needsS(model.BecauseError)], NeedsExitedS: n[needsS(model.BecauseExited)],
			WaitingS: n[MetricWaitingS], PausedS: n[MetricPausedS], UnknownS: n[MetricUnknownS], Turns: n[MetricTurns],
		})
	}
	return out, nil
}

// Waits is the waits on you that ended in the range, and those open now,
// from board.
func (s *Service) Waits(ctx context.Context, sq model.StatsQuery, board model.Board) (model.WaitStats, error) {
	q, agents, chief, c, err := s.counting(ctx, sq, model.StatsWaits)
	if err != nil {
		return model.WaitStats{}, err
	}
	rs, more := rows(c, q, agents, chief, waitMetrics)
	out := model.WaitStats{
		StatsHead: s.head(q, more, coveredBy(c), append([]string{
			"A wait runs from an agent coming to need the user to the first of the user's look, its next turn, the user changing its status, or its no longer needing the user, and counts on the day it ended; open lists those not ended.",
		}, eventNotes...)),
		Rows: make([]model.WaitRow, 0, len(rs)),
		Open: s.open(q, board, agents, chief),
	}
	for _, r := range rs {
		n := r.numbers
		w := model.WaitRow{
			StatsKeys: r.keys, Waits: n[MetricWaits], WaitS: n[MetricWaitS],
			Under1m: n[MetricWaitsUnder1m], From1To5m: n[MetricWaits1To5m], From5To15m: n[MetricWaits5To15m],
			From15To60m: n[MetricWaits15To60m], From1To4h: n[MetricWaits1To4h], Over4h: n[MetricWaitsOver4h],
			NeedsApproval: n[needs(model.BecauseApproval)], NeedsQuestion: n[needs(model.BecauseQuestion)],
			NeedsDialog: n[needs(model.BecauseDialog)], NeedsTurnDone: n[needs(model.BecauseTurnDone)],
			NeedsError: n[needs(model.BecauseError)], NeedsExited: n[needs(model.BecauseExited)],
		}
		if n[MetricWaits] > 0 && r.longest != "" {
			w.Longest = &model.LongestWait{
				Seconds: n[MetricWaitLongestS], Agent: r.longest, Title: agents[r.longest].title,
				EndedAt: time.UnixMilli(n[MetricWaitLongestAt]).In(s.o.Loc),
			}
		}
		out.Rows = append(out.Rows, w)
	}
	return out, nil
}

// open is the waits open now, longest first: the agents board shows
// needing you that q keeps.
func (s *Service) open(q query, board model.Board, agents map[string]agent, chief map[string]bool) []model.OpenWait {
	now := s.o.Now()
	out := []model.OpenWait{}
	for _, col := range board.Columns {
		for _, a := range col.Rows {
			known, ok := agents[a.ID]
			if !ok {
				known = agent{cwd: a.Cwd, project: Project(a.Cwd)}
			}
			if a.State != model.StateNeedsYou || !q.keeps(a.ID, known, chief) {
				continue
			}
			out = append(out, model.OpenWait{
				Agent: a.ID, Title: a.Title, Project: Project(a.Cwd), Because: string(a.Because), Since: a.Since,
				WaitedS: int64(now.Sub(a.Since).Seconds()),
			})
		}
	}
	slices.SortFunc(out, func(a, b model.OpenWait) int { return cmp.Or(a.Since.Compare(b.Since), cmp.Compare(a.Agent, b.Agent)) })
	return out
}

// Agents is the agents begun and how each left, and what you did.
func (s *Service) Agents(ctx context.Context, sq model.StatsQuery) (model.AgentStats, error) {
	q, agents, chief, c, err := s.counting(ctx, sq, model.StatsAgents)
	if err != nil {
		return model.AgentStats{}, err
	}
	rs, more := rows(c, q, agents, chief, agentMetrics)
	out := model.AgentStats{
		StatsHead: s.head(q, more, coveredBy(c), append([]string{
			"left_ended counts processes that ended without the user marking their agents done or dropped; a session the user ended with /exit counts as done.",
		}, eventNotes...)),
		Rows: make([]model.AgentRow, 0, len(rs)),
	}
	for _, r := range rs {
		n := r.numbers
		out.Rows = append(out.Rows, model.AgentRow{
			StatsKeys: r.keys, Begun: n[MetricBegun], LeftDone: n[MetricLeftDone], LeftDropped: n[MetricLeftDropped],
			LeftEnded: n[MetricLeftEnded], ResumeFailed: n[MetricResumeFailed], Seen: n[MetricSeen], Intents: n[MetricIntents],
			CardWritesYou: n[MetricCardWritesYou], CardWritesChief: n[MetricCardWritesChief], Replies: n[MetricReplies],
			Resumes: n[MetricResumes], Restarts: n[MetricRestarts], Moves: n[MetricMoves],
		})
	}
	return out, nil
}

// Chief is what the chief of staff did and cost: its card errands, and
// its desk's own tokens.
func (s *Service) Chief(ctx context.Context, sq model.StatsQuery) (model.ChiefStats, error) {
	q, agents, chief, c, err := s.counting(ctx, sq, model.StatsChief)
	if err != nil {
		return model.ChiefStats{}, err
	}
	rs, more := rows(c, q, agents, chief, []string{MetricErrands})
	desk, err := s.desk(ctx, q, chief)
	if err != nil {
		return model.ChiefStats{}, err
	}
	proposals, err := s.proposals(ctx, q)
	if err != nil {
		return model.ChiefStats{}, err
	}
	out := model.ChiefStats{
		StatsHead: s.head(q, more, coveredBy(c), []string{
			"There are no card errands from before the chief's first one; after 30 days, attn keeps only their daily roll-up.",
			"cost_usd is Claude's own estimate at API prices, not what a plan charges; errands on Codex add nothing to it, since Codex names no cost.",
			"proposals counts those made in the range by kind, from attn's records of the last 30 days; older ones aren't kept.",
			"desk is the tokens of the desk's own conversations, as their responses' records give them.",
		}),
		Rows:      make([]model.ErrandRow, 0, len(rs)),
		Memory:    memoryDays(c, chief),
		Desk:      desk,
		Proposals: proposals,
	}
	for _, r := range rs {
		n := r.numbers
		out.Rows = append(out.Rows, model.ErrandRow{
			StatsKeys: r.keys, Errands: n[MetricErrands], Done: n[MetricErrandsDone], Failed: n[MetricErrandsFailed],
			Stale: n[MetricErrandsStale], Skipped: n[MetricErrandsSkipped], ForTurn: n[MetricErrandsTurn],
			ForOpened: n[MetricErrandsOpened], ForTripwire: n[MetricErrandsTripwire], TokensIn: n[MetricErrandTokensIn],
			TokensOut: n[MetricErrandTokensOut], TokensCached: n[MetricErrandTokensCached],
			CostUSD:       float64(n[MetricErrandCostMicroUSD]) / 1e6,
			FieldsWritten: n[MetricErrandFieldsWritten], FieldsYours: n[MetricErrandFieldsYours],
		})
	}
	return out, nil
}

// proposals is the chief's proposals made in q's range, by kind and how each
// was answered.
func (s *Service) proposals(ctx context.Context, q query) ([]model.ProposalRow, error) {
	tallies, err := s.o.Store.ProposalTallies(ctx, q.start, q.end)
	if err != nil {
		return nil, err
	}
	out := make([]model.ProposalRow, 0, len(tallies))
	for _, t := range tallies {
		n := func(st model.ProposalState) int64 { return int64(t.ByState[st]) }
		r := model.ProposalRow{
			Kind: t.Kind, Accepted: n(model.ProposalAccepted), Declined: n(model.ProposalDeclined), Expired: n(model.ProposalExpired),
			Superseded: n(model.ProposalSuperseded), Open: n(model.ProposalOpen),
		}
		r.Made = r.Accepted + r.Declined + r.Expired + r.Superseded + r.Open
		out = append(out, r)
	}
	return out, nil
}

// memoryDays is memory's errands by day: those booked to the desk's agents.
func memoryDays(c counted, chief map[string]bool) []model.MemoryDay {
	byDay := map[string]*model.MemoryDay{}
	for k, n := range c.numbers {
		if !chief[k.Agent] || n[MetricErrandsCompact]+n[MetricErrandsHandoff] == 0 {
			continue
		}
		d := byDay[k.Day]
		if d == nil {
			d = &model.MemoryDay{Day: k.Day}
			byDay[k.Day] = d
		}
		d.Compactions += n[MetricErrandsCompact]
		d.Handoffs += n[MetricErrandsHandoff]
		d.CompactIn += n[MetricCompactTokensIn]
		d.CompactOut += n[MetricCompactTokensOut]
		d.HandoffIn += n[MetricHandoffTokensIn]
		d.HandoffOut += n[MetricHandoffTokensOut]
		d.TokensCached += n[MetricErrandTokensCached]
		d.CostUSD += float64(n[MetricErrandCostMicroUSD]) / 1e6
		d.Made += n[MetricMemoryMade]
	}
	out := make([]model.MemoryDay, 0, len(byDay))
	for _, d := range byDay {
		out = append(out, *d)
	}
	slices.SortFunc(out, func(a, b model.MemoryDay) int { return cmp.Compare(a.Day, b.Day) })
	return out
}

func coveredBy(c counted) func(string) bool {
	return func(day string) bool { return c.covered[day] }
}
