package claude

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// Claude Code's implementation of the harness interfaces (internal/harness),
// each built from what the adapter already reads of Claude.

// ID is Claude Code's id in the node contract (model.HarnessClaude).
const ID = model.HarnessClaude

var (
	_ harness.Harness     = (*Adapter)(nil)
	_ harness.Hooked      = (*Adapter)(nil)
	_ harness.Transcripts = (*Adapter)(nil)
	_ harness.Finds       = (*Adapter)(nil)
	_ harness.Ending      = (*Adapter)(nil)
	_ harness.Arguments   = (*Adapter)(nil)
	_ harness.Metered     = (*Adapter)(nil)
	_ harness.Refreshes   = (*Adapter)(nil)
	_ harness.Homed       = (*Adapter)(nil)
	_ harness.Versioned   = (*Adapter)(nil)
	_ harness.Restarts    = (*Adapter)(nil)
	_ harness.Moves       = (*Adapter)(nil)
	_ harness.Replies     = (*Adapter)(nil)
	_ harness.Deletes     = (*Adapter)(nil)
	_ harness.Searched    = (*Adapter)(nil)
)

func (*Adapter) ID() string { return ID }

func (*Adapter) Name() string { return "Claude Code" }

// Launch returns the poll's claude with spec's arguments, or for a resume
// or fresh begin the arguments that do it plus those of spec's that carry
// over (ResumeArgs), in spec's environment via LaunchEnv. Claude accepts
// any id to begin under, so a Begin is never refused. A first message goes
// last, after --, so that none is read as an option; a resume, whose
// conversation has it, gets none.
func (a *Adapter) Launch(spec node.RunSpec) (harness.Command, error) {
	path, err := a.ClaudePath()
	if err != nil {
		return harness.Command{}, fmt.Errorf("%w: %w", node.ErrCantStart, err)
	}
	args := spec.Args
	switch {
	case spec.Resume != "":
		args = Resume(spec.Resume, ResumeArgs(spec.Args))
	case spec.Begin != "":
		args = Begin(spec.Begin, ResumeArgs(spec.Args))
	}
	argv := append([]string{path}, args...)
	if spec.Prompt != "" && spec.Resume == "" {
		argv = append(argv, "--", spec.Prompt)
	}
	return harness.Command{Argv: argv, Env: LaunchEnv(spec.Env)}, nil
}

// Matches reports whether argv runs Claude: an executable named claude
// (the native install's, and npm's once Claude has overwritten its
// arguments with its title), or a JavaScript runtime running a script of
// that name (npm's before then).
func (*Adapter) Matches(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	if name := filepath.Base(argv[0]); !jsRuntimes[name] {
		return name == "claude"
	}
	i := slices.IndexFunc(argv[1:], func(a string) bool { return !isOption(a) })
	return i >= 0 && filepath.Base(argv[1+i]) == "claude"
}

func (*Adapter) Interpret(e model.HookEvent) harness.Signal { return InterpretHook(e) }

// Rules are Claude's: hooks run from the session's process or a shell of
// it, the registry says waiting whenever a dialog is up, and a session
// leaves the list before its SessionEnd hooks run.
func (*Adapter) Rules() harness.Rules {
	return harness.Rules{ByProcess: true, RecordsWaits: true, ExitsAfter: true}
}

// HooksInstalled reports whether Claude's settings run attn's hooks without
// turning hooks off, rereading the file only when it changed.
func (a *Adapter) HooksInstalled() bool {
	if a.cfg.Settings == "" {
		return false
	}
	a.filesMu.Lock()
	defer a.filesMu.Unlock()
	info, err := os.Stat(a.cfg.Settings)
	if err == nil && sameFile(a.settingsSeen, info) {
		return a.installed
	}
	var hooks bool
	if err == nil {
		hooks = a.settingsRunHooks()
	} else if !errors.Is(err, fs.ErrNotExist) {
		a.cfg.Log.Debug("can't read Claude's settings", ErrAttr(err))
	}
	a.settingsSeen, a.installed = info, hooks
	return hooks
}

// settingsRunHooks reads Claude's settings for whether they run attn's
// hooks without turning hooks off. Callers hold filesMu.
func (a *Adapter) settingsRunHooks() bool {
	b, err := os.ReadFile(a.cfg.Settings)
	if err != nil {
		a.cfg.Log.Debug("can't read Claude's settings", ErrAttr(err))
		return false
	}
	r, err := InspectSettings(b)
	if err != nil {
		a.cfg.Log.Debug("can't read Claude's settings", ErrAttr(err))
		return false
	}
	return len(r.Events) > 0 && !r.Disabled
}

// Read, Running, KeepWork and Work delegate to the TranscriptReader.
func (a *Adapter) Read(ctx context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	return a.reader.Read(ctx, q)
}

func (a *Adapter) Search(ctx context.Context, q node.SearchQuery) (model.Matches, error) {
	return a.reader.Search(ctx, q)
}

func (a *Adapter) Running(q node.WorkQuery) (model.WorkCounts, []string) { return a.reader.Running(q) }

func (a *Adapter) KeepWork(n int) { a.reader.KeepWork(n) }

func (a *Adapter) Work(ctx context.Context, q node.WorkQuery) (model.Work, error) {
	return a.reader.Work(ctx, q)
}

func (a *Adapter) Facts(ctx context.Context, q node.FactsQuery) (model.Facts, error) {
	return a.reader.Facts(ctx, q)
}

// End is SIGTERM, which Claude treats like its terminal closing (restoring
// terminal modes, saving the conversation) without losing the terminal as
// a hangup would. The wait assumes the default SessionEnd budget, as attn
// reads nothing from the environment of a Claude it didn't start.
func (*Adapter) End() (syscall.Signal, time.Duration) {
	return syscall.SIGTERM, model.HarnessWordsOf(ID).ExitWait(nil)
}

// Carried returns the Claude arguments in argv a resume carries over.
func (*Adapter) Carried(argv []string) []string { return ResumeArgs(CommandArgs(argv)) }

// CarriedArgs applies the resume rule to the arguments the harness is
// started with, without a process command line to strip.
func (*Adapter) CarriedArgs(argv []string) []string { return ResumeArgs(argv) }

// Inherited returns, for a Claude started by another session's command
// (CLAUDECODE set), the env variables tying it to that session
// (SessionVar), which a Claude attn starts never gets; for any other, none.
func (*Adapter) Inherited(env []string) []string {
	if !nested(env) {
		return nil
	}
	var names []string
	for _, kv := range env {
		if name, _, _ := strings.Cut(kv, "="); SessionVar(name) {
			names = append(names, name)
		}
	}
	return names
}

// Refuses refuses nothing: a resume drops what can't go with it
// (ResumeArgs), and anything else Claude itself refuses in its pane.
func (*Adapter) Refuses([]string) string { return "" }

// Restarts, Moves and Replies mark what the node does with Claude's runs:
// it restarts a hosted one in its pane, moves one you started into its
// runtime, and types a reply at its prompt, which Claude takes as a paste
// only while it shows.
func (*Adapter) Restarts() {}

func (*Adapter) Moves([]string) string { return "" }

func (*Adapter) Replies() {}

// UsageFile is Claude's global config, where it caches the account's
// usage.
func (a *Adapter) UsageFile() string { return a.cfg.UsageFile }

// ReadUsage reads Claude's cached usage (ReadUsageCache) when its global
// config changed since the last good read. A failed read, such as one
// mid-write, is retried at the next call.
func (a *Adapter) ReadUsage() (harness.Usage, bool, error) {
	a.filesMu.Lock()
	defer a.filesMu.Unlock()
	info, err := os.Stat(a.cfg.UsageFile)
	if err == nil && sameFile(a.usageSeen, info) {
		return harness.Usage{}, false, nil
	}
	u, err := ReadUsageCache(a.cfg.UsageFile)
	if err != nil {
		a.usageSeen = nil
		a.cfg.Log.Debug("can't read Claude's usage cache", ErrAttr(err))
		return u, false, err
	}
	a.usageSeen = info
	return u, true, nil
}

func (*Adapter) RefetchesAfter() time.Duration { return refetchesAfter }

func (a *Adapter) ConfigDir() string { return a.cfg.ConfigDir }

func (a *Adapter) InstalledVersion(path string) string { return a.cachedInstalledVersion(path) }

// sameFile reports whether info matches seen: same size and modification
// time.
func sameFile(seen, info fs.FileInfo) bool {
	return seen != nil && seen.ModTime().Equal(info.ModTime()) && seen.Size() == info.Size()
}
