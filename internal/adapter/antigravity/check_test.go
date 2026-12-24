package antigravity

import (
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Check tells what attn can read of agy's home from what it can't, and says what
// differs without naming a conversation.
func TestCheckHome(t *testing.T) {
	turnOver := func(w *world) written { return at(w.now, 2, stepReply, statusDone) }
	for _, tt := range []struct {
		name  string
		setUp func(w *world)
		want  Check
	}{
		{"as agy has just made it", func(*world) {}, Check{None: true}},
		{"no folder of agy's", func(w *world) {
			w.dropDB(summaries)
			if err := os.RemoveAll(w.path()); err != nil {
				w.t.Fatal(err)
			}
		}, Check{None: true}},
		{"all of a kind attn knows", func(w *world) {
			w.steps(convA, turnOver(w))
			w.steps(convB, at(w.now, 2, stepTool, statusWaiting))
		}, Check{Newest: 2}},
		{"one that has no step yet", func(w *world) { w.steps(convA) }, Check{Newest: 1}},
		{"a newer version of one", func(w *world) {
			w.steps(convA, turnOver(w))
			w.steps(convB, turnOver(w))
			w.exec(stepsName(convB), "PRAGMA user_version = 2")
		}, Check{Newest: 2, Unknown: 1, Why: "version 2 of steps, where attn knows 1"}},
		{"a status attn doesn't know", func(w *world) { w.steps(convA, at(w.now, 2, stepReply, 99)) },
			Check{Newest: 1, Unknown: 1, Why: "a step with status 99"}},
		{"a step that doesn't say when", func(w *world) {
			w.steps(convA, written{idx: 1, kind: stepReply, status: statusDone, raw: []byte{8, 15}})
		},
			Check{Newest: 1, Unknown: 1, Why: "a step with no time in it"}},
		{"no database at all", func(w *world) { w.write(w.path(stepsName(convA)), "some other file, long enough to be read") },
			Check{Newest: 1, Unknown: 1, Why: "read it: file is not a database (26)"}},
		{"a list of another version", func(w *world) {
			w.steps(convA, turnOver(w))
			w.exec(summaries, "PRAGMA user_version = 4")
		}, Check{Newest: 1, List: "version 4 of conversation_summaries, where attn knows 3"}},
		{"a list without a column", func(w *world) { w.exec(summaries, "ALTER TABLE conversation_summaries RENAME COLUMN status TO state") },
			Check{None: true, List: "conversation_summaries has no status"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				tt.setUp(w)
				before := listing(t, w.home)
				got, err := CheckHome(t.Context(), w.home)
				tt.want.Dir = filepath.Join(w.home, stateDir)
				if err != nil || got != tt.want {
					t.Errorf("%+v, %v; want %+v", got, err, tt.want)
				}
				if after := listing(t, w.home); !maps.Equal(after, before) {
					t.Errorf("left %v, was %v", after, before)
				}
			})
		})
	}
}

// Of many conversations the last written to are read, and no other.
func TestCheckHomeReadsTheNewest(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		for i, id := range []string{"0", "1", "2", "3", "4", "5", "6"} {
			w.steps(id, at(w.now, 1, stepReply, 99-i))
			w.closeDB(id)
			written := time.Unix(1_700_000_000+int64(i), 0)
			if err := os.Chtimes(w.path(stepsName(id)), written, written); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := CheckHome(t.Context(), w.home); err != nil || got.Newest != newestRead || got.Unknown != newestRead || got.Why != "a step with status 93" {
			t.Errorf("%+v, %v", got, err)
		}
	})
}
