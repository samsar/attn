package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/samsar/attn/internal/looks"
)

// Codex runs a hook only once you trust it, in /hooks, and keeps that in
// config.toml as a hash of its own making. So attn asks Codex which hooks it
// runs, and never writes there, nor passes the option that skips the asking.

// Standing is what Codex says of attn's hooks in its hooks.json.
type Standing string

const (
	// HooksUnknown: it hasn't said yet, or couldn't be asked.
	HooksUnknown Standing = ""
	// HooksTrusted: it runs them.
	HooksTrusted Standing = "trusted"
	// HooksUntrusted: it runs some of them, or none, until you trust them.
	HooksUntrusted Standing = "untrusted"
	// HooksOff: it lists none of them, as where its config or an
	// organization's policy turns such hooks off.
	HooksOff Standing = "off"
)

// hookList is what attn reads of Codex's answer to hooks/list, a list for
// each folder asked about.
type hookList struct {
	Folders []struct {
		Hooks []struct {
			Command string `json:"command"`
			Enabled bool   `json:"enabled"`
			// Trust is managed (by an organization), trusted, untrusted, or
			// modified since it was trusted.
			Trust string `json:"trustStatus"`
		} `json:"hooks"`
	} `json:"data"`
}

func (l hookList) standing() Standing {
	s := HooksOff
	for _, f := range l.Folders {
		for _, h := range f.Hooks {
			switch {
			case !IsHookCommand(h.Command):
			case !h.Enabled, h.Trust != "trusted" && h.Trust != "managed":
				return HooksUntrusted
			default:
				s = HooksTrusted
			}
		}
	}
	return s
}

// AskHooks asks the Codex at path, run in env, whether it runs attn's hooks,
// which are in the Reader's home.
func (r *Reader) AskHooks(ctx context.Context, path string, env []string) (Standing, error) {
	folders, err := json.Marshal([]string{r.home})
	if err != nil {
		return HooksUnknown, fmt.Errorf("ask Codex whether it runs attn's hooks: %w", err)
	}
	var l hookList
	if err := r.ask(ctx, path, env, request{method: "hooks/list", params: fmt.Sprintf(`{"cwds":%s}`, folders)}, &l); err != nil {
		return HooksUnknown, fmt.Errorf("ask Codex whether it runs attn's hooks: %w", err)
	}
	return l.standing(), nil
}

// How often Codex is asked again: as its hooks or its config change, but no
// sooner than askEvery after the last time, or askWaiting where it said then that
// they wait for you, since the change may be you trusting them; and, changed or
// not, askAfterFailing after a time that failed.
const (
	askEvery        = time.Minute
	askWaiting      = 5 * time.Second
	askAfterFailing = 10 * time.Minute
)

// hookFiles are hooks.json and config.toml, nil for none, whether attn's hooks
// are in the first, and the executable to ask about them, "" for none.
type hookFiles struct {
	hooks, config fs.FileInfo
	in            bool
	path          string
}

// trust is how attn's hooks stand in Codex, as last asked.
type trust struct {
	mu    sync.Mutex
	files hookFiles // as last seen
	// changed: they have since Codex was last asked, at asked; failed: it
	// didn't answer then.
	changed, asking, failed bool
	asked                   time.Time
	said                    Standing
	// why is the error that kept it from answering, and heard says that one of
	// the hooks has reached attn since they were last changed.
	why   string
	heard atomic.Bool
	// onHost: they are a host's, where config.yaml sets nothing.
	onHost bool
}

// standing is how attn's hooks stand, HooksUnknown for none in hooks.json, and
// why nothing tells that Codex runs those that are, "" where something does or
// they wait for you. It never waits for Codex: until it has answered, what it
// last said holds, else that one of them has been heard. Nor for its files,
// which stand as last seen while they can't be.
func (a *Adapter) standing() (_ Standing, unsure string) {
	t := &a.trust
	t.mu.Lock()
	defer t.mu.Unlock()
	was := t.files
	now, err := looks.Do(context.Background(), a.each, "hooks", func() (hookFiles, error) { return a.hookFiles(was), nil })
	if err != nil {
		return t.stands()
	}
	if !sameFile(was.hooks, now.hooks) {
		t.changed = true
		if was.hooks != nil {
			t.heard.Store(false)
		}
	}
	if !sameFile(was.config, now.config) {
		t.changed = true
	}
	t.files = now
	if !now.in {
		return t.stands()
	}
	since, soonest := a.cfg.Now().Sub(t.asked), askEvery
	if t.said == HooksUntrusted && !t.failed {
		soonest = askWaiting
	}
	due := (t.changed && since >= soonest) || (t.failed && since >= askAfterFailing)
	if due && !t.asking && now.path != "" {
		t.asking, t.changed, t.asked = true, false, a.cfg.Now()
		go a.askHooks(now.path)
	}
	return t.stands()
}

// stands is how the hooks stand by what t has, as standing says. Callers hold
// t.mu.
func (t *trust) stands() (_ Standing, unsure string) {
	switch {
	case !t.files.in:
		return HooksUnknown, ""
	case t.said == HooksOff:
		return HooksOff, "Codex lists none of them: its config, or your organization's, turns such hooks off"
	case t.said != HooksUnknown:
		return t.said, ""
	case t.heard.Load():
		return HooksTrusted, ""
	case t.files.path == "" && t.onHost:
		return HooksUnknown, "there is no codex on the login PATH to ask whether it runs them"
	case t.files.path == "":
		return HooksUnknown, "attn finds no codex to ask whether it runs them: set harnesses: codex: path: in config.yaml, then attn daemon restart"
	case t.failed:
		return HooksUnknown, "attn couldn't " + t.why
	}
	return HooksUnknown, "attn has yet to hear from Codex whether it runs them"
}

// hookFiles are the files as they are now, read again where they have changed
// since was.
func (a *Adapter) hookFiles(was hookFiles) hookFiles {
	now := hookFiles{hooks: a.stat("hooks.json"), config: a.stat("config.toml"), in: was.in, path: a.Path()}
	if !sameFile(was.hooks, now.hooks) {
		now.in = a.hooksIn()
	}
	return now
}

// askHooks takes Codex's answer into a.trust, within askTimeout.
func (a *Adapter) askHooks(path string) {
	said, err := a.read.AskHooks(context.Background(), path, a.env())
	t := &a.trust
	t.mu.Lock()
	defer t.mu.Unlock()
	failed := t.failed
	t.asking, t.failed = false, err != nil
	switch {
	case err != nil:
		t.why, _, _ = strings.Cut(err.Error(), "\n")
		if !failed {
			a.cfg.Log.Warn("Codex didn't say whether it runs attn's hooks", "err", err)
		}
	case said != t.said || failed:
		a.cfg.Log.Info("how attn's hooks stand in Codex", "standing", said)
		t.said = said
	}
}

// hooksIn reports whether hooks.json has attn's hooks, of any attn.
func (a *Adapter) hooksIn() bool {
	events, err := InstalledHooks(a.cfg.Home)
	if err != nil {
		a.cfg.Log.Debug("can't read Codex's hooks", "err", err)
	}
	return len(events) > 0
}

// stat is file name in Codex's home as it is now, nil for none.
func (a *Adapter) stat(name string) fs.FileInfo {
	info, err := os.Stat(filepath.Join(a.cfg.Home, name))
	if err != nil {
		return nil
	}
	return info
}

// sameFile reports whether a and b, either nil for none, are one file, not
// written since.
func sameFile(a, b fs.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return os.SameFile(a, b) && a.ModTime().Equal(b.ModTime()) && a.Size() == b.Size()
}
