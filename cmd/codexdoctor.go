package cmd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"sync"

	"github.com/samsar/attn/internal/adapter/codex"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// codexHooksTopic is the doctor's topic of attn's hooks in Codex.
const codexHooksTopic = "codex-hooks"

// withoutHooks is what attn can't tell of a Codex whose hooks don't reach it.
const withoutHooks = "until then attn goes by its transcripts, where one that waits for your approval reads as running"

// checkCodex says what attn doctor finds of Codex on this Mac: which codex it
// is, whether it is signed in, whether attn can read its sessions, and whether
// Codex runs attn's hooks.
func checkCodex(ctx context.Context, d deps, m macLook) []finding {
	inst := m.cfg.Install(codex.ID, d.getenv, m.userHome)
	path, text, problem := inst.Path, "", ""
	if path == "" {
		path, _ = d.lookPath(inst.Command)
	}
	switch why := cantRun(path); {
	case path == "":
		text = "codex isn't on your PATH"
		problem = "so attn can't tell which version is installed, or ask it whether it runs attn's hooks; " +
			"set ATTN_CODEX_BIN to its path, or give it in config.yaml (harnesses: codex: path:)"
	case why != "":
		text, problem = why, "it is set in "+setIn(inst.PathFrom, codex.ID)
		path = ""
	default:
		version := "its version unknown"
		if v := codex.InstalledVersion(path); v != "" {
			version = "Codex " + v
		}
		text = fmt.Sprintf("%s (%s), %s", path, inst.PathFrom, version)
	}
	if _, err := os.Stat(inst.Home); errors.Is(err, fs.ErrNotExist) {
		return []finding{{verdict: warn, topic: codex.ID, text: fmt.Sprintf("%s; there is no %s: Codex makes it as it first runs, and then attn install hooks adds attn's hooks", text, inst.Home)}}
	}
	// Asked beside the rest, which may ask Codex too: doctor's time is short.
	var auth harness.Auth
	var authErr error
	var asking sync.WaitGroup
	if path != "" {
		asking.Go(func() { auth, authErr = askSignIn(ctx, d, codex.Kind, path, m.userHome) })
	}
	hooks := checkCodexHooks(ctx, d, m, path, inst.Home)
	home, ok := codexHome(ctx, inst.Home)
	asking.Wait()
	v := pass
	if problem != "" || !ok {
		v = warn
	}
	switch {
	case problem != "":
		text += ", " + problem
	case authErr != nil:
		v, text = warn, text+"; "+cantTellSignIn(authErr)
	case !auth.SignedIn:
		v, text = warn, text+"; not signed in: codex login signs it in"
	default:
		text += "; " + signedInWords(auth)
	}
	if hs, ok := codexInDaemon(m); ok && hs.Poll.SkippedEntries > 0 {
		v, home = warn, home+"; "+unseenWords(hs.Poll.SkippedEntries)+": the daemon's log says why"
	}
	found := finding{verdict: v, topic: codex.ID, text: text + "; " + home}
	if path != "" && authErr == nil && !auth.SignedIn {
		found = found.fixedByYou(signInCommand(codex.ID))
	}
	return []finding{found, hooks}
}

// codexInDaemon is what the running daemon says of Codex; false where none
// runs, or it runs no Codex.
func codexInDaemon(m macLook) (model.HarnessStatus, bool) {
	i := slices.IndexFunc(m.st.Harnesses, func(h model.HarnessStatus) bool { return h.ID == codex.ID })
	if !m.running || i < 0 {
		return model.HarnessStatus{}, false
	}
	return m.st.Harnesses[i], true
}

// codexHome says whether attn can read the sessions in home, Codex's.
func codexHome(ctx context.Context, home string) (string, bool) {
	c, err := codex.NewReader(home, slog.New(slog.DiscardHandler)).Check(ctx)
	switch {
	case errors.Is(err, node.ErrLocked):
		return "Codex has the index of its sessions locked now, which attn leaves alone", true
	case err != nil:
		return fmt.Sprintf("can't read its sessions in %s: %v", home, err), false
	case c.Unknown > 0:
		return fmt.Sprintf("%d of the %d newest transcripts in %s can't be read, or aren't of a form this attn knows, so it can't tell what their sessions do",
			c.Unknown, c.Newest, home), false
	case c.Newest == 0:
		return "no sessions in " + home + " yet", true
	case c.NoIndex != "":
		return fmt.Sprintf("%s in %s, so attn reads each transcript instead: %s", c.NoIndex, home, count(c.Sessions, "session")), false
	case c.Skipped > 0:
		return fmt.Sprintf("%s in %s, and %s attn can't read", count(c.Sessions, "session"), home, count(c.Skipped, "transcript")), false
	}
	return fmt.Sprintf("%s in %s", count(c.Sessions, "session"), home), true
}

// checkCodexHooks says how attn's hooks stand in Codex's home: whether they are
// there, whether the codex at path ("" for none) says that it runs them, and
// whether they reach the daemon.
func checkCodexHooks(ctx context.Context, d deps, m macLook, path, home string) finding {
	file, all := codex.HooksFile(home), len(codex.Hooks(""))
	say := func(v verdict, format string, args ...any) finding {
		return finding{verdict: v, topic: codexHooksTopic, text: fmt.Sprintf(format, args...)}
	}
	switch events, err := codex.InstalledHooks(home); {
	case err != nil:
		return say(warn, "can't read %s: %v", file, err)
	case len(events) == 0:
		return say(warn, "not installed in %s: attn install hooks adds them; %s", file, withoutHooks).fixedBy(putHooks)
	case len(events) < all:
		return say(warn, "installed in %s for %d of %d events: attn install hooks adds the others", file, len(events), all).fixedBy(putHooks)
	case path == "":
		return say(warn, "installed in %s; doctor finds no codex to ask whether it runs them", file)
	}
	switch stand, err := d.codexHooks(ctx, path, home); {
	case err != nil:
		return say(warn, "installed in %s; doctor couldn't learn whether Codex runs them: %v", file, err)
	case stand == codex.HooksUntrusted:
		return say(warn, "%s (%s); %s", model.HooksWaitingWords(codex.ID, codex.Trust), file, withoutHooks).fixedByYou("codex, then /hooks")
	case stand != codex.HooksTrusted:
		return say(warn, "installed in %s, and Codex lists none of them: its config, or your organization's, turns such hooks off; %s", file, withoutHooks)
	}
	switch hs, _ := codexInDaemon(m); {
	case hs.Hooks.Unsure != "":
		return say(warn, "installed in %s, and Codex runs them, but the running daemon can't tell: %s", file, hs.Hooks.Unsure)
	case hs.Hooks.Events == 0 && hs.Hooks.Quiet > 0:
		return say(warn, "installed in %s, and Codex says it runs them, but none has reached attn, though %s began a turn: close each session and open it again",
			file, count(hs.Hooks.Quiet, "session"))
	}
	return say(pass, "installed in %s, and Codex runs them", file)
}
