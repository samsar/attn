package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/textutil"
)

// An agent's card says what it is working on, each field with its author, time
// and version. Writes are compare-and-set; your fields can't be overwritten
// until you clear them. The health line is the chief's alone.

// Kinds of refusal a card write returns, each wrapped in a *Refusal, besides
// ErrNotFound and ErrInvalid.
var (
	// ErrStale means the write was made at a version the card is no longer at:
	// someone wrote it since.
	ErrStale = errors.New("stale")
	// ErrYours means someone other than you wrote to a field you wrote.
	ErrYours = errors.New("written by you")
)

// Bounds on what a card holds. A title is as long as a Claude title may be;
// goal, done-when, next step and what it needs from you take a few
// sentences; where it stands, a line; a decision, a sentence or two.
const (
	maxCardTitleRunes = 200
	maxCardTextRunes  = 1000
	maxStandsRunes    = 200
	maxDecisionRunes  = 300
	maxLinkLabelRunes = 200
	maxURLBytes       = 2000
	// maxCardItems is the most decisions, or links, a card holds.
	maxCardItems = 20
	// maxHealthWhyRunes caps the chief's reason for its verdict to a line.
	maxHealthWhyRunes = 200
	// versionsShown is how many of a card's latest writes it shows.
	versionsShown = 10
)

// Card returns agent id's card as clients see it: each field with who wrote
// it, marked changed when someone other than you wrote it after version
// since, or, without since, after the version you last looked at.
func (s *State) Card(id string, since *int64) (model.Card, error) {
	a, err := s.lookUp(id)
	if err != nil {
		return model.Card{}, err
	}
	judged := a.rec.CardSeen
	if since != nil {
		judged = *since
	}
	return s.readCard(a.rec, judged)
}

// readCard returns rec's card as the store keeps it, with changed judged
// against version since.
func (s *State) readCard(rec store.Agent, since int64) (model.Card, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	fields, err := s.store.CardFields(ctx, rec.ID)
	if err != nil {
		return model.Card{}, err
	}
	versions, err := s.store.CardVersions(ctx, rec.ID, versionsShown)
	if err != nil {
		return model.Card{}, err
	}
	return cardOf(rec, fields, versions, since)
}

// WriteCard writes p on agent id's card as by, read at version, refusing a
// stale version (ErrStale) or a write over your field (ErrYours). It re-reads
// the card after releasing mu, so a slow store holds up no poll.
func (s *State) WriteCard(id string, by model.Author, version int64, p model.CardPatch, now time.Time) (model.Card, error) {
	written, rec, err := s.lockedWriteCard(id, by, writeNote{}, version, p, now)
	if err != nil {
		return model.Card{}, err
	}
	c, err := s.readCard(rec, rec.CardSeen)
	if err != nil {
		s.log.Warn("couldn't read the card just written; answering it as written", "agent", id, "version", written.Version, "err", err)
		return written, nil
	}
	return c, nil
}

// WriteErrandCard is WriteCard by the chief for errand, recording the errand
// and scrubbed-secret count in its event. It returns the fields it wrote.
func (s *State) WriteErrandCard(id string, version int64, p model.CardPatch, errand string, scrubbed int, now time.Time) ([]string, error) {
	c, _, err := s.lockedWriteCard(id, model.AuthorChief, writeNote{errand: errand, scrubbed: scrubbed}, version, p, now)
	if err != nil {
		return nil, err
	}
	// The card as written holds only its own write's version.
	var wrote []string
	for _, v := range c.Versions {
		wrote = append(wrote, v.Fields...)
	}
	return wrote, nil
}

// WriteChiefCard writes p on agent id's card as the chief's desk, read at
// version: the fields it writes itself (where it stands, next step, what it
// needs from you while it does, decisions, the goal) as the chief, scrubbed,
// where you haven't written them; each one you wrote it proposes instead,
// with p's why, in the same write. A title, done-when, links or how it's
// going is refused, and so is a write past the desk's caps. The card it
// answers lists the proposals made.
func (s *State) WriteChiefCard(id string, version int64, p model.CardPatch, from FromDesk, now time.Time) (model.Card, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	if err := chiefsOwn(p); err != nil {
		return model.Card{}, err
	}
	a, err := s.followed(id)
	if err != nil {
		return model.Card{}, err
	}
	if version != a.rec.Card.Version {
		return model.Card{}, refuse(ErrStale, "its card is at version %d, not %d: someone wrote it since; read it again", a.rec.Card.Version, version)
	}
	if err := s.deskRoom(from, now); err != nil {
		return model.Card{}, err
	}
	was, err := s.cardFields(id)
	if err != nil {
		return model.Card{}, err
	}
	mine, yours, err := splitYours(p, was, a.rec.Title)
	if err != nil {
		return model.Card{}, err
	}
	if len(yours) > 0 && strings.TrimSpace(p.Why) == "" {
		return model.Card{}, refuse(ErrInvalid, "the person wrote its %s: give a why, and write_card proposes the change", model.FieldLabel(yours[0]))
	}
	b := newBatch()
	if mine = whileItNeedsYou(mine, a, was); mine.Writes() {
		var scrubbed int
		mine, scrubbed = s.scrubPatch(mine)
		if a.rec, err = writeCard(b, a.rec, was, model.AuthorChief, writeNote{desk: true, scrubbed: scrubbed}, mine, now); err != nil {
			return model.Card{}, err
		}
	}
	var proposed []made
	for _, name := range yours {
		v := fieldIn(p, name)
		req := model.ProposeRequest{Agent: id, Kind: model.ProposalField, Field: name, Why: p.Why}
		if name == model.FieldDecisions {
			req.Items = append([]string{}, v.Items...)
		} else {
			req.Value = &v.Text
		}
		m, err := s.propose(b, req, from, now)
		if r, ok := errors.AsType[*Refusal](err); ok {
			// The whole write is refused, so the desk learns which line to leave out.
			return model.Card{}, refuse(r.Kind, "its %s, a line the person wrote: %s; leave it out to write the rest", model.FieldLabel(name), r.Reason)
		}
		if err != nil {
			return model.Card{}, err
		}
		proposed = append(proposed, m)
	}
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
		return model.Card{}, fmt.Errorf("save the card of %s: %w", id, err)
	}
	if written, ok := b.agents[id]; ok {
		a.rec = written
	}
	s.take(a)
	s.settle(len(b.events) > 0, now)
	fields := maps.Clone(was)
	for _, f := range b.cardFields {
		fields[f.field.Name] = f.field
	}
	c, err := cardOf(a.rec, slices.Collect(maps.Values(fields)), b.cardVersions, a.rec.CardSeen)
	if err != nil {
		return model.Card{}, err
	}
	for _, m := range proposed {
		v, err := s.proposalNow(m.p)
		if err != nil {
			return model.Card{}, err
		}
		c.Proposals = append(c.Proposals, model.Proposed{Proposal: v, Repeat: m.repeat, Superseded: m.superseded})
	}
	return c, nil
}

// chiefsOwn refuses a write of the desk's that names no field, or one it
// may only propose or never writes.
func chiefsOwn(p model.CardPatch) error {
	switch {
	case p.Title != nil || p.DoneWhen != nil:
		return refuse(ErrInvalid, "write_card writes no title or done-when: propose them, and the person accepts or declines")
	case p.Links != nil:
		return refuse(ErrInvalid, "write_card writes no links yet")
	case p.Health != nil:
		return refuse(ErrInvalid, "how it's going is the card errands' alone")
	case !p.Writes():
		return refuse(ErrInvalid, "a write of a card names a field to write")
	}
	return nil
}

// splitYours splits a write of the chief's on a card whose fields were was:
// what it writes itself, and the fields you wrote (non-empty) that it
// would change, which it proposes instead. A field it would leave as it is
// is in neither.
func splitYours(p model.CardPatch, was map[string]store.CardField, claudes string) (model.CardPatch, []string, error) {
	writes, err := fieldWrites(p, claudes)
	if err != nil {
		return model.CardPatch{}, nil, err
	}
	mine := p
	mine.Why = ""
	var yours []string
	for _, w := range writes {
		cur, written := was[w.name]
		if w.value == valueOf(cur, written, w.name) || !written || cur.By != model.AuthorYou || emptyValue(cur.Value) {
			continue
		}
		yours = append(yours, w.name)
		mine = without(mine, w.name)
	}
	return mine, yours, nil
}

// without is p writing nothing to field name.
func without(p model.CardPatch, name string) model.CardPatch {
	switch name {
	case model.FieldGoal:
		p.Goal = nil
	case model.FieldStands:
		p.Stands = nil
	case model.FieldNextStep:
		p.NextStep = nil
	case model.FieldNeeds:
		p.Needs = nil
	case model.FieldDecisions:
		p.Decisions = nil
	}
	return p
}

// fieldIn is what p writes to field name.
func fieldIn(p model.CardPatch, name string) model.FieldValue {
	text := func(v *string) model.FieldValue {
		if v == nil {
			return model.FieldValue{}
		}
		return model.FieldValue{Text: *v}
	}
	switch name {
	case model.FieldGoal:
		return text(p.Goal)
	case model.FieldStands:
		return text(p.Stands)
	case model.FieldNextStep:
		return text(p.NextStep)
	case model.FieldNeeds:
		return text(p.Needs)
	case model.FieldDecisions:
		if p.Decisions != nil {
			return model.FieldValue{Items: *p.Decisions}
		}
	}
	return model.FieldValue{}
}

// scrubPatch is p with the secrets the scrubber knows removed from what it
// writes, and how many it took.
func (s *State) scrubPatch(p model.CardPatch) (model.CardPatch, int) {
	total := 0
	text := func(v *string) *string {
		if v == nil {
			return nil
		}
		clean, n := s.scrub(*v)
		total += n
		return &clean
	}
	p.Goal, p.Stands, p.NextStep, p.Needs = text(p.Goal), text(p.Stands), text(p.NextStep), text(p.Needs)
	if p.Decisions != nil {
		items := make([]string, len(*p.Decisions))
		for i, d := range *p.Decisions {
			items[i] = *text(&d)
		}
		p.Decisions = &items
	}
	return p, total
}

// writeNote is where a card write came from, which its event keeps: the
// errand a chief's write came from and how many secrets the scrubber removed
// from its packet or words, the chief's desk (write_card), or the proposal
// you accepted; zero for a write of yours or attn's own.
type writeNote struct {
	errand   string
	scrubbed int
	desk     bool
	proposal string
}

// lockedWriteCard is WriteCard's write under mu: it returns the card as
// written and the agent's row as it then is.
func (s *State) lockedWriteCard(id string, by model.Author, note writeNote, version int64, p model.CardPatch, now time.Time) (model.Card, store.Agent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	switch {
	case !p.Writes():
		return model.Card{}, store.Agent{}, refuse(ErrInvalid, "a write of a card names a field to write")
	case p.Why != "":
		return model.Card{}, store.Agent{}, refuse(ErrInvalid, "why goes with the chief's write, for what it proposes")
	}
	a, err := s.followed(id)
	if err != nil {
		return model.Card{}, store.Agent{}, err
	}
	if version != a.rec.Card.Version {
		return model.Card{}, store.Agent{}, refuse(ErrStale, "its card is at version %d, not %d: someone wrote it since; read it again", a.rec.Card.Version, version)
	}
	was, err := s.cardFields(id)
	if err != nil {
		return model.Card{}, store.Agent{}, err
	}
	if by == model.AuthorChief {
		p = whileItNeedsYou(p, a, was)
	}
	b := newBatch()
	rec, err := writeCard(b, a.rec, was, by, note, p, now)
	if err != nil {
		return model.Card{}, store.Agent{}, err
	}
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
		return model.Card{}, store.Agent{}, fmt.Errorf("save the card of %s: %w", id, err)
	}
	// The batch saves the row with its event.
	if written, ok := b.agents[id]; ok {
		rec = written
	}
	a.rec = rec
	s.take(a)
	s.settle(len(b.events) > 0, now)
	fields := maps.Clone(was)
	for _, f := range b.cardFields {
		fields[f.field.Name] = f.field
	}
	c, err := cardOf(rec, slices.Collect(maps.Values(fields)), b.cardVersions, rec.CardSeen)
	if err != nil {
		return model.Card{}, store.Agent{}, err
	}
	return c, rec, nil
}

// cardFields returns agent id's card fields as the store keeps them, by name.
func (s *State) cardFields(id string) (map[string]store.CardField, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	fields, err := s.store.CardFields(ctx, id)
	if err != nil {
		return nil, err
	}
	out := make(map[string]store.CardField, len(fields))
	for _, f := range fields {
		out[f.Name] = f
	}
	return out, nil
}

// writeCard writes p on rec's card as by to b, with its event, at the next
// version, and returns rec with the board's view of its card; was is the stored
// fields. Unchanged fields aren't written. Callers hold mu.
func writeCard(b *batch, rec store.Agent, was map[string]store.CardField, by model.Author, note writeNote, p model.CardPatch, now time.Time) (store.Agent, error) {
	if by != model.AuthorChief && p.Health != nil && !p.Health.Empty() {
		return store.Agent{}, refuse(ErrInvalid, "how it's going is the chief's to say: you can clear it, not write it")
	}
	writes, err := fieldWrites(p, rec.Title)
	if err != nil {
		return store.Agent{}, err
	}
	version := rec.Card.Version + 1
	var names []string
	for _, w := range writes {
		cur, written := was[w.name]
		if w.value == valueOf(cur, written, w.name) {
			continue
		}
		if by != model.AuthorYou && written && cur.By == model.AuthorYou && !emptyValue(cur.Value) {
			return store.Agent{}, refuse(ErrYours, "you wrote its %s: only you can change it, or clear it to give it back", model.FieldLabel(w.name))
		}
		b.cardFields = append(b.cardFields, cardField{agentID: rec.ID, field: store.CardField{Name: w.name, Value: w.value, By: by, At: now, Version: version}})
		names = append(names, w.name)
		switch w.name {
		case model.FieldTitle:
			rec.Card.Title = w.value
		case model.FieldGoal:
			rec.Card.Goal = w.value
		case model.FieldDoneWhen:
			rec.Card.DoneWhen = w.value
		}
	}
	if len(names) == 0 {
		return rec, nil
	}
	rec.Card.Version = version
	b.cardVersions = append(b.cardVersions, store.CardVersion{AgentID: rec.ID, Version: version, By: by, At: now, Fields: names})
	return rec, b.event(rec, now, sourceOf(by), store.EventCard, cardPayload{
		Version: version, Fields: names, Errand: note.errand, Scrubbed: note.scrubbed, Desk: note.desk, Proposal: note.proposal,
	})
}

// sourceOf returns the event source of a card write by by.
func sourceOf(by model.Author) store.Source {
	if by == model.AuthorChief {
		return store.SourceChief
	}
	return store.SourceYou
}

// fieldWrite is a field a write sets: its name and its value as the store
// keeps it.
type fieldWrite struct{ name, value string }

// fieldWrites returns what p writes, field by field, cleaned and checked, in
// client order. A title equal to claudes, Claude's own, isn't kept as yours, so
// the card follows Claude's again.
func fieldWrites(p model.CardPatch, claudes string) ([]fieldWrite, error) {
	var out []fieldWrite
	text := func(name string, v *string, limit int) {
		if v != nil {
			out = append(out, fieldWrite{name, textutil.Clean(*v, limit)})
		}
	}
	if p.Title != nil {
		title := textutil.Clean(*p.Title, maxCardTitleRunes)
		if title == claudes {
			title = ""
		}
		out = append(out, fieldWrite{model.FieldTitle, title})
	}
	text(model.FieldGoal, p.Goal, maxCardTextRunes)
	text(model.FieldDoneWhen, p.DoneWhen, maxCardTextRunes)
	text(model.FieldStands, p.Stands, maxStandsRunes)
	text(model.FieldNextStep, p.NextStep, maxCardTextRunes)
	text(model.FieldNeeds, p.Needs, maxCardTextRunes)
	if p.Decisions != nil {
		decisions, err := cleanDecisions(*p.Decisions)
		if err != nil {
			return nil, err
		}
		out = append(out, fieldWrite{model.FieldDecisions, listValue(decisions)})
	}
	if p.Links != nil {
		links, err := cleanLinks(*p.Links)
		if err != nil {
			return nil, err
		}
		out = append(out, fieldWrite{model.FieldLinks, listValue(links)})
	}
	if p.Health != nil {
		health, err := healthValue(*p.Health)
		if err != nil {
			return nil, err
		}
		out = append(out, fieldWrite{model.FieldHealth, health})
	}
	return out, nil
}

// healthValue returns h as the store keeps it: a JSON object of its verdict
// and why, cleaned, or nothing for an empty line, which clears it.
func healthValue(h model.HealthLine) (string, error) {
	h.Why = textutil.Clean(h.Why, maxHealthWhyRunes)
	switch {
	case h.Empty():
		return "", nil
	case !slices.Contains(model.Verdicts, h.Verdict):
		return "", refuse(ErrInvalid, "how it's going is fine, watch or stuck, not %q", textutil.Clean(string(h.Verdict), 20))
	}
	b, err := json.Marshal(h)
	if err != nil {
		return "", fmt.Errorf("encode a health line: %w", err)
	}
	return string(b), nil
}

// clearHealth clears rec's card's health line, if any, as the chief, to b,
// as rec leaves the board: the chief's verdict on how it was going says
// nothing about it if it comes back. Callers hold mu.
func (s *State) clearHealth(b *batch, rec store.Agent, now time.Time) (store.Agent, error) {
	was, err := s.cardFields(rec.ID)
	if err != nil {
		return store.Agent{}, err
	}
	if f, ok := was[model.FieldHealth]; !ok || emptyValue(f.Value) {
		return rec, nil
	}
	return writeCard(b, rec, was, model.AuthorChief, writeNote{}, model.CardPatch{Health: &model.HealthLine{}}, now)
}

// clearChiefsNeeds clears the chief's needs line on rec's card, as the chief,
// once the agent moves on; yours stays. Callers hold mu.
func (s *State) clearChiefsNeeds(b *batch, rec store.Agent, now time.Time) (store.Agent, error) {
	was, err := s.cardFields(rec.ID)
	if err != nil {
		return store.Agent{}, err
	}
	if f, ok := was[model.FieldNeeds]; !ok || f.By != model.AuthorChief || emptyValue(f.Value) {
		return rec, nil
	}
	return writeCard(b, rec, was, model.AuthorChief, writeNote{}, model.CardPatch{Needs: new("")}, now)
}

// whileItNeedsYou drops the needs field from p, a chief's write on a's card,
// once a no longer needs you (an errand may have judged it earlier), clearing
// the chief's old needs instead, or while attn hasn't seen what a does.
func whileItNeedsYou(p model.CardPatch, a agent, was map[string]store.CardField) model.CardPatch {
	if p.Needs == nil || *p.Needs == "" || a.known.activity == model.ActivityNeedsYou {
		return p
	}
	p.Needs = nil
	if a.activity == model.ActivityUnknown && a.known == (doing{}) {
		return p // attn can't tell whether it does
	}
	if f, ok := was[model.FieldNeeds]; ok && f.By == model.AuthorChief && !emptyValue(f.Value) {
		p.Needs = new("")
	}
	return p
}

// cleanDecisions returns decisions cleaned, with blank ones left out.
func cleanDecisions(decisions []string) ([]string, error) {
	out := []string{}
	for _, d := range decisions {
		if d = textutil.Clean(d, maxDecisionRunes); d != "" {
			out = append(out, d)
		}
	}
	if len(out) > maxCardItems {
		return nil, refuse(ErrInvalid, "a card holds %d decisions at most, not %d", maxCardItems, len(out))
	}
	return out, nil
}

// cleanLinks returns links with labels cleaned, dropping empty ones. Each URL
// must be an absolute http or https URL, kept as given, so a link is never read
// as anything else.
func cleanLinks(links []model.Link) ([]model.Link, error) {
	out := []model.Link{}
	for _, l := range links {
		l.URL, l.Label = strings.TrimSpace(l.URL), textutil.Clean(l.Label, maxLinkLabelRunes)
		if l.URL == "" && l.Label == "" {
			continue
		}
		if !webURL(l.URL) {
			return nil, refuse(ErrInvalid, "a link is an http or https URL of %d bytes at most, not %q", maxURLBytes, textutil.Clean(l.URL, 80))
		}
		out = append(out, l)
	}
	if len(out) > maxCardItems {
		return nil, refuse(ErrInvalid, "a card holds %d links at most, not %d", maxCardItems, len(out))
	}
	return out, nil
}

// webURL reports whether s is an absolute http or https URL with a host and
// nothing a terminal or shell would read as more than text.
func webURL(s string) bool {
	if len(s) > maxURLBytes || textutil.Clean(s, 0) != s || strings.ContainsAny(s, " \t") {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// listValue returns a list as the store keeps it: a JSON array, empty for
// none.
func listValue[T any](items []T) string {
	b, err := json.Marshal(items)
	if err != nil {
		panic(fmt.Sprintf("encode a card's list: %v", err)) // strings and links always encode
	}
	return string(b)
}

// valueOf returns what field name holds as the store keeps it: f's value
// where written, else empty (an empty list for a list).
func valueOf(f store.CardField, written bool, name string) string {
	switch {
	case written:
		return f.Value
	case name == model.FieldDecisions || name == model.FieldLinks:
		return "[]"
	}
	return ""
}

// emptyValue reports whether a field's stored value holds nothing.
func emptyValue(v string) bool { return v == "" || v == "[]" }

// cardOf returns rec's card as clients see it: each field's value and author,
// marked changed when someone else wrote it after version since. An unset title
// is Claude's own.
func cardOf(rec store.Agent, fields []store.CardField, versions []store.CardVersion, since int64) (model.Card, error) {
	c := model.Card{
		Agent: rec.ID, Seen: rec.CardSeen, SeenAt: stamp(rec.SeenAt),
		Decisions: model.Field[[]string]{Value: []string{}}, Links: model.Field[[]model.Link]{Value: []model.Link{}},
		Versions: make([]model.CardVersion, 0, len(versions)),
	}
	for _, f := range fields {
		c.Version = max(c.Version, f.Version)
		w := model.Written{By: f.By, At: stamp(f.At), Version: f.Version, Changed: f.Version > since && f.By != model.AuthorYou}
		switch f.Name {
		case model.FieldDecisions:
			c.Decisions.Written = w
			if err := json.Unmarshal([]byte(f.Value), &c.Decisions.Value); err != nil {
				return model.Card{}, fmt.Errorf("read the decisions of %s: %w", rec.ID, err)
			}
		case model.FieldLinks:
			c.Links.Written = w
			if err := json.Unmarshal([]byte(f.Value), &c.Links.Value); err != nil {
				return model.Card{}, fmt.Errorf("read the links of %s: %w", rec.ID, err)
			}
		case model.FieldHealth:
			c.Health.Written = w
			if f.Value == "" {
				continue
			}
			if err := json.Unmarshal([]byte(f.Value), &c.Health.Value); err != nil {
				return model.Card{}, fmt.Errorf("read how %s is going: %w", rec.ID, err)
			}
		default:
			if t := c.TextField(f.Name); t != nil {
				*t = model.Field[string]{Value: f.Value, Written: w}
			}
		}
	}
	if c.Title.Value == "" {
		c.Title = model.Field[string]{Value: rec.Title, By: model.AuthorClaude}
	}
	for _, v := range versions {
		c.Versions = append(c.Versions, model.CardVersion{Version: v.Version, By: v.By, At: stamp(v.At), Fields: v.Fields})
	}
	return c, nil
}
