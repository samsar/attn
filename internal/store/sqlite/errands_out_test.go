package sqlite

import (
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// Migration 26 drops the errands, the looks and memory's summaries, and
// empties what an errand wrote on a card that goes stale: where it stands,
// the next step, what it needs, and the health line. Goals and decisions
// stay, as does what you or the desk wrote, every note, an open proposal
// and the desks.
func TestMigrateErrandsOut(t *testing.T) {
	d := openTest(t, upTo(t, 25))
	ctx := t.Context()
	if _, err := d.db.ExecContext(ctx, `
		INSERT INTO agents (id, host, created_at, kind, cwd, title, title_source, session_id, intent, waiting_on, note, intent_at,
			seen_through, attention_seq, card_seen) VALUES
			('a-errand', 'local', 0, 'interactive', '/p', 't', 'ai_title', 's-1', 'active', '', '', 0, 9, 9, 3),
			('a-desk', 'local', 0, 'interactive', '/p', 't', 'ai_title', 's-2', 'active', '', '', 0, 9, 9, 2),
			('a-yours', 'local', 0, 'interactive', '/p', 't', 'ai_title', 's-3', 'active', '', '', 0, 9, 9, 4),
			('a-chief', 'local', 0, 'interactive', '/h/chief', 't', 'ai_title', 's-4', 'active', '', '', 0, 0, 0, 0);
		INSERT INTO errands (id, agent_id, why, card_version, through, model, state, wrote, verdict, started_at) VALUES
			('e-1', 'a-errand', 'turn', 0, 5, 'sonnet', 'done', '["goal","stands","next_step","needs","decisions"]', '', 100),
			('e-2', 'a-errand', 'tripwire', 1, 7, 'sonnet', 'done', '["health"]', 'stuck', 200),
			('e-3', 'a-chief', 'due', 0, 0, 'haiku', 'running', '[]', '', 300);
		INSERT INTO looks VALUES (1, 100, 50);

		INSERT INTO card_fields VALUES
			('a-errand', 'goal', 'ship the parser', 'chief', 100, 1),
			('a-errand', 'stands', 'tests fail', 'chief', 100, 1),
			('a-errand', 'next_step', 'fix the lexer', 'chief', 100, 1),
			('a-errand', 'needs', 'an answer', 'chief', 100, 1),
			('a-errand', 'decisions', '["no regexps"]', 'chief', 100, 1),
			('a-errand', 'health', '{"verdict":"stuck","why":"looping"}', 'chief', 200, 3),
			('a-desk', 'stands', 'waits on review', 'chief', 100, 1),
			('a-desk', 'needs', 'from an errand after', 'chief', 200, 2),
			('a-yours', 'title', 'mine', 'you', 100, 1),
			('a-yours', 'stands', 'my words', 'you', 100, 1),
			('a-yours', 'next_step', 'its event is gone', 'chief', 50, 2),
			('a-yours', 'health', '{}', 'chief', 200, 4),
			('a-yours', 'needs', 'mine too', 'you', 200, 4);
		INSERT INTO card_versions VALUES
			('a-errand', 1, 'chief', 100, '["goal","stands","next_step","needs","decisions"]'),
			('a-errand', 2, 'chief', 150, '["health"]'),
			('a-errand', 3, 'chief', 200, '["health"]'),
			('a-desk', 1, 'chief', 100, '["stands"]'),
			('a-desk', 2, 'chief', 200, '["needs"]'),
			('a-yours', 1, 'you', 100, '["title","stands"]'),
			('a-yours', 4, 'you', 200, '["needs","health"]');
		INSERT INTO events (at, source, type, v, agent_id, session_id, payload) VALUES
			(100, 'chief', 'card', 1, 'a-errand', 's-1', '{"version":1,"fields":["goal","stands"],"errand":"e-1"}'),
			(200, 'chief', 'card', 1, 'a-errand', 's-1', '{"version":3,"fields":["health"],"errand":"e-2"}'),
			(100, 'chief', 'card', 1, 'a-desk', 's-2', '{"version":1,"fields":["stands"],"desk":true}'),
			(200, 'chief', 'card', 1, 'a-desk', 's-2', '{"version":2,"fields":["needs"],"errand":"e-9"}'),
			(100, 'you', 'card', 1, 'a-yours', 's-3', '{"version":1,"fields":["title","stands"]}'),
			(150, 'poll', 'activity', 1, 'a-yours', 's-3', '{}');

		INSERT INTO memory_notes (scope, pos, at, text, source, ref, forgotten_at) VALUES
			('you', 0, 100, 'prefers squash merges', 'chief', 's-4#r1', NULL),
			('you', 1, 200, '', 'you', '', 250),
			('you', 2, 300, 'open: the sync PR', 'handoff', 's-4#r9', NULL),
			('project:/p', 0, 300, 'tests need docker', 'handoff', 's-4#r9', NULL);
		INSERT INTO memory_nodes (scope, level, idx, text, made_at, model, stale, due_at) VALUES
			('you', 1, 0, 'merges by squash', 400, 'haiku', 0, 200);
		INSERT INTO chief_desks (run_id, agent_id, began_at, began_why, wake_through, handed_at, handed_id, handoff, handoff_why, ended_at) VALUES
			('r-1', 'a-old', 100, 'first', 0, 200, 'r9', 'done', '', 300),
			('r-2', 'a-chief', 300, 'daily', 3, NULL, '', '', '', NULL);
		INSERT INTO proposals (id, agent_id, kind, target, payload, hash, why, by, against, state, made_at, expires_at) VALUES
			('p-1', 'a-desk', 'field', 'goal', '{"text":"land it"}', 'h', 'it said so', 'chief', 'x', 'open', 100, 900);`); err != nil {
		t.Fatal(err)
	}
	db, err := d.reopen(t, upTo(t, 26), t0)
	if err != nil {
		t.Fatal(err)
	}

	tables := tableNames(t, db)
	for _, gone := range []string{"errands", "looks", "memory_nodes"} {
		if slices.Contains(tables, gone) {
			t.Errorf("%s is still there", gone)
		}
	}
	for id, want := range map[string]struct {
		fields   map[string]string
		version  int64
		seen     int64
		versions []int64
	}{
		"a-errand": {map[string]string{"goal": "ship the parser", "stands": "", "next_step": "", "needs": "", "decisions": `["no regexps"]`}, 1, 1, []int64{1}},
		"a-desk":   {map[string]string{"stands": "waits on review", "needs": ""}, 2, 2, []int64{2, 1}},
		"a-yours":  {map[string]string{"title": "mine", "stands": "my words", "next_step": "", "needs": "mine too"}, 4, 4, []int64{4, 1}},
	} {
		fields, err := db.CardFields(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, f := range fields {
			got[f.Name] = f.Value
		}
		if !reflect.DeepEqual(got, want.fields) {
			t.Errorf("%s's card %v, want %v", id, got, want.fields)
		}
		if a, err := db.Agent(ctx, id); err != nil || a.Card.Version != want.version || a.CardSeen != want.seen {
			t.Errorf("%s at version %d, seen %d (%v), want %d and %d", id, a.Card.Version, a.CardSeen, err, want.version, want.seen)
		}
		versions, err := db.CardVersions(ctx, id, 10)
		if err != nil {
			t.Fatal(err)
		}
		var kept []int64
		for _, v := range versions {
			kept = append(kept, v.Version)
			if slices.Contains(v.Fields, "health") {
				t.Errorf("%s's version %d still names health: %v", id, v.Version, v.Fields)
			}
		}
		if !slices.Equal(kept, want.versions) {
			t.Errorf("%s's versions %v, want %v", id, kept, want.versions)
		}
	}
	// The next write takes the version a health line alone had.
	putFields(t, db, "a-errand", yours(model.FieldStands, "passing", 2))
	if err := db.Write(ctx, func(tx store.Tx) error {
		return tx.PutCardVersion(store.CardVersion{AgentID: "a-errand", Version: 2, By: model.AuthorYou, At: t0, Fields: []string{model.FieldStands}})
	}); err != nil {
		t.Errorf("the card's next write: %v", err)
	}

	notes, err := db.Notes(ctx, "", 0, 10)
	if err != nil || len(notes) != 4 || notes[1].Source != "handoff" || notes[1].Text != "open: the sync PR" || !notes[2].Forgotten {
		t.Errorf("the notes: %+v, %v; want all 4, a handoff's among them", notes, err)
	}
	if found, err := db.Recall(ctx, memory.Match("squash"), "", 0, 10); err != nil || len(found) != 1 {
		t.Errorf("recall: %+v, %v", found, err)
	}
	desks, err := db.ChiefDesks(ctx)
	if want := []store.ChiefDesk{
		{Run: "r-2", Agent: "a-chief", BeganAt: fromMS(300), WakeThrough: 3},
		{Run: "r-1", Agent: "a-old", BeganAt: fromMS(100), EndedAt: fromMS(300)},
	}; err != nil || !reflect.DeepEqual(desks, want) {
		t.Errorf("the desks: %+v, %v; want %+v", desks, err, want)
	}
	if open, err := db.ProposalList(ctx, model.ProposalsOpen, "", "", 10); err != nil || len(open) != 1 || open[0].ID != "p-1" || open[0].State != model.ProposalOpen {
		t.Errorf("the open proposal: %+v, %v", open, err)
	}
	var events int
	if err := db.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM events`).Scan(&events); err != nil || events != 6 {
		t.Errorf("%d events, %v; want the 6", events, err)
	}
	if backups, err := filepath.Glob(filepath.Join(d.dir, "backups", "attn-*-before-v26.db")); err != nil || len(backups) != 1 {
		t.Errorf("backups %v, %v; want one copy before v26", backups, err)
	}
}
