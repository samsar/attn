package codex

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/hookfile"
)

// homeEnv names Codex's home, ~/.codex where it is unset.
const homeEnv = "CODEX_HOME"

// sessionEnv are the variables Codex sets for what a session runs.
var sessionEnv = []string{
	"CODEX_THREAD_ID", "CODEX_SESSION_ID", "CODEX_TOOL_CALL_ID", "CODEX_PERMISSION_PROFILE",
	"CODEX_SANDBOX", "CODEX_SANDBOX_NETWORK_DISABLED", "CODEX_CI", "CODEX_VERSION",
}

// Kind is Codex as attn knows it whether or not one runs.
var Kind = harness.Kind{
	ID:    ID,
	Env:   harness.Env{Places: []string{homeEnv}, Session: func(name string) bool { return slices.Contains(sessionEnv, name) }},
	Hooks: hooksFile{},
	// A host has no browser for Codex to open, nor a way back to it from yours.
	SignIn: harness.SignIn{Args: []string{"login", "--device-auth"}, Check: AuthOf, Cant: NoHome},
	Shares: Shares,
}

// How long Codex waits for one of attn's hooks, in seconds, though attn's
// gives up by itself within half a second. It allows closeTimeout at most as
// a session or a turn is cut short.
const (
	hookTimeout  = 5
	closeTimeout = 3
)

// Hooks are attn's hooks in Codex, running the attn at path. Codex starts a
// login shell for each, so those of every call and model request don't hold
// it up, and a call's beginning is heard for a question alone.
func Hooks(attn string) []hookfile.Hook {
	hooks := []hookfile.Hook{
		{Event: HookSessionStart, Timeout: hookTimeout},
		{Event: HookSessionEnd, Timeout: closeTimeout},
		{Event: HookUserPromptSubmit, Timeout: hookTimeout},
		{Event: HookPreToolUse, Matcher: toolQuestion, Timeout: hookTimeout},
		{Event: HookPermissionRequest, Timeout: hookTimeout},
		{Event: HookPostToolUse, Async: true, Timeout: hookTimeout},
		{Event: HookPreCompact, Timeout: hookTimeout},
		{Event: HookPostCompact, Timeout: hookTimeout},
		{Event: HookSubagentStop, Timeout: hookTimeout},
		{Event: HookStop, Timeout: hookTimeout},
		{Event: HookInterrupt, Timeout: closeTimeout},
		{Event: HookPreModelRequest, Async: true, Timeout: hookTimeout},
	}
	for i := range hooks {
		hooks[i].Command = hookfile.Command(attn, ID+" "+hooks[i].Event)
	}
	return hooks
}

// IsHookCommand reports whether command is one of any attn's hooks in Codex.
func IsHookCommand(command string) bool {
	args, ok := hookfile.EventOf(command)
	event, codexs := strings.CutPrefix(args, ID+" ")
	return ok && codexs && slices.Contains(HookEvents, event)
}

// hooksFile puts attn's hooks in hooks.json in Codex's home, a file of
// everyone's. Codex runs a hook once you trust it, and knows it by its place
// in its event's list, so attn's go in after the others there, and none of
// those moves.
type hooksFile struct{}

// In is hooks.json in CODEX_HOME, else in ~/.codex. A relative CODEX_HOME on
// a host names no one place, since its sessions start in folders of their own.
func (hooksFile) In(p harness.Place) string {
	dir := p.Getenv(homeEnv)
	if dir == "" || (p.OnHost && !filepath.IsAbs(dir)) {
		dir = filepath.Join(p.UserHome, ".codex")
	}
	return HooksFile(dir)
}

// HooksFile is where home, Codex's, keeps your hooks.
func HooksFile(home string) string { return filepath.Join(home, "hooks.json") }

// InstalledHooks lists the events whose hooks in home are attn's, any attn's.
func InstalledHooks(home string) ([]string, error) {
	doc, err := os.ReadFile(HooksFile(home))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, pathless(err)
	}
	return hookfile.Events(doc, IsHookCommand)
}

func (hooksFile) Path(in string) string { return in }

func (hooksFile) Put(s harness.Site) (harness.Edit, error) {
	home := filepath.Dir(s.In)
	if _, err := os.Stat(home); errors.Is(err, fs.ErrNotExist) {
		switch {
		case s.MakesHome && s.Dry:
			return harness.Edit{Changed: true}, nil
		case s.MakesHome:
			if err := os.Mkdir(home, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return harness.Edit{}, fmt.Errorf("make Codex's home: %w", err)
			}
		case s.OnHost:
			return harness.Edit{NoHome: true}, nil
		default:
			return harness.Edit{}, fmt.Errorf("%w at %s: run codex once, then attn install hooks again", ErrNoHome, home)
		}
	}
	hooks := hookfile.Without(Hooks(s.Attn), s.Without)
	e, err := hookfile.PutInPlace(s, hooks, IsHookCommand)
	switch {
	case err != nil:
		return harness.Edit{}, fmt.Errorf("%s: %w", s.In, err)
	case e.Theirs:
		return e, nil
	case !e.Changed:
		e.Did = "hooks already installed in " + s.In
		return e, nil
	}
	e.Did = fmt.Sprintf("installed hooks for %d events in %s", len(hooks), s.In)
	if e.Backup != "" {
		e.Did += " (backed up to " + e.Backup + ")"
	}
	e.Next = "Codex runs them once you trust them: " + Trust + ". attn uninstall hooks takes them out."
	e.Reports = "its hooks in Codex report to the attn home of Codex's environment"
	return e, nil
}

func (hooksFile) Take(s harness.Site) (harness.Edit, error) {
	e, err := hookfile.TakeInPlace(s, IsHookCommand)
	if err != nil {
		return harness.Edit{}, fmt.Errorf("%s: %w", s.In, err)
	}
	if e.Changed {
		e.Did = "removed attn's hooks from " + s.In
	}
	return e, nil
}

func (hooksFile) Stand(s harness.Site) harness.Stand {
	doc, err := os.ReadFile(s.In)
	return harness.Stand{In: err == nil && hookfile.Runs(doc, Hooks(s.Attn))}
}

// ErrNoHome: Codex, which makes its home as it first runs, has none yet.
var ErrNoHome = errors.New("no Codex home")

// Trust is what you do before Codex runs attn's hooks.
const Trust = "run codex, then /hooks, and trust attn's"

// TrustThere is what you do on a host, where an agent attn starts asks it as it
// opens.
const TrustThere = "trust them as a Codex agent opens there, or in its /hooks"
