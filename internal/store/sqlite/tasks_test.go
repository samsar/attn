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

// The migration adds the tasks' tables to a database at the version before.
func TestMigrateToTasks(t *testing.T) {
	d := openTest(t, upTo(t, 26))
	putAgent(t, d.DB, agent("a-000000000001"))
	db, err := d.reopen(t, upTo(t, 27), t0)
	if err != nil {
		t.Fatal(err)
	}
	if tables := tableNames(t, db); !slices.Contains(tables, "tasks") || !slices.Contains(tables, "task_requests") {
		t.Fatalf("tables after the migration: %v", tables)
	}
	var open int
	if err := db.reader.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM tasks WHERE phase <> 'ended'`).Scan(&open); err != nil || open != 0 {
		t.Errorf("open tasks after the migration: %d, %v", open, err)
	}
}

// task is a queued task of request, at place n.
func task(id, request string, n int64) store.Task {
	return store.Task{
		ID: id, RequestID: request, Position: n, Title: "title of " + id, Goal: "goal", DoneWhen: "tests pass", Folder: "/p", Harness: "claude",
		Model: "opus", After: "t-before", Hash: "hash-" + id, RunID: "r-" + id, SessionID: "s-" + id, Phase: model.TaskQueued, CreatedAt: t0.Add(time.Duration(n) * time.Hour),
	}
}

func putTasks(t *testing.T, db *DB, requests []store.TaskRequest, tasks ...store.Task) {
	t.Helper()
	err := db.Write(t.Context(), func(tx store.Tx) error {
		for _, r := range requests {
			if err := tx.PutTaskRequest(r); err != nil {
				return err
			}
		}
		for _, k := range tasks {
			if err := tx.PutTask(k); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A task's row keeps what it was first written with, and takes only how far
// it came, how it ended and its agent, which a merge moves.
func TestTasks(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	putAgent(t, db, agent("a-000000000001"))
	putAgent(t, db, agent("a-000000000002"))
	asked := store.TaskRequest{ID: "q-1", Ref: "session#prompt", Text: "fix both", At: t0}
	first, second := task("t-1", "q-1", 1), task("t-2", "q-1", 2)
	first.Brief, first.Prompt = "the brief", "the whole message"
	putTasks(t, db, []store.TaskRequest{asked}, second, first)

	first.Brief, first.Prompt = "", ""
	if open, err := db.OpenTasks(ctx); err != nil || !reflect.DeepEqual(open, []store.Task{first, second}) {
		t.Errorf("open tasks %+v, %v", open, err)
	}
	if brief, prompt, err := db.TaskText(ctx, "t-1"); err != nil || brief != "the brief" || prompt != "the whole message" {
		t.Errorf("its text %q, %q, %v", brief, prompt, err)
	}
	if got, err := db.TaskOfRun(ctx, "r-t-2"); err != nil || !reflect.DeepEqual(got, second) {
		t.Errorf("the task of a run: %+v, %v", got, err)
	}
	if given, last, err := db.TaskCounts(ctx, t0.Add(2*time.Hour)); err != nil || given != 1 || last != 2 {
		t.Errorf("%d given, the last at %d, %v; want 1 and 2", given, last, err)
	}

	started := first
	started.Phase, started.AgentID, started.StartedAt = model.TaskStarted, "a-000000000001", t0.Add(time.Minute)
	changed := started
	changed.Title, changed.Prompt = "another title", "another message"
	asked.Text = "something else"
	putTasks(t, db, []store.TaskRequest{asked}, changed)
	if got, err := db.Task(ctx, "t-1"); err != nil || !reflect.DeepEqual(got, started) {
		t.Errorf("started: %+v, %v; want %+v", got, err, started)
	}
	if got, err := db.TaskRequest(ctx, "q-1"); err != nil || got.Text != "fix both" {
		t.Errorf("the request %+v, %v", got, err)
	}

	err := db.Write(ctx, func(tx store.Tx) error { return tx.MergeAgent("a-000000000001", "a-000000000002") })
	if err != nil {
		t.Fatal(err)
	}
	if of, err := db.TaskAgents(ctx); err != nil || !reflect.DeepEqual(of, map[string]string{"a-000000000002": "t-1"}) {
		t.Errorf("the tasks' agents %v, %v", of, err)
	}
	for _, read := range []error{
		func() error { _, err := db.Task(ctx, "t-9"); return err }(),
		func() error { _, err := db.TaskOfRun(ctx, "r-9"); return err }(),
		func() error { _, _, err := db.TaskText(ctx, "t-9"); return err }(),
		func() error { _, err := db.TaskRequest(ctx, "q-9"); return err }(),
	} {
		if !errors.Is(read, store.ErrNotFound) {
			t.Errorf("one that isn't there: %v", read)
		}
	}
}

// Every request with an open task is returned, however old, then the newest
// of the rest until there are as many as asked for.
func TestTaskRequests(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	given := []string{"1", "2", "3", "4", "5"}
	requests, tasks := make([]store.TaskRequest, 0, len(given)), make([]store.Task, 0, len(given)+1)
	for i, id := range given {
		requests = append(requests, store.TaskRequest{ID: "q-" + id, At: t0.Add(time.Duration(i) * time.Hour)})
		k := task("t-"+id, "q-"+id, int64(i+1))
		if id != "1" && id != "2" {
			k.Phase, k.Ended, k.EndedAt = model.TaskEnded, model.TaskDone, t0.Add(9*time.Hour)
		}
		tasks = append(tasks, k)
	}
	more := task("t-6", "q-5", 6)
	more.Phase, more.Ended, more.EndedAt = model.TaskEnded, model.TaskCanceled, t0.Add(9*time.Hour)
	putTasks(t, db, requests, append(tasks, more)...)

	for _, tt := range []struct {
		most int
		want []string
	}{
		{most: 1, want: []string{"q-2", "q-1"}},
		{most: 3, want: []string{"q-5", "q-2", "q-1"}},
		{most: 20, want: []string{"q-5", "q-4", "q-3", "q-2", "q-1"}},
	} {
		got, of, err := db.TaskRequests(t.Context(), tt.most)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, r := range got {
			ids = append(ids, r.ID)
			if len(of[r.ID]) == 0 {
				t.Errorf("no tasks of %s", r.ID)
			}
		}
		if !slices.Equal(ids, tt.want) || len(of) != len(tt.want) {
			t.Errorf("at most %d: %v of %d, want %v", tt.most, ids, len(of), tt.want)
		}
		if last := of["q-5"]; tt.most > 1 && (len(last) != 2 || last[0].ID != "t-5" || last[1].ID != "t-6") {
			t.Errorf("the tasks of the last request: %+v", last)
		}
	}
}
