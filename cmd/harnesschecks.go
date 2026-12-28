package cmd

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/adapter/antigravity"
	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/codex"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// harnessCheck is what the doctors check of one harness. A harness with none
// is checked by its harness.Kind alone: where it is, how attn's hooks stand in
// it, and whether it is signed in.
type harnessCheck struct {
	// here is what attn doctor says of it on this Mac, where config.yaml has
	// attn run it, and kept what becomes of its transcripts, which comes after
	// what it says of the daemon.
	here, kept func(ctx context.Context, d deps, m macLook) []finding
	// look reads it on a host, into the fields of l that are its own, as others
	// read theirs, and there is what attn node doctor says of what it read.
	look  func(ctx context.Context, h home.Home, in loginShell, l *hostLook)
	there func(l hostLook) []finding
}

var harnessChecks = map[string]harnessCheck{
	claude.ID: {
		here: func(ctx context.Context, d deps, m macLook) []finding {
			inst := m.cfg.Install(claude.ID, d.getenv, m.userHome)
			return []finding{
				checkHooks(filepath.Join(inst.Home, "settings.json")),
				checkClaude(d, inst, m.userHome),
				checkSignIn(ctx, d, claudeFound(d, inst), m.userHome),
			}
		},
		kept: func(_ context.Context, d deps, m macLook) []finding {
			return checkTranscripts(m.cfg.Install(claude.ID, d.getenv, m.userHome), m.userHome, m.st, m.running, d.now())
		},
		look: lookAtClaude,
		there: func(l hostLook) []finding {
			return []finding{l.claudeFinding(), hooksFinding(l.settings, l.doc, l.docErr, l.fix("attn host add", "--hooks"))}
		},
	},
	opencode.ID: {
		here: func(ctx context.Context, d deps, m macLook) []finding {
			return []finding{checkOpenCode(ctx, d, m.cfg, m.userHome), checkPlugin(d, m.userHome, m.st, m.running)}
		},
		look: func(ctx context.Context, h home.Home, in loginShell, l *hostLook) {
			l.opencode = lookAtOpenCode(ctx, h, in)
		},
		there: func(l hostLook) []finding { return []finding{l.openCodeFinding()} },
	},
	codex.ID: {
		here:  checkCodex,
		look:  func(ctx context.Context, h home.Home, in loginShell, l *hostLook) { l.codex = lookAtCodex(ctx, h, in) },
		there: func(l hostLook) []finding { return []finding{l.codexFinding()} },
	},
	// On a host, what its harness.Kind says is all there is to check.
	antigravity.ID: {here: checkAntigravity},
}

// macLook is what attn doctor read before it checks each harness: the
// harnesses config.yaml says, and the running daemon's status.
type macLook struct {
	cfg      config.Harnesses
	userHome string
	attnHome string // "" where there is none yet
	st       model.Status
	running  bool
}

// macTopics are the topics of the harnesses attn has checks for, with the list
// of them, in the order attn doctor says them.
var macTopics = []string{"hooks", "harnesses", "claude", "signin", "opencode", "plugin", codex.ID, codexHooksTopic, antigravity.ID, antigravityHooksTopic}

// there reports whether k has anything to check here: attn's hooks go in it
// (hooksGoIn), or the running daemon finds it.
func (m macLook) there(d deps, k harness.Kind) bool {
	return hooksGoIn(d, m.cfg, k, m.userHome) ||
		m.running && slices.ContainsFunc(m.st.Harnesses, func(hs model.HarnessStatus) bool { return hs.ID == k.ID && hs.Path != "" })
}

// checkEach checks each harness attn runs that is there, list being what
// attn doctor says of them together, and what becomes of their transcripts.
// Each is checked on its own, so that a slow one holds up no other.
func checkEach(ctx context.Context, d deps, m macLook, list finding) (found, kept []finding) {
	runs := slices.DeleteFunc(slices.Clone(adapter.Kinds), func(k harness.Kind) bool { return !m.cfg.Runs(k.ID) || !m.there(d, k) })
	each := make([]struct{ found, kept []finding }, len(runs))
	var checking sync.WaitGroup
	for i, k := range runs {
		checking.Go(func() {
			check := harnessChecks[k.ID]
			if check.here == nil {
				each[i].found = []finding{checkOther(ctx, d, m, k)}
				return
			}
			each[i].found = check.here(ctx, d, m)
			if check.kept != nil {
				each[i].kept = check.kept(ctx, d, m)
			}
		})
	}
	checking.Wait()
	found = []finding{list}
	for _, of := range each {
		found, kept = append(found, of.found...), append(kept, of.kept...)
	}
	return inOrder(found, macTopics), kept
}

// inOrder puts found in the order of topics, any other after them, as found.
func inOrder(found []finding, topics []string) []finding {
	at := func(f finding) int {
		if i := slices.Index(topics, f.topic); i >= 0 {
			return i
		}
		return len(topics)
	}
	slices.SortStableFunc(found, func(a, b finding) int { return cmp.Compare(at(a), at(b)) })
	return found
}

// checkOther says of k, a harness attn has no checks for, what hooksOfOther
// does, and, where it runs, whether it is signed in.
func checkOther(ctx context.Context, d deps, m macLook, k harness.Kind) finding {
	f, bin := hooksOfOther(d, m, k)
	if bin == "" || k.SignIn.Check == nil {
		return f
	}
	v, words := pass, ""
	switch auth, err := askSignIn(ctx, d, k, bin, cmp.Or(m.attnHome, m.userHome)); {
	case err != nil:
		v, words = warn, cantTellSignIn(err)
	case !auth.SignedIn:
		v, words = fail, "not signed in: "+model.HarnessFactsOf(k.ID).SignIn+" signs it in"
	default:
		words = signedInWords(auth)
	}
	said := finding{verdict: max(f.verdict, v), topic: f.topic, text: f.text + "; " + words, fix: f.fix}
	if v == fail && f.fix.By == "" {
		said = said.fixedByYou(signInCommand(k.ID))
	}
	return said
}

// cantTellSignIn says that a harness asked whether it is signed in, which
// failed with err, didn't say; never what it printed.
func cantTellSignIn(err error) string {
	return "attn can't tell whether it is signed in: " + harness.WhyUnknown(err)
}

// hooksOfOther says where harness k's executable is and where that was set, and
// how attn's hooks stand in it; bin is the executable, "" for none that runs.
func hooksOfOther(d deps, m macLook, k harness.Kind) (f finding, bin string) {
	known, _ := config.HarnessOf(k.ID)
	inst := m.cfg.Install(k.ID, d.getenv, m.userHome)
	site := siteHere(d, m.cfg, k, m.userHome)
	if site.Bin == "" {
		return finding{verdict: warn, topic: k.ID, text: fmt.Sprintf("%s isn't on your PATH; set %s to its path, or give it in config.yaml (harnesses: %s: path:)", inst.Command, known.BinEnv, k.ID)}, ""
	}
	if why := cantRun(site.Bin); why != "" {
		return finding{verdict: warn, topic: k.ID, text: fmt.Sprintf("%s; it is set in %s", why, setIn(inst.PathFrom, k.ID))}, ""
	}
	text, hooks := fmt.Sprintf("%s (%s)", site.Bin, inst.PathFrom), model.HarnessFactsOf(k.ID).HooksWord()
	onPath, _ := whichAttn(d)
	attn, err := filepath.Abs(onPath.Path)
	if err != nil || onPath.Path == "" {
		return finding{verdict: warn, topic: k.ID, text: fmt.Sprintf("%s; attn isn't on your PATH, so doctor can't tell whether attn's %s in it runs this attn", text, hooks)}, site.Bin
	}
	site.Attn = attn
	where := k.Hooks.Path(site.In)
	switch stand := k.Hooks.Stand(site); {
	case !stand.In:
		return finding{verdict: warn, topic: k.ID, text: fmt.Sprintf("%s; attn's %s not installed in %s: attn install hooks does it", text, hooks, where)}.fixedBy(putHooks), site.Bin
	case stand.Waiting != "":
		return finding{verdict: warn, topic: k.ID, text: fmt.Sprintf("%s; %s (%s)", text, model.HooksWaitingWords(k.ID, stand.Waiting), where)}.fixedByYou(""), site.Bin
	}
	return finding{verdict: pass, topic: k.ID, text: fmt.Sprintf("%s; attn's %s installed in %s", text, hooks, where)}, site.Bin
}

// loginShell is what a host's harnesses are asked in: the login shell's PATH
// and environment, this process's where that can't be read, and the home
// directory, or why there is none.
type loginShell struct {
	path     string
	env      []string
	userHome string
	noHome   error
}

// place is where the login shell has the harnesses there keep their things.
func (in loginShell) place() harness.Place {
	return harness.Place{Getenv: func(name string) string { return lookupEnvIn(in.env, name) }, UserHome: in.userHome, OnHost: true}
}

// asking is how harness id, found at path, is asked there, in the environment
// its agents start in and h.
func (in loginShell) asking(h home.Home, id, path string) harness.Asking {
	return harness.Asking{Run: procutil.Run, Path: path, Env: completing(true)(id, in.env), Dir: h.Path}
}

// lookAtClaude reads the Claude on the login PATH, its sign-in and its
// settings.
func lookAtClaude(ctx context.Context, h home.Home, in loginShell, l *hostLook) {
	if found := tmux.OnPath(in.path, "claude"); len(found) > 0 {
		l.claude = found[0]
		l.version = claude.InstalledVersion(l.claude)
		l.auth, l.authErr = claude.AuthOf(ctx, in.asking(h, claude.ID, l.claude))
	}
	l.settings = claude.Kind.Hooks.In(in.place())
	l.doc, l.docErr = os.ReadFile(l.settings)
	if in.noHome != nil && l.docErr != nil {
		l.docErr = in.noHome
	}
}

// lookAtOpenCode reads the OpenCode on the login PATH, starting no server of
// its and making it no database.
func lookAtOpenCode(ctx context.Context, h home.Home, in loginShell) openCodeLook {
	found := tmux.OnPath(in.path, "opencode")
	if len(found) == 0 {
		return openCodeLook{}
	}
	place := in.place()
	l := openCodeLook{installed: daemon.Installed(h), path: found[0]}
	if l.version, l.versionErr = opencode.VersionOf(ctx, procutil.Run, l.path); l.versionErr != nil || opencode.V2(l.version) {
		l.accounts, l.accountsErr = opencode.AccountsOf(ctx, procutil.Run, opencode.Asking{
			Path: l.path, Env: completing(true)(opencode.ID, in.env), Dir: h.Path, Database: opencode.DatabasePath(place.Getenv, place.UserHome),
		})
	}
	folder := opencode.ConfigDir(place.Getenv, place.UserHome)
	l.plugins = opencode.PluginDir(folder)
	files, err := opencode.PluginFiles(h.Bin())
	if err == nil {
		l.plugin, err = opencode.InspectPlugin(folder, files)
	}
	l.pluginErr = err
	return l
}

// otherLook is a harness on a host that attn has no checks for, as its
// harness.Kind finds it, and why it didn't say whether it is signed in.
type otherLook struct {
	model.HostHarness

	signInErr error
}

// lookAtOther is harness k on the login PATH, how the hooks that run h's attn
// stand in it, and whether it is signed in, for a doctor to say as attn on the
// Mac does.
func lookAtOther(ctx context.Context, h home.Home, in loginShell, k harness.Kind) otherLook {
	known, _ := config.HarnessOf(k.ID)
	found := tmux.OnPath(in.path, known.Command)
	if len(found) == 0 {
		return otherLook{ID: k.ID, Name: model.HarnessWord(k.ID), Missing: true}
	}
	stand := k.Hooks.Stand(harness.Site{In: k.Hooks.In(in.place()), Attn: h.Bin(), OnHost: true, Bin: found[0]})
	l := otherLook{ID: k.ID, Name: "at " + found[0], Hooks: stand.In && stand.Waiting == "", HooksWaiting: stand.Waiting}
	if k.SignIn.Check == nil {
		return l
	}
	auth, err := k.SignIn.Check(ctx, in.asking(h, k.ID, found[0]))
	if err != nil {
		l.signInErr = err
		return l
	}
	l.SignedIn, l.Method = &auth.SignedIn, auth.How()
	return l
}

// asked reports whether the doctor, asked of the harnesses with names, says
// anything of harness id: a Mac from before attn knew the harness refuses what
// it never asked for.
func asked(with []string, id string) bool {
	return slices.Contains(hostinstall.OwnFields, id) || slices.Contains(with, id)
}

// harnessFindings is what the host has of each harness it was asked of.
func (l hostLook) harnessFindings() []finding {
	var out []finding
	for _, k := range adapter.Kinds {
		if there := harnessChecks[k.ID].there; there != nil && asked(l.with, k.ID) {
			out = append(out, there(l)...)
		}
	}
	on := model.Host{Name: cmp.Or(l.host, "<host>"), Kind: model.HostKindSSH}
	// Claude stands for any that can run, Codex too: beside one, signed out is no failure (LeavesSignIn).
	if c := l.codex; l.runsBesideCodex() || c.path != "" && (c.authErr != nil || c.auth.SignedIn) {
		on.Harnesses = []model.HostHarness{{ID: claude.ID}}
	}
	for _, o := range l.others {
		f := findingOf(on.HarnessFinding(o.HostHarness))
		if o.signInErr != nil {
			f.verdict, f.text = max(f.verdict, warn), f.text+" · "+cantTellSignIn(o.signInErr)
		}
		out = append(out, f)
	}
	return out
}

// askedOf are the harnesses config.yaml has attn run that a host's doctor
// speaks of only when asked.
func askedOf(cfg config.Harnesses) []string {
	return slices.DeleteFunc(adapter.Kinds.IDs(), func(id string) bool {
		return !cfg.Runs(id) || !model.HarnessFactsOf(id).OnHosts() || slices.Contains(hostinstall.Topics, id)
	})
}
