package stats

import (
	"cmp"
	"context"
	"slices"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// stats_tokens: each conversation's tokens by day as the token reader kept
// them, with Claude's own totals beside them.

var tokenNotes = []string{
	"Tokens are as each response's records give them, each response once: Claude counts requests its records never show (its own Haiku calls among them), so its own totals, in claude, are higher, uncached input most of all.",
	"claude is Claude's own totals of whole conversations, every day of each: they carry no time, so a conversation active in the range counts all of its.",
	"A conversation forked or continued from another can hold some of that one's responses, counted again.",
	"Subagents' and workflow agents' responses are in every number, and in the sub_ numbers alone.",
	"attn reads the transcripts of this machine's conversations only; the chief of staff's desk is left out (stats_chief has its tokens).",
	"Codex's are counted once each, a compaction's too: its subagents' and its reviewer's are in the sub_ numbers, and a fork's begin where it was forked.",
	"OpenCode's conversations aren't counted yet: what each OpenCode agent spent is on the agent (its spent), not here.",
}

// tokenKey is a row of stats_tokens: its keys and its model.
type tokenKey struct {
	keys  model.StatsKeys
	model string
}

// Tokens is the conversations' tokens in the range, Claude's own totals for
// those conversations, and which conversations attn read.
func (s *Service) Tokens(ctx context.Context, sq model.StatsQuery) (model.TokenStats, error) {
	q, agents, chief, c, err := s.counting(ctx, sq, model.StatsTokens)
	if err != nil {
		return model.TokenStats{}, err
	}
	owners, err := s.o.Store.ConversationAgents(ctx)
	if err != nil {
		return model.TokenStats{}, err
	}
	kept, err := s.o.Store.Tokens(ctx, q.From, q.To)
	if err != nil {
		return model.TokenStats{}, err
	}
	byKey := map[tokenKey]*model.TokenRow{}
	days := map[string]bool{}
	sessions := map[string]bool{}
	for _, t := range kept {
		days[t.Day] = true
		id := owners[t.SessionID]
		if !q.keeps(id, agents[id], chief) {
			continue
		}
		sessions[t.SessionID] = true
		k := tokenKey{keys: q.keysOf(t.Day, id, agents[id])}
		if slices.Contains(q.By, model.ByModel) {
			k.model = t.Model
		}
		r := byKey[k]
		if r == nil {
			r = &model.TokenRow{StatsKeys: k.keys, Model: k.model}
			byKey[k] = r
		}
		addTokens(r, t)
	}
	claude, err := s.claude(ctx, q, sessions, owners, agents)
	if err != nil {
		return model.TokenStats{}, err
	}
	covers, err := s.covers(ctx, q, c, owners, agents, chief)
	if err != nil {
		return model.TokenStats{}, err
	}
	out := make([]model.TokenRow, 0, len(byKey))
	for _, r := range byKey {
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b model.TokenRow) int {
		if !q.byDayAlone() {
			if c := cmp.Compare(b.Responses, a.Responses); c != 0 {
				return c
			}
		}
		return cmp.Or(compareKeys(a.StatsKeys, b.StatsKeys), cmp.Compare(a.Model, b.Model))
	})
	out, more := cut(out)
	return model.TokenStats{
		StatsHead: s.head(q, more, func(d string) bool { return days[d] }, tokenNotes),
		Rows:      out, Claude: claude, Covers: covers,
	}, nil
}

// addTokens adds t's tokens to r, and to its sub_ numbers when t is from
// subagents or workflow agents.
func addTokens(r *model.TokenRow, t store.Tokens) {
	r.Responses += t.Responses
	r.Input += t.Input
	r.CacheWrite += t.CacheWrite
	r.CacheRead += t.CacheRead
	r.Output += t.Output
	if t.Subagents {
		r.SubResponses += t.Responses
		r.SubInput += t.Input
		r.SubCacheWrite += t.CacheWrite
		r.SubCacheRead += t.CacheRead
		r.SubOutput += t.Output
	}
}

// claude is Claude's own totals for sessions, summed over each session's
// processes, by agent when q's rows are by agent, else by project; the
// costliest first.
func (s *Service) claude(ctx context.Context, q query, sessions map[string]bool, owners map[string]string, agents map[string]agent) ([]model.ClaudeTotalRow, error) {
	ids := make([]string, 0, len(sessions))
	for id := range sessions {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	totals, err := s.o.Store.ClaudeTotals(ctx, ids)
	if err != nil {
		return nil, err
	}
	byAgent := slices.Contains(q.By, model.ByAgent)
	rows := map[string]*model.ClaudeTotalRow{}
	counted := map[string]map[string]bool{}
	for _, t := range totals {
		id := owners[t.SessionID]
		a := agents[id]
		key := a.project
		if byAgent {
			key = id
		}
		r := rows[key]
		if r == nil {
			r = &model.ClaudeTotalRow{Project: a.project}
			if byAgent {
				r.Agent, r.Title = id, a.title
			}
			rows[key], counted[key] = r, map[string]bool{}
		}
		if !counted[key][t.SessionID] {
			counted[key][t.SessionID] = true
			r.Conversations++
		}
		r.CostUSD += t.CostUSD
		r.Input += t.Input
		r.CacheWrite += t.CacheWrite
		r.CacheRead += t.CacheRead
		r.Output += t.Output
		r.LinesAdded += t.LinesAdded
		r.LinesRemoved += t.LinesRemoved
	}
	out := make([]model.ClaudeTotalRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b model.ClaudeTotalRow) int {
		return cmp.Or(cmp.Compare(b.CostUSD, a.CostUSD), cmp.Compare(a.Project, b.Project), cmp.Compare(a.Agent, b.Agent))
	})
	out, _ = cut(out)
	return out, nil
}

// covers reports which conversations attn read, of the agents q keeps that
// were active in the range: those it kept a position or tokens for
// (including files since removed), and those it couldn't read (no
// transcript found, or on another host).
func (s *Service) covers(ctx context.Context, q query, c counted, owners map[string]string, agents map[string]agent, chief map[string]bool) (model.TokenCovers, error) {
	reads, err := s.o.Store.TranscriptReads(ctx)
	if err != nil {
		return model.TokenCovers{}, err
	}
	kept, err := s.o.Store.TokenSessions(ctx)
	if err != nil {
		return model.TokenCovers{}, err
	}
	read := map[string]bool{}
	for _, r := range reads {
		read[r.SessionID] = true
	}
	for _, session := range kept {
		read[session] = true
	}
	active := map[string]bool{}
	for k := range c.numbers {
		active[k.Agent] = true
	}
	var out model.TokenCovers
	for session, id := range owners {
		a := agents[id]
		if !active[id] || !q.keeps(id, a, chief) {
			continue
		}
		switch {
		case a.host != "" && a.host != model.HostLocal:
			out.OtherHost++
		case read[session]:
			out.Read++
		default:
			out.NoTranscript++
		}
	}
	return out, nil
}

// desk is the chief's desk's own tokens by day: those of the agents in chief.
func (s *Service) desk(ctx context.Context, q query, chief map[string]bool) ([]model.DeskDay, error) {
	out := []model.DeskDay{}
	if len(chief) == 0 {
		return out, nil
	}
	owners, err := s.o.Store.ConversationAgents(ctx)
	if err != nil {
		return nil, err
	}
	kept, err := s.o.Store.Tokens(ctx, q.From, q.To)
	if err != nil {
		return nil, err
	}
	byDay := map[string]*model.DeskDay{}
	for _, t := range kept {
		if !chief[owners[t.SessionID]] {
			continue
		}
		d := byDay[t.Day]
		if d == nil {
			d = &model.DeskDay{Day: t.Day}
			byDay[t.Day] = d
		}
		d.Responses += t.Responses
		d.Input += t.Input
		d.CacheWrite += t.CacheWrite
		d.CacheRead += t.CacheRead
		d.Output += t.Output
	}
	for _, d := range byDay {
		out = append(out, *d)
	}
	slices.SortFunc(out, func(a, b model.DeskDay) int { return cmp.Compare(a.Day, b.Day) })
	return out, nil
}
