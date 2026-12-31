package sqlite

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/migrations"
)

// The migration takes what ended before it as told, keeps every card with its
// index, and lets the chief set a status and an agent write its card.
func TestMigrateToHearing(t *testing.T) {
	d := openTest(t, upTo(t, 27))
	done := agent("a-000000000001")
	done.Intent = store.Intent{Kind: model.IntentDone, At: t0, By: store.SourceHook}
	putAgent(t, d.DB, done)
	if _, err := d.db.ExecContext(t.Context(), `
		INSERT INTO task_requests (id, at) VALUES ('q-1', 1);
		INSERT INTO tasks (id, request_id, position, title, done_when, folder, harness, brief, prompt, hash, run_id, session_id, phase, ended, created_at, ended_at) VALUES
			('t-1', 'q-1', 1, 'over', 'd', '/p', 'claude', 'b', 'p', 'h', 'r-1', 's-1', 'ended', 'failed', 1, 5),
			('t-2', 'q-1', 2, 'open', 'd', '/p', 'claude', 'b', 'p', 'h', 'r-2', 's-2', 'queued', '', 1, NULL);
		INSERT INTO card_fields (agent_id, field, value, author, at, version) VALUES ('a-000000000001', 'needs', 'a hand', 'chief', 1, 3);
		INSERT INTO card_versions (agent_id, version, author, at, fields) VALUES ('a-000000000001', 3, 'you', 1, '["needs"]');`); err != nil {
		t.Fatal(err)
	}
	db, err := d.reopen(t, migrations.FS, t0)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if got, err := db.Task(ctx, "t-1"); err != nil || got.Told != "failed" || !got.ToldAt.Equal(fromMS(5)) || got.Quiet {
		t.Errorf("one that ended before: %+v, %v", got, err)
	}
	if got, err := db.Task(ctx, "t-2"); err != nil || got.Told != "" || !got.ToldAt.IsZero() {
		t.Errorf("one that is open: %+v, %v", got, err)
	}
	if untold, err := db.UntoldTasks(ctx); err != nil || len(untold) != 0 {
		t.Errorf("to be told: %+v, %v", untold, err)
	}
	if fields, err := db.CardFields(ctx, "a-000000000001"); err != nil || len(fields) != 1 || fields[0].Value != "a hand" || fields[0].By != model.AuthorChief {
		t.Errorf("its card: %+v, %v", fields, err)
	}
	var indexes int
	if err := db.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'card_versions_at'`).Scan(&indexes); err != nil || indexes != 1 {
		t.Errorf("the index of its writes: %d, %v", indexes, err)
	}
	was, err := db.Agent(ctx, "a-000000000001")
	if err != nil || was.Intent.By != store.SourceHook {
		t.Fatalf("who set its status: %q, %v", was.Intent.By, err)
	}
	was.Intent.By = store.SourceChief
	err = db.Write(ctx, func(tx store.Tx) error {
		if err := tx.PutAgent(was); err != nil {
			return err
		}
		return tx.PutCardField(was.ID, store.CardField{Name: model.FieldStands, Value: "half way", By: model.AuthorAgent, At: t0, Version: 4})
	})
	if err != nil {
		t.Errorf("the chief's status and an agent's line: %v", err)
	}
}

// What the desk was told of a task is kept, and the tasks that ended untold are
// found, but for those the chief leaves alone.
func TestTold(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	ended := func(id string, n int64) store.Task {
		k := task(id, "q-1", n)
		k.Phase, k.Ended, k.EndedAt = model.TaskEnded, model.TaskCanceled, t0
		return k
	}
	told, untold, quiet := ended("t-1", 1), ended("t-2", 2), ended("t-3", 3)
	told.Told, told.ToldAt = "canceled", t0.Add(time.Minute)
	untold.Told, untold.ToldAt = "held", t0
	quiet.Quiet, told.YoursAt = true, t0.Add(time.Hour)
	putTasks(t, db, []store.TaskRequest{{ID: "q-1", At: t0}}, told, untold, quiet, task("t-4", "q-1", 4))
	if got, err := db.UntoldTasks(ctx); err != nil || !reflect.DeepEqual(got, []store.Task{untold}) {
		t.Errorf("ended untold: %+v, %v; want %+v", got, err, untold)
	}
	if got, err := db.Task(ctx, "t-1"); err != nil || !reflect.DeepEqual(got, told) {
		t.Errorf("told: %+v, %v; want %+v", got, err, told)
	}
}

// A wake is kept as it was typed, open until its turn is over.
func TestWakes(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	put := func(ws ...store.Wake) {
		t.Helper()
		err := db.Write(ctx, func(tx store.Tx) error {
			for _, w := range ws {
				if err := tx.PutWake(w); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	first := store.Wake{ID: "o-1", At: t0, Text: "attn: one", News: []store.WakeNews{{Task: "t-1", Kind: "turn"}}, Unread: true}
	second := store.Wake{ID: "o-2", At: t0.Add(time.Minute), Text: "attn: one", News: []store.WakeNews{{Task: "t-2", Kind: "done"}}}
	put(second, first)
	first.TakenAt = t0.Add(time.Second)
	put(first)
	if got, err := db.OpenWakes(ctx); err != nil || !reflect.DeepEqual(got, []store.Wake{first, second}) {
		t.Errorf("open: %+v, %v", got, err)
	}
	if got, err := db.WakeWith(ctx, "attn: one"); err != nil || got.ID != "o-2" || !reflect.DeepEqual(got.News, second.News) {
		t.Errorf("the newest of that text: %+v, %v", got, err)
	}
	if _, err := db.WakeWith(ctx, "attn: two"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a text attn never typed: %v", err)
	}
	first.OverAt = t0.Add(time.Minute)
	put(first)
	if got, err := db.OpenWakes(ctx); err != nil || len(got) != 1 || got[0].ID != "o-2" {
		t.Errorf("open once the first is over: %+v, %v", got, err)
	}
}

// The desk's last prompt is one, whichever run took it.
func TestDeskPrompt(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	if _, err := db.DeskPrompt(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("none taken: %v", err)
	}
	for _, p := range []store.DeskPrompt{{Run: "pid:1:1", At: t0}, {Run: "pid:2:2", At: t0.Add(time.Minute), Yours: t0}} {
		if err := db.Write(ctx, func(tx store.Tx) error { return tx.PutDeskPrompt(p) }); err != nil {
			t.Fatal(err)
		}
		if got, err := db.DeskPrompt(ctx); err != nil || got != p {
			t.Errorf("the last: %+v, %v; want %+v", got, err, p)
		}
	}
}

// Messages are read oldest first, each with why it didn't arrive.
func TestTaskMessages(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	putTasks(t, db, []store.TaskRequest{{ID: "q-1", At: t0}}, task("t-1", "q-1", 1), task("t-2", "q-1", 2))
	sent := []store.TaskMessage{
		{ID: "o-1", TaskID: "t-1", At: t0, Text: "go on", Hash: "h-1"},
		{ID: "o-2", TaskID: "t-1", At: t0.Add(time.Minute), Text: "and on"},
		{ID: "o-3", TaskID: "t-2", At: t0, Text: "another's"},
	}
	err := db.Write(ctx, func(tx store.Tx) error {
		for _, m := range slices.Backward(sent) {
			if err := tx.PutTaskMessage(m); err != nil {
				return err
			}
		}
		return tx.FailTaskMessage("o-2", "a terminal shows it")
	})
	if err != nil {
		t.Fatal(err)
	}
	sent[1].Failed = "a terminal shows it"
	for since, want := range map[time.Time]int{{}: 2, t0: 1, t0.Add(time.Minute): 0} {
		if n, err := db.MessagesSince(ctx, "t-1", since); err != nil || n != want {
			t.Errorf("%d since %v, %v; want %d", n, since, err, want)
		}
	}
	if err := db.Write(ctx, func(tx store.Tx) error {
		return tx.PutWake(store.Wake{ID: "o-4", At: t0, Text: "attn: x", Hash: "h-4"})
	}); err != nil {
		t.Fatal(err)
	}
	for hash, want := range map[string]bool{"h-1": true, "h-4": true, "h-5": false} {
		if typed, err := db.AttnTyped(ctx, hash); err != nil || typed != want {
			t.Errorf("%s: attn typed it %v, %v; want %v", hash, typed, err, want)
		}
	}
	if got, err := db.TaskMessages(ctx, "t-1"); err != nil || !reflect.DeepEqual(got, sent[:2]) {
		t.Errorf("messages %+v, %v", got, err)
	}
}

// The lines the chief has for you are open until you see them, and those you answered
// until the desk was told.
func TestChiefSays(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	if n, err := db.LastSay(ctx); err != nil || n != 0 {
		t.Errorf("none said: %d, %v", n, err)
	}
	put := func(cs ...store.ChiefSay) {
		t.Helper()
		err := db.Write(ctx, func(tx store.Tx) error {
			for _, c := range cs {
				if err := tx.PutChiefSay(c); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	open := func(want ...store.ChiefSay) {
		t.Helper()
		if got, err := db.OpenSays(ctx); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("open: %+v, %v; want %+v", got, err, want)
		}
	}
	first := store.ChiefSay{ID: 1, At: t0, Text: "first"}
	second := store.ChiefSay{ID: 2, At: t0.Add(time.Hour), Text: "second", Task: "t-1", Why: "it ships today", Choices: []string{"This", "That"}, Suggest: 2}
	put(first, second)
	open(first, second)
	if n, err := db.LastSay(ctx); err != nil || n != 2 {
		t.Errorf("the last: %d, %v", n, err)
	}
	if n, err := db.SaysSince(ctx, t0.Add(time.Minute)); err != nil || n != 1 {
		t.Errorf("%d since the first, %v", n, err)
	}
	first.SeenAt = t0.Add(2 * time.Hour)
	second.SeenAt, second.Answer, second.AnsweredAt = first.SeenAt, "That", first.SeenAt
	put(first, second)
	open(second)
	second.HeardAt = t0.Add(3 * time.Hour)
	put(second)
	open()
	if got, err := db.Say(ctx, 2); err != nil || !reflect.DeepEqual(got, second) {
		t.Errorf("the second: %+v, %v", got, err)
	}
	if _, err := db.Say(ctx, 3); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("one that isn't: %v", err)
	}
}
