package sqlite

import (
	"testing"
	"time"

	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/migrations"
)

// Migration 30 lets a proposal be a lesson or a change to the chief's instructions,
// about no agent, and keeps those there are.
func TestMigrateToLessons(t *testing.T) {
	d := openTest(t, upTo(t, 29))
	if _, err := d.db.ExecContext(t.Context(), `
		INSERT INTO agents (id, host, created_at, kind, cwd, title, title_source, session_id, intent, waiting_on, note, intent_at,
			seen_through, attention_seq, card_seen) VALUES ('a-000000000001', 'local', 0, 'interactive', '/p', 't', 'ai_title', 's-1', 'active', '', '', 0, 0, 0, 0)`); err != nil {
		t.Fatal(err)
	}
	was := proposal("p-000000000001", "a-000000000001", t0)
	putProposals(t, d.DB, was)
	db, err := d.reopen(t, upTo(t, 30), t0)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := db.Proposal(t.Context(), was.ID); err != nil || got.Payload != was.Payload || got.State != model.ProposalOpen || got.AgentID != was.AgentID {
		t.Errorf("the one there was: %+v, %v", got, err)
	}
	putProposals(t, db, aLesson("p-000000000002", memory.You))
	if v, err := db.NewestInstructions(t.Context(), 2); err != nil || len(v) != 0 {
		t.Errorf("versions of the instructions: %+v, %v", v, err)
	}
}

func aLesson(id string, scope memory.Scope) store.Proposal {
	p := proposal(id, "", t0)
	p.Kind, p.Target, p.Against, p.Payload, p.CardVersion = model.ProposalLesson, "", string(scope), `{"text":"rebase first"}`, 0
	return p
}

// A lesson you answered stays when what ended is pruned, so that it isn't suggested
// again; a forget of its scope takes its words, and leaves one that waits on you.
func TestAnsweredLessons(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	no, old, waits, other := aLesson("p-000000000001", memory.You), aLesson("p-000000000002", memory.You), aLesson("p-000000000003", memory.You), aLesson("p-000000000004", memory.Project("/p"))
	end := func(p *store.Proposal, as model.ProposalState) { p.State, p.EndedAt = as, t0.Add(time.Minute) }
	end(&no, model.ProposalDeclined)
	end(&old, model.ProposalExpired)
	end(&other, model.ProposalDeclined)
	putProposals(t, db, no, old, waits, other)
	if err := db.Prune(ctx, t0.Add(365*24*time.Hour), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Proposal(ctx, old.ID); err == nil {
		t.Error("one nobody answered outlived its keep")
	}
	if as, at, err := db.Answered(ctx, no.Hash); err != nil || as != model.ProposalDeclined || !at.Equal(no.EndedAt) {
		t.Errorf("answered %q at %v, %v", as, at, err)
	}
	for _, hash := range []string{old.Hash, waits.Hash} {
		if as, _, err := db.Answered(ctx, hash); err != nil || as != "" {
			t.Errorf("one you never answered: %q, %v", as, err)
		}
	}
	if _, err := db.ForgetScope(ctx, memory.You); err != nil {
		t.Fatal(err)
	}
	for id, words := range map[string]bool{no.ID: false, waits.ID: true, other.ID: true} {
		if p, err := db.Proposal(ctx, id); err != nil || (p.Payload != "{}") != words || (p.Why != "") != words {
			t.Errorf("after the forget: %+v, %v; want its words %v", p, err, words)
		}
	}
	if as, _, err := db.Answered(ctx, no.Hash); err != nil || as != model.ProposalDeclined {
		t.Errorf("answered %q once forgotten, %v", as, err)
	}
}

// The instructions' versions are read newest first, and the tasks given under one
// counted once they ended.
func TestInstructionsVersions(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	at := t0.Add
	if err := db.Write(ctx, func(tx store.Tx) error {
		for i, by := range []model.Author{model.AuthorYou, model.AuthorChief, model.AuthorYou} {
			if err := tx.PutInstructions(store.InstructionsVersion{Version: int64(i + 1), At: at(time.Duration(i) * time.Hour), Text: "v", By: by}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if v, err := db.NewestInstructions(ctx, 2); err != nil || len(v) != 2 || v[0].Version != 3 || v[1].By != model.AuthorChief || !v[1].At.Equal(at(time.Hour)) {
		t.Errorf("the newest two: %+v, %v", v, err)
	}
	given := func(id string, n int64, given time.Duration, phase model.TaskPhase, ended model.TaskEnd, yours bool) store.Task {
		k := task(id, "q-1", n)
		k.CreatedAt, k.Phase, k.Ended = at(given), phase, ended
		if ended != "" {
			k.EndedAt = at(given + time.Minute)
		}
		if yours {
			k.YoursAt = at(given)
		}
		return k
	}
	putTasks(t, db, []store.TaskRequest{{ID: "q-1", Text: "do it", At: t0}},
		given("t-1", 1, time.Minute, model.TaskEnded, model.TaskDone, true),
		given("t-2", 2, 2*time.Minute, model.TaskEnded, model.TaskDropped, false),
		given("t-3", 3, 3*time.Minute, model.TaskEnded, model.TaskFailed, false),
		given("t-4", 4, 4*time.Minute, model.TaskQueued, "", false),
		given("t-5", 5, time.Hour, model.TaskEnded, model.TaskDone, false))
	for _, tt := range []struct {
		from, to time.Time
		want     store.TaskTally
	}{
		{t0, at(time.Hour), store.TaskTally{Ended: 2, Needed: 1, Dropped: 1}},
		{at(time.Hour), time.Time{}, store.TaskTally{Ended: 1}},
		{at(2 * time.Hour), time.Time{}, store.TaskTally{}},
	} {
		if n, err := db.TasksUnder(ctx, tt.from, tt.to); err != nil || n != tt.want {
			t.Errorf("from %v to %v: %+v, %v; want %+v", tt.from, tt.to, n, err, tt.want)
		}
	}
}
