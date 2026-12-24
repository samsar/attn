// Package adaptertest is a harness of no one's beside those attn knows, for
// tests of what every harness supplies: whatever takes it needs nothing of
// Claude's or OpenCode's.
package adaptertest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/hookfile"
	"github.com/samsar/attn/internal/model"
)

// The third harness: its id, its executable's name, and the variable naming
// its home, ~/.third where that is unset.
const (
	ID      = "third"
	Command = "third-cli"
	HomeEnv = "THIRD_HOME"
)

// Approve is what you do before it runs the hooks in its hooks.json, and
// Approved the file beside that which says you did.
const (
	Approve  = "run third-cli and approve attn's hooks"
	Approved = "approved"
)

// ErrTooOld is what the third harness's installer says of an executable that
// reads "old".
var ErrTooOld = errors.New("third 1.0 runs no hooks: update it to 1.1")

// Add has attn know the third harness until t ends: config.yaml turns it on,
// its hooks are lines in hooks.json in its home, a file it shares with
// anyone's, and wait for you to approve them, and it has one sign-in.
func Add(t *testing.T) harness.Kind {
	t.Helper()
	known, kinds, words := config.Known, adapter.Kinds, model.Harnesses
	t.Cleanup(func() { config.Known, adapter.Kinds, model.Harnesses = known, kinds, words })
	model.Harnesses = append(slices.Clip(words), model.HarnessWords{ID: ID, Word: ID, Command: Command, Facts: Facts})
	k := harness.Kind{ID: ID, Hooks: hooksFile{}, SignIn: signIn, Env: harness.Env{
		Places:  []string{HomeEnv},
		Session: func(name string) bool { return name == "THIRD_THREAD_ID" },
		Adds:    addKeyring,
	}}
	config.Known = append(slices.Clip(known), config.Harness{ID: ID, Command: Command, BinEnv: "ATTN_THIRD_BIN", HomeEnv: HomeEnv, Home: ".third", Example: "~/bin/third-cli"})
	adapter.Kinds = append(slices.Clip(kinds), k)
	return k
}

// HoldHooks has attn put no hooks in the third harness, which Add added, for
// what it goes by instead.
func HoldHooks(goesBy string) { model.Harnesses[len(model.Harnesses)-1].Facts.HooksHeld = goesBy }

// Hooks are attn's hooks in it, running attn.
func Hooks(attn string) []hookfile.Hook {
	return []hookfile.Hook{{Event: "TurnStarted", Command: attn + " hook third TurnStarted", Timeout: 5}, {Event: "TurnEnded", Command: attn + " hook third TurnEnded", Timeout: 5}}
}

func isHook(command string) bool { return strings.Contains(command, "attn hook third ") }

type hooksFile struct{}

func (hooksFile) In(p harness.Place) string {
	dir := p.Getenv(HomeEnv)
	if dir == "" {
		dir = filepath.Join(p.UserHome, ".third")
	}
	return filepath.Join(dir, "hooks.json")
}

func (hooksFile) Path(in string) string { return in }

func (hooksFile) Put(s harness.Site) (harness.Edit, error) {
	if b, err := os.ReadFile(s.Bin); err == nil && string(b) == "old" {
		return harness.Edit{}, ErrTooOld
	}
	e, err := hookfile.Put(s, Hooks(s.Attn), isHook)
	if err != nil {
		return e, fmt.Errorf("%s: %w", s.In, err)
	}
	if e.Changed {
		e.Did, e.Next = "installed hooks in "+s.In, "Approve them in third: "+Approve+"."
	}
	return e, nil
}

func (hooksFile) Take(s harness.Site) (harness.Edit, error) {
	e, err := hookfile.Take(s, Hooks(s.Attn), isHook)
	if err != nil {
		return e, fmt.Errorf("%s: %w", s.In, err)
	}
	if e.Changed {
		e.Did = "removed attn's hooks from " + s.In
	}
	return e, nil
}

func (hooksFile) Stand(s harness.Site) harness.Stand {
	doc, err := os.ReadFile(s.In)
	if err != nil || !hookfile.Runs(doc, Hooks(s.Attn)) {
		return harness.Stand{}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(s.In), Approved)); err != nil {
		return harness.Stand{In: true, Waiting: Approve}
	}
	return harness.Stand{In: true}
}
