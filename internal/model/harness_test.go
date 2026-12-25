package model_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/model/modeltest"
)

// unknown is an id the table doesn't hold.
const unknown = "pi"

// What attn says and types of each harness: Claude's (also for no id),
// OpenCode's, a third's whose command isn't its id, and one the table doesn't
// know, which gets neutral words and no command.
func TestHarnessWords(t *testing.T) {
	modeltest.NoReplies(t)
	const dir = "/Users/test/my app"
	agent := func(harness string) model.Agent {
		return model.Agent{Harness: harness, Cwd: dir, SessionID: "s-1", Title: "fix it"}
	}
	job := func(harness string) model.Agent {
		a := agent(harness)
		a.Job = "job-1"
		return a
	}
	badJob := func(harness string) model.Agent {
		a := agent(harness)
		a.Job = "job;rm"
		return a
	}
	opens := func(o model.Opening) string { return strings.Join([]string{o.Command, o.Does, o.Folder}, "|") }
	of := func(says func(w model.HarnessWords, id string) string) func(string) string {
		return func(id string) string { return says(model.HarnessWordsOf(id), id) }
	}
	for _, tt := range []struct {
		name                                string
		says                                func(id string) string
		claude, openCode, meridian, neutral string
	}{
		{"its word", model.HarnessWord, "Claude", "OpenCode", "Meridian", "pi"},
		{"with its article", of(func(w model.HarnessWords, _ string) string { return w.A() }), "a Claude", "an OpenCode", "a Meridian", "a pi"},
		{"where it installs from", model.HarnessSite, "https://code.claude.com/docs/en/setup", "https://opencode.ai", "https://meridian.example/install", ""},
		{"started by hand", func(id string) string {
			return model.RunRequest{Harness: id, Dir: dir, Args: []string{"fix it"}}.Command()
		},
			"cd '/Users/test/my app' && claude 'fix it'", "cd '/Users/test/my app' && opencode 'fix it'", "cd '/Users/test/my app' && mer 'fix it'", "cd '/Users/test/my app'"},
		{"picked up", func(id string) string { return strings.Join(agent(id).PickUp(), " && ") },
			"cd '/Users/test/my app' && claude --resume s-1", "cd '/Users/test/my app' && opencode --session s-1", "cd '/Users/test/my app' && mer resume s-1", "cd '/Users/test/my app'"},
		{"picked up, in a sentence", func(id string) string { return agent(id).PickUpWords(" on box") },
			"; to pick it up, run this in a terminal on box: cd '/Users/test/my app' && claude --resume s-1",
			"; to pick it up, run this in a terminal on box: cd '/Users/test/my app' && opencode --session s-1",
			"; to pick it up, run this in a terminal on box: cd '/Users/test/my app' && mer resume s-1",
			"; to go to its folder, run this in a terminal on box: cd '/Users/test/my app'"},
		{"picked up with no session", func(id string) string {
			a := agent(id)
			a.SessionID = ""
			return a.PickUpWords("")
		},
			"; to pick it up, run this in a terminal: cd '/Users/test/my app'", "; to pick it up, run this in a terminal: cd '/Users/test/my app'",
			"; to pick it up, run this in a terminal: cd '/Users/test/my app'", "; to pick it up, run this in a terminal: cd '/Users/test/my app'"},
		{"its resume", of(func(w model.HarnessWords, _ string) string { return w.ResumeCommand() }), "claude --resume", "opencode --session", "mer resume", ""},
		{"why a resume exited", of(func(w model.HarnessWords, _ string) string { return w.SeeWhy(dir, "s-1", false) }),
			"; to see why, run this in a terminal: cd '/Users/test/my app' && claude --resume s-1",
			"; to see why, run this in a terminal: cd '/Users/test/my app' && opencode --session s-1",
			"; to see why, run this in a terminal: cd '/Users/test/my app' && mer resume s-1", ""},
		{"why a fresh start exited", of(func(w model.HarnessWords, _ string) string { return w.SeeWhy(dir, "s-1", true) }),
			"; to see why, run this in a terminal: cd '/Users/test/my app' && claude --session-id s-1",
			"; to see why, run this in a terminal: cd '/Users/test/my app' && opencode --session s-1",
			"; to see why, run this in a terminal: cd '/Users/test/my app' && mer", ""},
		{"opens a background session", of(func(w model.HarnessWords, id string) string { return opens(w.OpensUnshown(job(id))) }),
			"claude attach job-1|opens|", "opencode --session s-1|opens|" + dir, "mer resume s-1|opens|" + dir, "||"},
		{"opens one with no job", of(func(w model.HarnessWords, id string) string { return opens(w.OpensUnshown(agent(id))) }),
			"claude agents|lists|", "opencode --session s-1|opens|" + dir, "mer resume s-1|opens|" + dir, "||"},
		{"opens one with a job no shell should see", of(func(w model.HarnessWords, id string) string { return opens(w.OpensUnshown(badJob(id))) }),
			"claude agents|lists|", "opencode --session s-1|opens|" + dir, "mer resume s-1|opens|" + dir, "||"},
		{"in the background", of(func(w model.HarnessWords, _ string) string { return w.Background }),
			"runs in Claude's background, and no terminal attn can find shows it", "is in no TUI attn can find",
			"runs on with no window open", "runs in the background, and no terminal attn can find shows it"},
		{"in the background, as a sentence", of(func(w model.HarnessWords, _ string) string { return w.Unshown }),
			"Claude runs it in the background, and no terminal attn can find shows it", "attn found no TUI showing it",
			"Meridian runs it on with no window open", "it runs in the background, and no terminal attn can find shows it"},
		{"once it's there", of(func(w model.HarnessWords, _ string) string { return w.Shows }), "lists it", "shows it", "opens it", "shows it"},
		{"until it's there", of(func(w model.HarnessWords, _ string) string { return w.Unseen }), "hasn't listed it yet", "hasn't shown it yet", "hasn't opened it yet", "hasn't shown it yet"},
		{"what begins the next conversation", of(func(w model.HarnessWords, _ string) string { return w.Next }), "/clear, a resume or a rollover", "", "/new", ""},
		{"where its hooks go", of(func(w model.HarnessWords, _ string) string { return w.HooksIn }), "Claude's settings", "OpenCode", "Meridian's hooks.json", "pi"},
		{"what attn's hooks in it are called", func(id string) string { return model.HarnessFactsOf(id).HooksWord() }, "hooks", "plugin", "hooks", "hooks"},
		{"seen without them", func(id string) string { return strconv.FormatBool(model.HarnessFactsOf(id).Polled) }, "true", "false", "false", "false"},
		{"why it can't be replied to", of(func(w model.HarnessWords, _ string) string { return w.WhyNoReply("Name") }),
			"attn doesn't reply to Name agents yet: reply in its own window",
			"attn doesn't reply to Name agents yet: OpenCode takes a reply only on its command line, where other processes and its log would read it; reply in its own window",
			"attn doesn't reply to Name agents yet: Meridian takes a prompt only from its own window; reply in its own window",
			"attn doesn't reply to Name agents yet: reply in its own window"},
		{"no transcript", of(func(w model.HarnessWords, _ string) string { return w.NoTranscript() }),
			"no transcript yet: Claude writes it from the conversation's first message", "nothing to read: nothing has been said in it yet, or OpenCode no longer keeps it",
			"no transcript yet: Meridian writes it as its first turn ends", "nothing to read: nothing has been said in it yet, or pi no longer keeps it"},
		{"no earlier transcript", of(func(w model.HarnessWords, _ string) string { return w.NoEarlierTranscript() }),
			"Claude keeps no transcript of it, and attn has no copy", "OpenCode keeps no transcript of it, and attn has no copy",
			"Meridian keeps no transcript of it, and attn has no copy", "pi keeps no transcript of it, and attn has no copy"},
		{"its transcript cut short", of(func(w model.HarnessWords, _ string) string { return w.Cuts + ": its end" }),
			"the transcript was replaced or cut short (a /clear?): its end", "the transcript was cut short (a revert?), or more changed than attn reads at once: its end",
			"the transcript was replaced or cut short (a /rewind?): its end", "the transcript was replaced or cut short: its end"},
		{"of its usage samples", of(func(w model.HarnessWords, _ string) string { return strings.Join(w.UsageNotes, " ") }),
			"attn keeps a sample each time Claude fetches the numbers (every 10 minutes while a board is open or errands are due, and when the user runs /usage): " +
				"none from before attn kept them, and none while nothing fetched them. One account: the Claude config directory attn follows.", "",
			"Meridian writes its usage down as each turn ends. One account: Meridian's own.", ""},
		{"how long it may take to exit", of(func(w model.HarnessWords, _ string) string { return w.ExitWait(nil).String() }),
			(75 * time.Second).String(), (12 * time.Second).String(), (20 * time.Second).String(), (75 * time.Second).String()},
	} {
		for id, want := range map[string]string{"": tt.claude, model.HarnessClaude: tt.claude, model.HarnessOpenCode: tt.openCode, modeltest.Meridian: tt.meridian, unknown: tt.neutral} {
			if got := tt.says(id); got != want {
				t.Errorf("%s, of %q: %q\nwant %q", tt.name, id, got, want)
			}
		}
	}
}

// Codex's words, and what attn doesn't claim of it: a way to open one that attn
// hosts, which runs in its own process, or a sign-in on a host.
func TestCodexsWords(t *testing.T) {
	a := model.Agent{Harness: model.HarnessCodex, Cwd: "/p", SessionID: "s-1"}
	w := model.HarnessWordsOf(model.HarnessCodex)
	for _, tt := range []struct{ name, got, want string }{
		{"its word", w.A(), "a Codex"},
		{"picked up", strings.Join(a.PickUp(), " && "), "cd /p && codex resume s-1"},
		{"why a resume exited", w.SeeWhy("/p", "s-1", false), "; to see why, run this in a terminal: cd /p && codex resume s-1 --no-daemon"},
		{"why a fresh start exited", w.SeeWhy("/p", "s-1", true), "; to see why, run this in a terminal: cd /p && codex --no-daemon"},
		{"where its hooks go", w.HooksIn, "Codex's hooks.json"},
		{"one its server runs", w.OpensUnshown(a).Command, "codex resume s-1"},
		{"how a sign-in goes on", w.Facts.SignInHow, "Open the link in a browser on any machine and type the code there: it is good for 15 minutes."},
		{"how long it may take to exit", w.ExitWait(nil).String(), (5 * time.Second).String()},
		{"what to do of one its daemon runs", w.InDaemon(), "Codex's daemon runs it: quit it there, and once it has ended here, u resumes it in attn's tmux"},
		{"of its usage samples", strings.Join(w.UsageNotes, " "),
			"attn keeps a sample each time it has new numbers: as a turn's answer brings Codex some, a minute apart at least while they barely move, and every 10 minutes while a board is open or errands are due. " +
				"None from before attn kept them, and none while nothing brought any. One account: the Codex home attn follows, whoever is signed in there."},
	} {
		if tt.got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, tt.got, tt.want)
		}
	}
	a.Runtime, a.RunID = model.RuntimeTmux, "r-000000000001"
	if got := w.OpensUnshown(a); got != (model.Opening{}) {
		t.Errorf("one attn hosts opens by %+v", got)
	}
}

// Antigravity's words, whose command isn't its id. attn doesn't claim that a
// server of its serves a session with no window.
func TestAntigravitysWords(t *testing.T) {
	a := model.Agent{Harness: model.HarnessAntigravity, Cwd: "/p", SessionID: "s-1"}
	w := model.HarnessWordsOf(model.HarnessAntigravity)
	for _, tt := range []struct{ name, got, want string }{
		{"its word", w.A(), "an Antigravity"},
		{"picked up", strings.Join(a.PickUp(), " && "), "cd /p"},
		{"picked up, in a sentence", a.PickUpWords(""), "; its folder is /p"},
		{"why a resume exited", w.SeeWhy("/p", "s-1", false), ""},
		{"why a fresh start exited", w.SeeWhy("/p", "s-1", true), "; to see why, run this in a terminal: cd /p && agy --no-server"},
		{"where its hooks go", w.HooksIn, "Antigravity"},
		{"what attn's hooks in it are called", w.Facts.HooksWord(), "plugin"},
		{"what opens one no terminal shows", w.OpensUnshown(a).Command, ""},
		{"why it can't be replied to", w.WhyNoReply("Antigravity"), "attn doesn't reply to Antigravity agents yet: a reply typed as it asks for your approval would give it; reply in its own window"},
		{"its transcript cut short", w.Cuts, "the transcript was cut short (a /rewind?)"},
		{"what to install", model.InstallWords(model.HarnessAntigravity), "install Antigravity's CLI (https://antigravity.google/cli)"},
		{"what signs it in", w.Facts.SignIn, "agy login --no-browser"},
		{"how a sign-in goes on", w.Facts.SignInHow, "Open the link in your browser, then paste the code it gives you here."},
		{"of its usage samples", strings.Join(w.UsageNotes, " "),
			"attn keeps a sample each time it has agy ask for the numbers, every 10 minutes while a board is open or errands are due: none from before attn kept them, and none while nothing asked. " +
				"One account: the Antigravity home attn follows, whoever is signed in there."},
		{"how long it may take to exit", w.ExitWait(nil).String(), (5 * time.Second).String()},
	} {
		if tt.got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, tt.got, tt.want)
		}
	}
}

// Every harness in the table has what attn can't make up for it, its own id
// and its own command.
func TestTheTablesHarnesses(t *testing.T) {
	ids, commands := map[string]bool{}, map[string]bool{}
	for _, h := range model.Harnesses {
		if h.ID == "" || h.Word == "" || h.Command == "" || h.Site == "" || h.Resume == "" || h.ExitWait == nil {
			t.Errorf("%q lacks its word, command, site, resume or exit wait: %+v", h.ID, h)
		}
		if ids[h.ID] || commands[h.Command] {
			t.Errorf("%q, or its command %q, is there twice", h.ID, h.Command)
		}
		ids[h.ID], commands[h.Command] = true, true
		if got := model.HarnessWordsOf(h.ID); got.Command != h.Command {
			t.Errorf("%q looked up has the command %q, want %q", h.ID, got.Command, h.Command)
		}
	}
	for _, id := range []string{model.HarnessClaude, model.HarnessOpenCode, model.HarnessCodex, model.HarnessAntigravity} {
		if !ids[id] {
			t.Errorf("the table lacks %s: %v", id, ids)
		}
	}
}

// The words for a harness the table doesn't know name neither Claude nor
// OpenCode, in any field.
func TestAnUnknownHarnessBorrowsNothing(t *testing.T) {
	v := reflect.ValueOf(model.HarnessWordsOf(unknown))
	for _, field := range v.Fields() {
		modeltest.NoClaude(t, fmt.Sprint(field))
	}
}

// claudesAlone are the files here whose words may name Claude, and why: what
// they say is only ever of Claude. Everything else gets a harness's words from
// the table.
var claudesAlone = map[string]string{
	"model/harness.go":  "the table",
	"model/chief.go":    "the chief's desk runs Claude",
	"model/kept.go":     "Claude alone deletes its transcripts, which attn keeps",
	"state/desk.go":     "the chief's desk runs Claude",
	"api/chief.go":      "the chief's desk runs Claude",
	"api/desk.go":       "the chief's desk runs Claude",
	"ui/tui/chief.go":   "the chief's desk runs Claude",
	"ui/tui/addhost.go": "it puts attn's hooks in Claude's settings",
	"ui/tui/agents.go":  "it signs Claude in",
	"ui/tui/hosts.go":   "a host's Claude and its hooks",
	"ui/tui/signin.go":  "it signs Claude in",
}

// harnessFact matches what is one harness's alone: its name, or a command of
// its or a key in it, as you type them.
var harnessFact = regexp.MustCompile(`Claude|OpenCode|Codex|Antigravity|\b(claude|opencode|codex|agy) (-|attach|agents|resume|login)|/clear`)

// saidOfClaude are the strings elsewhere that only a Claude agent reaches: no
// other harness's begins a second conversation in one process, that attn sees.
var saidOfClaude = []string{"/clear or /resume began the next", "a new conversation in its process: /clear or /resume"}

// No other string in what attn says of an agent names a harness, or a command
// of one's: they come from the table, so another's agents never read as
// Claude's. A string about the chief's desk may, wherever it is, as the desk
// runs Claude.
func TestOnlyTheTableNamesClaude(t *testing.T) {
	files := []string{"../runtime/tmux/launch.go", "../node/local/move.go", "../mcpserver/agent.go", "../stats/usage.go", "../terminal/ghostty/ghostty.go"}
	for _, dir := range []string{"../model", "../state", "../api", "../ui/tui", "../harness", "../hookfile", "../daemon"} {
		found, err := filepath.Glob(dir + "/*.go")
		if err != nil || len(found) == 0 {
			t.Fatalf("%s: %d files, %v", dir, len(found), err)
		}
		files = append(files, found...)
	}
	for _, name := range []string{"agent", "attach", "card", "execrun", "harnesschecks", "hostremove", "install", "log", "move", "new", "reply", "restart", "show"} {
		files = append(files, "../../cmd/"+name+".go")
	}
	for _, path := range files {
		name := filepath.ToSlash(strings.TrimPrefix(path, "../"))
		if _, ok := claudesAlone[name]; ok || strings.HasSuffix(path, "_test.go") {
			continue
		}
		for pos, text := range literals(t, path) {
			if fact := harnessFact.FindString(text); fact != "" && !slices.Contains(saidOfClaude, text) &&
				!strings.Contains(text, "the chief's Claude") && !strings.Contains(text, "the chief's desk") {
				t.Errorf("%s: %q says %q: get the harness's words from model.HarnessWordsOf", pos, text, fact)
			}
		}
	}
	for name := range claudesAlone {
		if _, err := os.Stat("../" + name); err != nil {
			t.Errorf("claudesAlone names a file that isn't there: %v", err)
		}
	}
}

// literals returns the strings in the Go file at path by where they are, less
// its imports, struct tags and a command's help, which is of every harness.
func literals(t *testing.T, path string) map[string]string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]string{}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.Field:
			n.Tag = nil
		case *ast.KeyValueExpr:
			key, ok := n.Key.(*ast.Ident)
			return !ok || !slices.Contains([]string{"Short", "Long", "Example"}, key.Name)
		case *ast.CallExpr:
			// A flag's help: cmd.Flags().BoolVar(&x, "name", false, "help").
			sel, ok := n.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			flags, ok := sel.X.(*ast.CallExpr)
			if !ok {
				return true
			}
			of, ok := flags.Fun.(*ast.SelectorExpr)
			return !ok || of.Sel.Name != "Flags"
		case *ast.BasicLit:
			if n.Kind == token.STRING {
				text, err := strconv.Unquote(n.Value)
				if err != nil {
					t.Fatal(err)
				}
				found[fset.Position(n.Pos()).String()] = text
			}
		}
		return true
	})
	return found
}
