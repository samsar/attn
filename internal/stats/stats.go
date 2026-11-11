// Package stats computes how you and your agents spend time and tokens: the
// answers of GET /v1/stats/{name} behind attn mcp's stats tools, the roll-up
// that keeps each day's numbers past the 30 days of events attn keeps, and
// the check of the statement sql runs. It speaks no SQL; its reads are the
// store's.
package stats

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

const (
	// MaxDays is the longest range an answer counts.
	MaxDays = 400
	// defaultDays is the range counted unless asked: the 7 days ending
	// today.
	defaultDays = 7
	// maxRows caps an answer's rows; the rest are counted in its more.
	maxRows = 500
	// maxBy is how many keys an answer's rows can be by.
	maxBy = 2
)

// Options are what a Service counts from.
type Options struct {
	Store store.Store
	// ChiefHome is the chief of staff's home. The agents attn hosts there are
	// its desk's: the stats leave them out, as the board does, except
	// stats_chief.
	ChiefHome string
	// HomeDir is the user's home, which a project given as ~/… is resolved in.
	HomeDir string
	// Now is the clock, and Loc the time zone days are counted in.
	Now func() time.Time
	Loc *time.Location
}

// Service answers the stats and rolls up each day's numbers.
type Service struct{ o Options }

func New(o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Loc == nil {
		o.Loc = time.Local
	}
	return &Service{o: o}
}

// BadQuery is a stats query with a range or a key its answer doesn't take,
// described in words.
type BadQuery struct{ Words string }

func (e *BadQuery) Error() string { return e.Words }

// query is a checked StatsQuery: its days and each day's start (starts),
// from's start (start), the start of the day after to (end), until (the
// earlier of end and now), and its project as a folder.
type query struct {
	model.StatsQuery
	days              []string
	starts            []time.Time
	start, end, until time.Time
}

// byOf is, for each stats name, the keys its rows can be grouped by, and
// the default.
var byOf = map[string]struct {
	keys     []string
	fallback []string
}{
	model.StatsTime:   {[]string{model.ByDay, model.ByProject, model.ByAgent, model.ByHarness}, []string{model.ByProject}},
	model.StatsWaits:  {[]string{model.ByDay, model.ByProject, model.ByAgent, model.ByHarness}, []string{model.ByProject}},
	model.StatsAgents: {[]string{model.ByDay, model.ByProject, model.ByAgent, model.ByHarness}, []string{model.ByDay}},
	model.StatsChief:  {[]string{model.ByDay, model.ByProject, model.ByAgent, model.ByHarness}, []string{model.ByDay}},
	model.StatsTokens: {[]string{model.ByDay, model.ByProject, model.ByAgent, model.ByHarness, model.ByModel}, []string{model.ByProject}},
	model.StatsUsage:  {nil, nil},
}

// resolve checks q for name's answer and resolves its range: to defaults to
// today and is never after it; from defaults to six days before to; at most
// MaxDays.
func (s *Service) resolve(q model.StatsQuery, name string) (query, error) {
	allowed := byOf[name]
	today := s.midnight(s.o.Now())
	to := today
	if q.To != "" {
		d, err := s.date(q.To, "to")
		if err != nil {
			return query{}, err
		}
		to = minTime(d, today)
	}
	from := to.AddDate(0, 0, 1-defaultDays)
	if q.From != "" {
		d, err := s.date(q.From, "from")
		if err != nil {
			return query{}, err
		}
		from = d
	}
	out := query{StatsQuery: q, start: from, end: to.AddDate(0, 0, 1)}
	for d := from; d.Before(out.end); d = d.AddDate(0, 0, 1) {
		out.days = append(out.days, d.Format(time.DateOnly))
		out.starts = append(out.starts, d)
	}
	switch {
	case !from.Before(out.end):
		return query{}, &BadQuery{Words: fmt.Sprintf("from (%s) is after to (%s)", from.Format(time.DateOnly), to.Format(time.DateOnly))}
	case len(out.days) > MaxDays:
		return query{}, &BadQuery{Words: fmt.Sprintf("the range is %d days; %d at most", len(out.days), MaxDays)}
	}
	out.From, out.To = out.days[0], out.days[len(out.days)-1]
	out.until = minTime(out.end, s.o.Now())
	if allowed.keys == nil && (len(q.By) > 0 || q.Project != "" || q.Agent != "") {
		return query{}, &BadQuery{Words: "stats_usage counts the account's windows, which are no agent's or project's: it takes from and to alone"}
	}
	var err error
	if out.By, err = checkBy(q.By, allowed.keys, allowed.fallback); err != nil {
		return query{}, err
	}
	if q.Project != "" && q.Agent != "" {
		return query{}, &BadQuery{Words: "give a project or an agent, not both"}
	}
	if q.Project != "" {
		out.Project = Project(s.folder(q.Project))
	}
	return out, nil
}

// midnight is the start of t's local day.
func (s *Service) midnight(t time.Time) time.Time {
	y, m, d := t.In(s.o.Loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, s.o.Loc)
}

// date parses v, the field called name, as a local date at its midnight.
func (s *Service) date(v, name string) (time.Time, error) {
	d, err := time.ParseInLocation(time.DateOnly, v, s.o.Loc)
	if err != nil {
		return time.Time{}, &BadQuery{Words: fmt.Sprintf("%s is %q, not a date as YYYY-MM-DD", name, v)}
	}
	return d, nil
}

// checkBy checks by against allowed: up to maxBy keys, none repeated;
// fallback when none is given.
func checkBy(by, allowed, fallback []string) ([]string, error) {
	if len(by) == 0 {
		return slices.Clone(fallback), nil
	}
	if len(by) > maxBy {
		return nil, &BadQuery{Words: fmt.Sprintf("by takes up to %d of %s", maxBy, strings.Join(allowed, ", "))}
	}
	for i, b := range by {
		if !slices.Contains(allowed, b) {
			return nil, &BadQuery{Words: fmt.Sprintf("by is %q; it takes %s", b, strings.Join(allowed, ", "))}
		}
		if slices.Contains(by[:i], b) {
			return nil, &BadQuery{Words: fmt.Sprintf("by names %s twice", b)}
		}
	}
	return slices.Clone(by), nil
}

// folder is p as a clean path, with ~ expanded to the user's home.
func (s *Service) folder(p string) string {
	if s.o.HomeDir != "" && (p == "~" || strings.HasPrefix(p, "~/")) {
		p = filepath.Join(s.o.HomeDir, strings.TrimPrefix(p, "~"))
	}
	return filepath.Clean(p)
}

// Project is the project of an agent working in cwd: its folder, with a
// Claude Code worktree (<folder>/.claude/worktrees/<name>, or a folder in
// one) counted as its repository's. It doesn't run git.
func Project(cwd string) string {
	if repository, _, ok := strings.Cut(cwd, worktrees); ok {
		return repository
	}
	return cwd
}

// worktrees is where Claude Code keeps a repository's worktrees, under it.
const worktrees = "/.claude/worktrees/"

// agent is what a row says of an agent, and what a query narrows by.
type agent struct {
	title, cwd, project, harness, host string
	intent                             model.Intent
}

// agents is every agent attn keeps, by id, and the ids of the chief's desk's.
func (s *Service) agents(ctx context.Context) (map[string]agent, map[string]bool, error) {
	followed, err := s.o.Store.Followed(ctx)
	if err != nil {
		return nil, nil, err
	}
	archived, err := s.o.Store.Archived(ctx)
	if err != nil {
		return nil, nil, err
	}
	out := make(map[string]agent, len(followed)+len(archived))
	add := func(a store.Agent) {
		out[a.ID] = agent{
			title: cmp.Or(a.Card.Title, a.Title), cwd: a.Cwd, project: Project(a.Cwd), harness: a.Harness, host: a.Host,
			intent: a.Intent.Kind,
		}
	}
	for _, f := range followed {
		add(f.Agent)
	}
	for _, a := range archived {
		add(a.Agent)
	}
	chief := map[string]bool{}
	if s.o.ChiefHome != "" {
		desk, err := s.o.Store.HostedIn(ctx, s.o.ChiefHome)
		if err != nil {
			return nil, nil, err
		}
		for _, h := range desk {
			if h.AgentID != "" {
				chief[h.AgentID] = true
			}
		}
	}
	return out, chief, nil
}

// keeps reports whether q counts agent id: not one of the chief's desk's,
// and in the project or the agent q narrows to.
func (q query) keeps(id string, a agent, chief map[string]bool) bool {
	switch {
	case chief[id]:
		return false
	case q.Agent != "":
		return id == q.Agent
	case q.Project != "":
		return a.project == q.Project
	}
	return true
}

// keysOf is the keys of q's row for agent id on day.
func (q query) keysOf(day, id string, a agent) model.StatsKeys {
	var k model.StatsKeys
	for _, b := range q.By {
		switch b {
		case model.ByDay:
			k.Day = day
		case model.ByProject:
			k.Project = a.project
		case model.ByAgent:
			k.Agent, k.Title = id, a.title
		case model.ByHarness:
			k.Harness = a.harness
		}
	}
	return k
}

// byDayAlone reports whether q's rows are one per day. Those are ordered
// oldest first, so the 500-row cap can't cut them.
func (q query) byDayAlone() bool { return slices.Equal(q.By, []string{model.ByDay}) }

// head is what an answer to q says beside its rows: how many rows were left
// out, the days in range it holds nothing for (those covered rejects), and
// notes.
func (s *Service) head(q query, more int, covered func(day string) bool, notes []string) model.StatsHead {
	h := model.StatsHead{From: q.From, To: q.To, Zone: s.zone(), By: q.By, More: more, MissingDays: []string{}, Notes: notes}
	if h.By == nil {
		h.By = []string{}
	}
	for _, d := range q.days {
		if !covered(d) {
			h.MissingDays = append(h.MissingDays, d)
		}
	}
	return h
}

// zone is the time zone days are counted in, by its name, else by its
// abbreviation and offset now.
func (s *Service) zone() string {
	if name := s.o.Loc.String(); name != "Local" && name != "" {
		return name
	}
	return s.o.Now().In(s.o.Loc).Format("MST -07:00")
}

// counted is a range's numbers, each agent's for each day, and the days
// attn holds: rolled up, held whole (heldWhole), or today.
type counted struct {
	numbers map[DayAgent]Numbers
	covered map[string]bool
}

// count is the numbers of q's days: a rolled-up day from agent_days, any
// other from the event log (Count) where attn holds it whole, so a day reads
// the same before and after its roll-up.
func (s *Service) count(ctx context.Context, q query, intents map[string]model.Intent) (counted, error) {
	out := counted{numbers: map[DayAgent]Numbers{}, covered: map[string]bool{}}
	rolled, err := s.o.Store.RolledDays(ctx, q.From, q.To)
	if err != nil {
		return counted{}, err
	}
	rows, err := s.o.Store.AgentDays(ctx, q.From, q.To)
	if err != nil {
		return counted{}, err
	}
	for _, d := range rolled {
		out.covered[d] = true
	}
	for _, r := range rows {
		if !out.covered[r.Day] {
			continue
		}
		k := DayAgent{Day: r.Day, Agent: r.AgentID}
		if out.numbers[k] == nil {
			out.numbers[k] = Numbers{}
		}
		out.numbers[k][r.Metric] = r.Value
	}
	var open []time.Time
	for i, d := range q.days {
		if !out.covered[d] {
			open = append(open, q.starts[i])
		}
	}
	if len(open) == 0 {
		return out, nil
	}
	now := s.o.Now()
	until := minTime(open[len(open)-1].AddDate(0, 0, 1), now)
	events, err := s.o.Store.EventsSince(ctx, time.Time{})
	if err != nil {
		return counted{}, err
	}
	errands, err := s.o.Store.ErrandsBegun(ctx, open[0], until)
	if err != nil {
		return counted{}, err
	}
	numbers := Count(events, errands, Span{Loc: s.o.Loc, From: open[0], Until: until, Intents: intents})
	recorded := s.recorded(events, errands)
	whole, today := s.wholeFrom(now), s.midnight(now)
	held := map[string]bool{}
	for _, start := range open {
		// Today is held once attn has any event: the daemon is recording it now,
		// with the status carried in from before.
		if heldWhole(start, whole, recorded) || start.Equal(today) && len(events) > 0 {
			d := start.Format(time.DateOnly)
			held[d], out.covered[d] = true, true
		}
	}
	for k, n := range numbers {
		if held[k.Day] {
			out.numbers[k] = n
		}
	}
	return out, nil
}

// heldWhole reports whether attn holds the closed day starting at start
// whole: all its events kept (it began at or after whole, see wholeFrom)
// and attn recording that day. The roll-up and the event-log answers count
// only such days, so a day reads the same before and after its roll-up. Any
// other day is missing: before attn kept events, daemon off all day, or
// partly pruned.
func heldWhole(start, whole time.Time, recorded map[string]bool) bool {
	return !start.Before(whole) && recorded[start.Format(time.DateOnly)]
}

// wholeFrom is the start of the oldest local day whose events attn holds
// whole at now: the first to begin after the prune horizon
// (store.EventRetention before now).
func (s *Service) wholeFrom(now time.Time) time.Time {
	horizon := now.Add(-store.EventRetention)
	first := s.midnight(horizon)
	if first.Before(horizon) {
		first = first.AddDate(0, 0, 1)
	}
	return first
}

// recorded is the local days with an event or a begun errand: the days attn
// was recording.
func (s *Service) recorded(events []store.Event, errands []model.Errand) map[string]bool {
	out := map[string]bool{}
	for _, e := range events {
		out[e.At.In(s.o.Loc).Format(time.DateOnly)] = true
	}
	for _, e := range errands {
		out[e.StartedAt.In(s.o.Loc).Format(time.DateOnly)] = true
	}
	return out
}

// row is one row of an answer: its keys, its summed numbers, and the agent
// of its longest wait.
type row struct {
	keys    model.StatsKeys
	numbers Numbers
	longest string
}

// rows is c's numbers as q's rows: one per key combination of q's by, for
// the agents q keeps on days with any of metrics, ordered by the first
// metric, largest first (oldest day first when by day alone), cut to
// maxRows with the rest counted.
func rows(c counted, q query, agents map[string]agent, chief map[string]bool, metrics []string) ([]*row, int) {
	byKeys := map[model.StatsKeys]*row{}
	for k, n := range c.numbers {
		a := agents[k.Agent]
		if !q.keeps(k.Agent, a, chief) || !slices.ContainsFunc(metrics, func(m string) bool { return n[m] != 0 }) {
			continue
		}
		keys := q.keysOf(k.Day, k.Agent, a)
		r := byKeys[keys]
		if r == nil {
			r = &row{keys: keys, numbers: Numbers{}}
			byKeys[keys] = r
		}
		before := r.numbers[MetricWaitLongestS]
		r.numbers.add(n)
		if r.numbers[MetricWaitLongestS] > before {
			r.longest = k.Agent
		}
	}
	out := make([]*row, 0, len(byKeys))
	for _, r := range byKeys {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b *row) int {
		if !q.byDayAlone() {
			if c := cmp.Compare(b.numbers[metrics[0]], a.numbers[metrics[0]]); c != 0 {
				return c
			}
		}
		return compareKeys(a.keys, b.keys)
	})
	return cut(out)
}

// compareKeys orders two rows' keys by day, project, title, agent and
// harness.
func compareKeys(a, b model.StatsKeys) int {
	return cmp.Or(cmp.Compare(a.Day, b.Day), cmp.Compare(a.Project, b.Project), cmp.Compare(a.Title, b.Title),
		cmp.Compare(a.Agent, b.Agent), cmp.Compare(a.Harness, b.Harness))
}

// cut cuts rows to maxRows, and returns how many it left out.
func cut[T any](rows []T) ([]T, int) {
	if len(rows) <= maxRows {
		return rows, 0
	}
	return rows[:maxRows], len(rows) - maxRows
}

// intentsOf is each agent's intent now, by id.
func intentsOf(agents map[string]agent) map[string]model.Intent {
	out := make(map[string]model.Intent, len(agents))
	for id, a := range agents {
		out[id] = a.intent
	}
	return out
}
