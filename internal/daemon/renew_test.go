package daemon

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/store/sqlite"
)

// replaceFile puts a new file at path in one step, as an upgrade does.
func replaceFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path+".new", []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
}

// The daemon ends for a new build at its path once that says it can serve the
// home and nothing is under way; one that can't is left alone, and said, until
// another takes its place.
func TestRenewerWaits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "attn")
	replaceFile(t, path, "old")
	started, err := executable.At(path)
	if err != nil {
		t.Fatal(err)
	}
	// A daemon that runs keeps its file, so no later one gets its inode.
	running, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer running.Close()
	var (
		busy   atomic.Bool
		mu     sync.Mutex
		said   []string
		checks atomic.Int32
	)
	busy.Store(true)
	r := renewer{
		started: started, every: 5 * time.Millisecond, log: slog.New(slog.DiscardHandler), busy: busy.Load,
		check: func(_ context.Context, path string) error {
			checks.Add(1)
			if b, err := os.ReadFile(path); err != nil || string(b) == "bad" {
				return errors.New("attn.db is newer")
			}
			return nil
		},
		say: func(why string) {
			mu.Lock()
			defer mu.Unlock()
			said = append(said, why)
		},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	ended := make(chan bool, 1)
	go func() { ended <- r.wait(ctx) }()
	still := func(why string) {
		t.Helper()
		select {
		case <-ended:
			t.Fatalf("it ended %s", why)
		case <-time.After(60 * time.Millisecond):
		}
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		for !ok() {
			if ctx.Err() != nil {
				t.Fatalf("never: %s", what)
			}
			time.Sleep(time.Millisecond)
		}
	}
	still("with its own file there")
	replaceFile(t, path, "bad")
	until("the refusal said", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Equal(said, []string{"attn.db is newer"})
	})
	still("for a build that can't serve the home")
	if n := checks.Load(); n != 1 {
		t.Errorf("asked the same build %d times", n)
	}
	replaceFile(t, path, "good")
	until("the good build asked", func() bool { return checks.Load() == 2 })
	still("with something under way")
	busy.Store(false)
	if !<-ended {
		t.Fatal("it didn't end for the good build")
	}
	if !slices.Equal(said, []string{"attn.db is newer", ""}) {
		t.Errorf("said %q", said)
	}
}

func TestCheck(t *testing.T) {
	knows, err := sqlite.Schema()
	if err != nil {
		t.Fatal(err)
	}
	if err := Check(knows); err != nil {
		t.Error(err)
	}
	if err := Check(knows + 1); err == nil {
		t.Error("a newer attn.db is no trouble")
	}
}

// What a new build says of itself, or that it doesn't run, is why it isn't run.
func TestCheckBuild(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "attn")
	for _, tt := range []struct{ script, want string }{
		{"#!/bin/sh\n[ \"$1 $2 $3 $4\" = 'daemon check --schema 7' ] && [ \"$ATTN_HOME\" = '" + dir + "' ]\n", ""},
		{"#!/bin/sh\necho 'attn: attn.db is from a newer attn' >&2\nexit 1\n", "attn.db is from a newer attn"},
		{"not a program", "it doesn't run"},
	} {
		replaceFile(t, path, tt.script)
		err := checkBuild(7, dir)(t.Context(), path)
		if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.HasPrefix(err.Error(), tt.want)) {
			t.Errorf("%q: %v, want %q", tt.script, err, tt.want)
		}
	}
}
