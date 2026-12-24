package cmd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/samsar/attn/internal/adapter/antigravity"
	"github.com/samsar/attn/internal/model"
)

// antigravityHooksTopic is the doctor's topic of attn's plugin in Antigravity.
const antigravityHooksTopic = "antigravity-hooks"

// checkAntigravity says what attn doctor finds of Antigravity on this Mac: where
// agy is, whether the running daemon knows it, whether attn can read what it
// keeps, and how attn's plugin stands in it.
func checkAntigravity(ctx context.Context, d deps, m macLook) []finding {
	inst := m.cfg.Install(antigravity.ID, d.getenv, m.userHome)
	path, text, problem := inst.Path, "", ""
	if path == "" {
		path, _ = d.lookPath(inst.Command)
	}
	switch why := cantRun(path); {
	case path == "":
		text = "agy isn't on your PATH"
		problem = ", so attn can't tell which version is installed; set ATTN_AGY_BIN to its path, or give it in config.yaml (harnesses: antigravity: path:)"
	case why != "":
		text, problem = why, ", it is set in "+setIn(inst.PathFrom, antigravity.ID)
	default:
		// Its version is among the harnesses' (checkHarnesses): asking runs agy.
		text = fmt.Sprintf("%s (%s)", path, inst.PathFrom)
	}
	reads, ok := antigravityHome(ctx, inst.Home)
	v := pass
	if problem != "" || !ok {
		v = warn
	}
	switch hs, ok := antigravityInDaemon(m); {
	case ok && hs.Poll.SkippedEntries > 0:
		v, reads = warn, reads+"; "+unseenWords(hs.Poll.SkippedEntries)+": the daemon's log says why"
	case !ok && m.running && len(m.st.Harnesses) > 0:
		v, reads = warn, reads+"; config.yaml enables it, but the running daemon doesn't know it yet: attn daemon restart takes it"
	}
	return []finding{{v, antigravity.ID, text + problem + "; " + reads}, checkAntigravityHooks(d, m)}
}

// antigravityInDaemon is what the running daemon says of Antigravity; false
// where none runs, or it doesn't run it.
func antigravityInDaemon(m macLook) (model.HarnessStatus, bool) {
	i := slices.IndexFunc(m.st.Harnesses, func(h model.HarnessStatus) bool { return h.ID == antigravity.ID })
	if !m.running || i < 0 {
		return model.HarnessStatus{}, false
	}
	return m.st.Harnesses[i], true
}

// antigravityHome says whether attn can read what agy keeps in home.
func antigravityHome(ctx context.Context, home string) (string, bool) {
	c, err := antigravity.CheckHome(ctx, home)
	switch {
	case err != nil:
		return fmt.Sprintf("can't read its conversations in %s: %v", c.Dir, err), false
	case c.Unknown > 0:
		return fmt.Sprintf("%d of the %d newest conversations in %s can't be read, or are written in a way this attn doesn't know (%s), so it can't tell what their agents do",
			c.Unknown, c.Newest, c.Dir, c.Why), false
	case c.List != "":
		return fmt.Sprintf("attn can't read its list of conversations in %s (%s), so it can't tell their titles, or what some of their agents do", c.Dir, c.List), false
	case c.None:
		return "no conversations in " + c.Dir + " yet", true
	}
	return "attn reads its conversations in " + c.Dir, true
}

// checkAntigravityHooks says how attn's plugin stands in agy: held back, there,
// turned off, or not attn's; and whether what it sends reaches the daemon.
func checkAntigravityHooks(d deps, m macLook) finding {
	say := func(v verdict, format string, args ...any) finding {
		return finding{v, antigravityHooksTopic, fmt.Sprintf(format, args...)}
	}
	site := siteHere(d, m.cfg, antigravity.Kind, m.userHome)
	dir := antigravity.Kind.Hooks.Path(site.In)
	held := model.HooksHeldWords(antigravity.ID)
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		if held != "" {
			return say(pass, "none: %s", held)
		}
		return say(warn, "not installed in %s: attn install hooks puts it there; until then attn sees a turn's end at its next look, up to 15s later", dir)
	}
	onPath, _ := whichAttn(d)
	attn, err := filepath.Abs(onPath.Path)
	if err != nil || onPath.Path == "" {
		return say(warn, "attn isn't on your PATH, so doctor can't tell whether the plugin in %s runs this attn", dir)
	}
	site.Attn = attn
	hs, _ := antigravityInDaemon(m)
	switch stand := antigravity.Kind.Hooks.Stand(site); {
	case !stand.In && held != "":
		return say(warn, "%s holds a plugin that isn't this attn's, and %s", dir, held)
	case !stand.In:
		return say(warn, "%s holds a plugin that isn't this attn's: attn install hooks puts attn's there, unless the folder is someone else's", dir)
	case stand.Waiting != "":
		return say(warn, "%s (%s)", model.HooksWaitingWords(antigravity.ID, stand.Waiting), dir)
	case hs.Hooks.Events == 0 && hs.Hooks.Quiet > 0:
		return say(warn, "installed in %s, but nothing has come from it, though %s began a turn: close each session and open it again", dir, count(hs.Hooks.Quiet, "session"))
	case hs.Hooks.Events > 0 && hs.Hooks.Events == hs.Hooks.Unmatched.Total():
		return say(warn, "installed in %s, but attn could match none of the %s it sent to a session: the daemon's log says why (hook event lost)", dir, count(hs.Hooks.Events, "event"))
	}
	return say(pass, "installed in %s, and turned on", dir)
}
