package mcpserver

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/statement"
)

// The stats tools, each one read of GET /v1/stats/{name}, returned as the
// daemon answers with every string cleaned; and sql, one read-only statement
// over views of a copy of attn.db (GET /v1/sql).

// statsIn is the input of every stats tool except stats_tokens and
// stats_usage.
type statsIn struct {
	model.StatsQuery
}

// constrain sets from and to as dates, and by to up to two of its keys.
func (statsIn) constrain(s *jsonschema.Schema) {
	constrainQuery(s, model.ByDay, model.ByProject, model.ByAgent, model.ByHarness)
}

// tokensIn is stats_tokens' input, which can also be by model.
type tokensIn struct {
	model.StatsQuery
}

func (tokensIn) constrain(s *jsonschema.Schema) {
	constrainQuery(s, model.ByDay, model.ByProject, model.ByAgent, model.ByHarness, model.ByModel)
}

// usageIn is stats_usage's input: the account's windows belong to no agent
// or project.
type usageIn struct {
	From string `json:"from,omitempty" jsonschema:"the first day counted, a local date (YYYY-MM-DD); six days before to unless given"`
	To   string `json:"to,omitempty" jsonschema:"the last day counted, a local date (YYYY-MM-DD); today unless given, and never after it"`
}

func (usageIn) constrain(s *jsonschema.Schema) { constrainDates(s) }

// constrainQuery sets, in a stats tool's input schema, from and to as dates
// and by to up to two of keys.
func constrainQuery(s *jsonschema.Schema, keys ...string) {
	constrainDates(s)
	by := s.Properties["by"]
	by.Type, by.Types, by.MaxItems, by.UniqueItems = "array", nil, new(2), true
	by.Description = "up to two of " + strings.Join(keys[:len(keys)-1], ", ") + " and " + keys[len(keys)-1] + ", to give a row each of"

	enum := make([]any, len(keys))
	for i, k := range keys {
		enum[i] = k
	}
	by.Items.Enum = enum
}

func constrainDates(s *jsonschema.Schema) {
	for _, d := range []string{"from", "to"} {
		s.Properties[d].Pattern = `^[0-9]{4}-[0-9]{2}-[0-9]{2}$`
	}
}

type sqlIn struct {
	Statement string `json:"statement" jsonschema:"one SELECT or WITH statement over the views this tool's description lists"`
}

func (sqlIn) constrain(s *jsonschema.Schema) {
	s.Properties["statement"].MinLength, s.Properties["statement"].MaxLength = new(1), new(statement.MaxBytes)
}

func (t tools) statsTime(ctx context.Context, in statsIn) (string, model.TimeStats, error) {
	var out model.TimeStats
	if err := t.r.Stats(ctx, model.StatsTime, in.StatsQuery, &out); err != nil {
		return "", model.TimeStats{}, err
	}
	cleanHead(&out.StatsHead)
	lines := make([]string, len(out.Rows))
	for i := range out.Rows {
		r := &out.Rows[i]
		cleanKeys(&r.StatsKeys)
		lines[i] = rowText(r.StatsKeys,
			num{"running_s", r.RunningS}, num{"needs_you_s", r.NeedsYouS}, num{"needs_approval_s", r.NeedsApprovalS},
			num{"needs_question_s", r.NeedsQuestionS}, num{"needs_dialog_s", r.NeedsDialogS},
			num{"needs_turn_done_s", r.NeedsTurnDoneS}, num{"needs_error_s", r.NeedsErrorS}, num{"needs_exited_s", r.NeedsExitedS},
			num{"waiting_s", r.WaitingS}, num{"paused_s", r.PausedS}, num{"unknown_s", r.UnknownS}, num{"turns", r.Turns})
	}
	return statsText(out.StatsHead, lines), out, nil
}

func (t tools) statsWaits(ctx context.Context, in statsIn) (string, model.WaitStats, error) {
	var out model.WaitStats
	if err := t.r.Stats(ctx, model.StatsWaits, in.StatsQuery, &out); err != nil {
		return "", model.WaitStats{}, err
	}
	cleanHead(&out.StatsHead)
	lines := make([]string, 0, len(out.Rows)+len(out.Open)+1)
	for i := range out.Rows {
		r := &out.Rows[i]
		cleanKeys(&r.StatsKeys)
		line := rowText(r.StatsKeys,
			num{"waits", r.Waits}, num{"wait_s", r.WaitS}, num{"under_1m", r.Under1m}, num{"from_1_to_5m", r.From1To5m},
			num{"from_5_to_15m", r.From5To15m}, num{"from_15_to_60m", r.From15To60m}, num{"from_1_to_4h", r.From1To4h},
			num{"over_4h", r.Over4h}, num{"needs_approval", r.NeedsApproval}, num{"needs_question", r.NeedsQuestion},
			num{"needs_dialog", r.NeedsDialog}, num{"needs_turn_done", r.NeedsTurnDone}, num{"needs_error", r.NeedsError},
			num{"needs_exited", r.NeedsExited})
		if l := r.Longest; l != nil {
			l.Agent, l.Title = clean(l.Agent), clean(l.Title)
			line += fmt.Sprintf("; longest %ds, %s “%s”, ended %s", l.Seconds, l.Agent, l.Title, l.EndedAt.Format("2006-01-02 15:04"))
		}
		lines = append(lines, line)
	}
	if len(out.Open) > 0 {
		lines = append(lines, "open now:")
	}
	for i := range out.Open {
		o := &out.Open[i]
		o.Agent, o.Title, o.Project, o.Because = clean(o.Agent), clean(o.Title), clean(o.Project), clean(o.Because)
		lines = append(lines, fmt.Sprintf("- %s “%s” in %s: %s for %ds", o.Agent, o.Title, o.Project, o.Because, o.WaitedS))
	}
	return statsText(out.StatsHead, lines), out, nil
}

func (t tools) statsAgents(ctx context.Context, in statsIn) (string, model.AgentStats, error) {
	var out model.AgentStats
	if err := t.r.Stats(ctx, model.StatsAgents, in.StatsQuery, &out); err != nil {
		return "", model.AgentStats{}, err
	}
	cleanHead(&out.StatsHead)
	lines := make([]string, len(out.Rows))
	for i := range out.Rows {
		r := &out.Rows[i]
		cleanKeys(&r.StatsKeys)
		lines[i] = rowText(r.StatsKeys,
			num{"begun", r.Begun}, num{"left_done", r.LeftDone}, num{"left_dropped", r.LeftDropped}, num{"left_ended", r.LeftEnded},
			num{"resume_failed", r.ResumeFailed}, num{"seen", r.Seen}, num{"intents", r.Intents},
			num{"card_writes_you", r.CardWritesYou}, num{"card_writes_chief", r.CardWritesChief}, num{"replies", r.Replies},
			num{"resumes", r.Resumes}, num{"restarts", r.Restarts}, num{"moves", r.Moves})
	}
	return statsText(out.StatsHead, lines), out, nil
}

func (t tools) statsTokens(ctx context.Context, in tokensIn) (string, model.TokenStats, error) {
	var out model.TokenStats
	if err := t.r.Stats(ctx, model.StatsTokens, in.StatsQuery, &out); err != nil {
		return "", model.TokenStats{}, err
	}
	cleanHead(&out.StatsHead)
	lines := make([]string, 0, len(out.Rows)+len(out.Claude)+2)
	for i := range out.Rows {
		r := &out.Rows[i]
		cleanKeys(&r.StatsKeys)
		r.Model = clean(r.Model)
		line := rowText(r.StatsKeys,
			num{"responses", r.Responses}, num{"input", r.Input}, num{"cache_write", r.CacheWrite}, num{"cache_read", r.CacheRead},
			num{"output", r.Output}, num{"sub_responses", r.SubResponses}, num{"sub_input", r.SubInput},
			num{"sub_cache_write", r.SubCacheWrite}, num{"sub_cache_read", r.SubCacheRead}, num{"sub_output", r.SubOutput})
		if r.Model != "" {
			line = r.Model + " · " + line
		}
		lines = append(lines, line)
	}
	if len(out.Claude) > 0 {
		lines = append(lines, "Claude's own totals, whole conversations:")
	}
	for i := range out.Claude {
		c := &out.Claude[i]
		c.Project, c.Agent, c.Title = clean(c.Project), clean(c.Agent), clean(c.Title)
		lines = append(lines, "- "+rowText(model.StatsKeys{Project: c.Project, Agent: c.Agent, Title: c.Title},
			num{"conversations", int64(c.Conversations)}, num{"input", c.Input}, num{"cache_write", c.CacheWrite},
			num{"cache_read", c.CacheRead}, num{"output", c.Output}, num{"lines_added", c.LinesAdded},
			num{"lines_removed", c.LinesRemoved})+fmt.Sprintf(", cost_usd %.2f", c.CostUSD))
	}
	cv := out.Covers
	lines = append(lines, fmt.Sprintf("conversations read %d, with no transcript found %d, on another host %d", cv.Read, cv.NoTranscript, cv.OtherHost))
	return statsText(out.StatsHead, lines), out, nil
}

func (t tools) statsUsage(ctx context.Context, in usageIn) (string, model.UsageStats, error) {
	var out model.UsageStats
	if err := t.r.Stats(ctx, model.StatsUsage, model.StatsQuery{From: in.From, To: in.To}, &out); err != nil {
		return "", model.UsageStats{}, err
	}
	cleanHead(&out.StatsHead)
	for i := range out.Rows {
		out.Rows[i].Day = clean(out.Rows[i].Day)
	}
	for _, k := range usageKeysOf(&out) {
		k.Host, k.Harness, k.ConfigDir, k.Limit, k.Window = clean(k.Host), clean(k.Harness), clean(k.ConfigDir), clean(k.Limit), clean(k.Window)
	}
	name := windowNamer(&out)
	lines := make([]string, 0, len(out.Rows)+len(out.Resets)+len(out.Samples)+2)
	for _, r := range out.Rows {
		lines = append(lines, fmt.Sprintf("%s · %s: peak %.0f%%, last %.0f%%, %d samples", r.Day, name(r.UsageKeys), r.Peak, r.Last, r.Samples))
	}
	if len(out.Resets) > 0 {
		lines = append(lines, "resets:")
	}
	for _, r := range out.Resets {
		lines = append(lines, fmt.Sprintf("- %s reset %s at peak %.0f%%", name(r.UsageKeys), r.ResetsAt.Format("2006-01-02 15:04"), r.Peak))
	}
	if len(out.Samples) > 0 {
		lines = append(lines, "samples:")
	}
	for _, sm := range out.Samples {
		lines = append(lines, fmt.Sprintf("- %s %s %.0f%%", sm.At.Format("2006-01-02 15:04"), name(sm.UsageKeys), sm.UsedPercent))
	}
	return statsText(out.StatsHead, lines), out, nil
}

// usageKeysOf are the keys of every row, reset and sample of out, in place.
func usageKeysOf(out *model.UsageStats) []*model.UsageKeys {
	keys := make([]*model.UsageKeys, 0, len(out.Rows)+len(out.Resets)+len(out.Samples))
	for i := range out.Rows {
		keys = append(keys, &out.Rows[i].UsageKeys)
	}
	for i := range out.Resets {
		keys = append(keys, &out.Resets[i].UsageKeys)
	}
	for i := range out.Samples {
		keys = append(keys, &out.Samples[i].UsageKeys)
	}
	return keys
}

// windowNamer returns what a line of out's text calls a window: its length,
// since the harness's own name for it says nothing to a reader. Where a limit
// has several of one length on one day, those after the first are numbered,
// in the order of their names, so the range asked for doesn't change which is
// which. Where the lines are of more than one limit it says whose first, with
// the config directory where a harness has several. An older daemon says
// neither whose a window is nor how long: its name says that.
func windowNamer(out *model.UsageStats) func(model.UsageKeys) string {
	type limit struct{ host, harness, dir, id string }
	type length struct {
		limit
		label string
	}
	type day struct {
		length
		date string
	}
	limitOf := func(k model.UsageKeys) limit { return limit{k.Host, k.Harness, k.ConfigDir, k.Limit} }
	lengthOf := func(k model.UsageKeys) length { return length{limitOf(k), model.WindowLabel(k.Minutes)} }
	add := func(to []string, s string) []string {
		if slices.Contains(to, s) {
			return to
		}
		return append(to, s)
	}
	limits := map[limit]bool{}
	dirs := map[limit][]string{}     // by host and harness alone
	windows := map[length][]string{} // in the harness's names
	for _, k := range usageKeysOf(out) {
		limits[limitOf(*k)] = true
		who := limit{host: k.Host, harness: k.Harness}
		dirs[who] = add(dirs[who], k.ConfigDir)
		windows[lengthOf(*k)] = add(windows[lengthOf(*k)], k.Window)
	}
	for _, names := range windows {
		slices.Sort(names)
	}
	// A window whose length moved to another name on another day has no twin.
	first := map[day]string{}
	twins := map[length]bool{}
	for _, r := range out.Rows {
		of := day{lengthOf(r.UsageKeys), r.Day}
		if w, ok := first[of]; ok && w != r.Window {
			twins[of.length] = true
		}
		first[of] = r.Window
	}
	return func(k model.UsageKeys) string {
		if k.Harness == "" {
			return k.Window
		}
		label := model.WindowLabel(k.Minutes)
		if len(limits) == 1 {
			switch k.Minutes {
			case model.FiveHourMinutes:
				label = "five_hour"
			case model.SevenDayMinutes:
				label = "seven_day"
			}
		}
		if of := lengthOf(k); twins[of] {
			if i := slices.Index(windows[of], k.Window); i > 0 {
				label += fmt.Sprintf(" #%d", i+1)
			}
		}
		if len(limits) == 1 {
			return label
		}
		who := k.Harness
		if k.Host != "" {
			who += " on " + k.Host
		}
		if len(dirs[limit{host: k.Host, harness: k.Harness}]) > 1 {
			who += " (" + k.ConfigDir + ")"
		}
		return who + ", limit " + k.Limit + ", " + label
	}
}

func (t tools) statsChief(ctx context.Context, in statsIn) (string, model.ChiefStats, error) {
	var out model.ChiefStats
	if err := t.r.Stats(ctx, model.StatsChief, in.StatsQuery, &out); err != nil {
		return "", model.ChiefStats{}, err
	}
	cleanHead(&out.StatsHead)
	lines := make([]string, 0, len(out.Rows)+len(out.Desk)+1)
	for i := range out.Rows {
		r := &out.Rows[i]
		cleanKeys(&r.StatsKeys)
		lines = append(lines, rowText(r.StatsKeys,
			num{"errands", r.Errands}, num{"done", r.Done}, num{"failed", r.Failed}, num{"stale", r.Stale},
			num{"skipped", r.Skipped}, num{"for_turn", r.ForTurn}, num{"for_opened", r.ForOpened},
			num{"for_tripwire", r.ForTripwire}, num{"tokens_in", r.TokensIn}, num{"tokens_out", r.TokensOut},
			num{"tokens_cached", r.TokensCached}, num{"fields_written", r.FieldsWritten}, num{"fields_yours", r.FieldsYours})+fmt.Sprintf(", cost_usd %.2f", r.CostUSD))
	}
	if len(out.Desk) > 0 {
		lines = append(lines, "the desk's own tokens:")
	}
	for i := range out.Desk {
		d := &out.Desk[i]
		d.Day = clean(d.Day)
		lines = append(lines, "- "+rowText(model.StatsKeys{Day: d.Day},
			num{"responses", d.Responses}, num{"input", d.Input}, num{"cache_write", d.CacheWrite}, num{"cache_read", d.CacheRead},
			num{"output", d.Output}))
	}
	if len(out.Proposals) > 0 {
		lines = append(lines, "proposals:")
	}
	for i := range out.Proposals {
		p := &out.Proposals[i]
		p.Kind = model.ProposalKind(clean(string(p.Kind)))
		lines = append(lines, "- "+string(p.Kind)+rowText(model.StatsKeys{}, num{"made", p.Made}, num{"accepted", p.Accepted},
			num{"declined", p.Declined}, num{"expired", p.Expired}, num{"superseded", p.Superseded}, num{"open", p.Open}))
	}
	return statsText(out.StatsHead, lines), out, nil
}

func (t tools) sql(ctx context.Context, in sqlIn) (string, model.SQLResult, error) {
	out, err := t.r.SQL(ctx, in.Statement)
	if err != nil {
		return "", model.SQLResult{}, err
	}
	names := make([]string, len(out.Columns))
	for i := range out.Columns {
		c := &out.Columns[i]
		c.Name, c.Type = clean(c.Name), clean(c.Type)
		names[i] = c.Name
	}
	var s strings.Builder
	s.WriteString(strings.Join(names, " | ") + "\n")
	for _, row := range out.Rows {
		cells := make([]string, len(row))
		for i, v := range row {
			if text, ok := v.(string); ok {
				row[i] = clean(text)
			}
			cells[i] = cell(row[i])
		}
		s.WriteString(strings.Join(cells, " | ") + "\n")
	}
	fmt.Fprintf(&s, "%d rows, from a copy of attn's database taken %s ago, in %d ms", len(out.Rows), t.since(out.AsOf), out.TookMS)
	if words, ok := cutWords[out.Cut]; ok {
		s.WriteString("; cut short " + words)
	}
	s.WriteString("\n")
	return s.String(), out, nil
}

// cutWords says where sql's rows stopped short, by its answer's cut.
var cutWords = map[string]string{
	model.SQLCutRows:  "past 1000 rows",
	model.SQLCutBytes: "past 256 KB of rows",
}

// cell is a value of sql's answer as text: NULL, a blob by its length, and
// anything else as JSON.
func cell(v any) string {
	switch v := v.(type) {
	case nil:
		return "NULL"
	case map[string]any:
		return fmt.Sprintf("<blob of %v bytes>", v["bytes"])
	case string:
		return v
	}
	return fmt.Sprint(v)
}

// cleanHead cleans the head of a stats answer.
func cleanHead(h *model.StatsHead) {
	h.From, h.To, h.Zone = clean(h.From), clean(h.To), clean(h.Zone)
	for _, list := range [][]string{h.By, h.MissingDays, h.Notes} {
		for i := range list {
			list[i] = clean(list[i])
		}
	}
}

// cleanKeys cleans a row's keys: a title holds the user's agents' words.
func cleanKeys(k *model.StatsKeys) {
	k.Day, k.Project, k.Agent, k.Title, k.Harness = clean(k.Day), clean(k.Project), clean(k.Agent), clean(k.Title), clean(k.Harness)
}

// num is one of a row's numbers, by its name.
type num struct {
	name string
	n    int64
}

// rowText is a stats row as a line: its keys, then each non-zero number by
// name.
func rowText(k model.StatsKeys, numbers ...num) string {
	var keys []string
	for _, v := range []string{k.Day, k.Project, k.Harness} {
		if v != "" {
			keys = append(keys, v)
		}
	}
	if k.Agent != "" {
		keys = append(keys, fmt.Sprintf("%s “%s”", k.Agent, k.Title))
	}
	var nums []string
	for _, n := range numbers {
		if n.n != 0 {
			nums = append(nums, fmt.Sprintf("%s %d", n.name, n.n))
		}
	}
	if len(nums) == 0 {
		nums = []string{"nothing"}
	}
	return strings.Join(keys, " · ") + ": " + strings.Join(nums, ", ")
}

// statsText is a stats answer as text: its range, its rows' lines, the rows
// left out, the days with no data, and its notes.
func statsText(h model.StatsHead, lines []string) string {
	var s strings.Builder
	fmt.Fprintf(&s, "%s to %s (%s)", h.From, h.To, h.Zone)
	if len(h.By) > 0 {
		fmt.Fprintf(&s, ", by %s", strings.Join(h.By, " and "))
	}
	s.WriteString(":\n")
	if len(lines) == 0 {
		s.WriteString("nothing counted\n")
	}
	for _, l := range lines {
		s.WriteString(l + "\n")
	}
	if h.More > 0 {
		fmt.Fprintf(&s, "and %d rows more\n", h.More)
	}
	if len(h.MissingDays) > 0 {
		fmt.Fprintf(&s, "attn holds nothing for %s\n", strings.Join(h.MissingDays, ", "))
	}
	for _, n := range h.Notes {
		s.WriteString("note: " + n + "\n")
	}
	return s.String()
}
