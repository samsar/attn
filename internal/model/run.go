package model

import (
	"cmp"
	"slices"
	"strings"
)

// RunRequest is POST /v1/runs: start Harness (the default when empty) on
// Host (this Mac when empty) in the absolute directory Dir, with Args after
// its executable and Env, the caller's environment, which a run on a host
// never takes: it starts in that host's login shell's. Create has Dir made,
// and its parents, where nothing is there. Hooks has attn's hooks first put
// in the harness on Host, where they aren't in it: a run of OpenCode's needs
// them.
type RunRequest struct {
	Host    string   `json:"host,omitempty"`
	Harness string   `json:"harness,omitempty"`
	Dir     string   `json:"dir"`
	Create  bool     `json:"create,omitempty"`
	Hooks   bool     `json:"hooks,omitempty"`
	Args    []string `json:"args,omitempty"`
	Env     []string `json:"env,omitempty"`
}

// ProblemNoHooks is POST /v1/runs's refusal of a run on a host whose harness
// lacks the hooks it reports by, which a request with Hooks puts in.
const ProblemNoHooks = "urn:attn:problem:no-hooks"

// HostedRun is a run attn started in its runtime; ID names it there.
type HostedRun struct {
	ID      string  `json:"id"`
	Runtime Runtime `json:"runtime"`
	Dir     string  `json:"dir"`
}

// RunResult is POST /v1/runs's answer. Harness is the id of the harness
// started. Agent is absent when the harness hadn't shown its session by the
// time the daemon stopped waiting. Replaces says the start replaced the
// harness's running server, of another version. AskStar says, as the
// board's does, that attn should ask for a star now.
type RunResult struct {
	Run      HostedRun       `json:"run"`
	Harness  string          `json:"harness,omitempty"`
	Agent    *Agent          `json:"agent,omitempty"`
	Replaces *ServerReplaced `json:"replaces,omitempty"`
	AskStar  bool            `json:"ask_star,omitempty"`
}

// ServerReplaced is a harness's server a start replaced: the version that
// ran, and the version that replaces it.
type ServerReplaced struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Replacing says whether a start of h replaces its running server: one
// runs, and its version isn't the installed one. OpenCode's TUI replaces a
// server of any other version, older or newer.
func (h HarnessStatus) Replacing() (ServerReplaced, bool) {
	return replacing(h.Version, h.ServerVersion)
}

func replacing(installed, server string) (ServerReplaced, bool) {
	r := ServerReplaced{From: server, To: installed}
	return r, r.From != "" && r.To != "" && r.From != r.To
}

// HarnessWord names harness id in a sentence: Claude for Claude Code, as
// attn's words have it, OpenCode for OpenCode, else the id.
func HarnessWord(id string) string { return HarnessWordsOf(id).Word }

// HarnessSite is where harness id says how to install it, "" where attn
// doesn't know.
func HarnessSite(id string) string { return HarnessWordsOf(id).Site }

// HarnessFacts is what attn's words and its doctors go by for a harness where
// no adapter of it runs.
type HarnessFacts struct {
	// Polled: attn sees its agents without attn's hooks, which then only say
	// sooner what they do. The agents of any other report by the hooks alone.
	Polled bool
	// Plugin: attn's hooks in it are a plugin, a folder of attn's alone, rather
	// than lines in a file others write too.
	Plugin bool
	// HooksTrusted: it runs attn's hooks only once you trust them, in it. So on a
	// host they go in as an agent starts there, which is where it asks you.
	HooksTrusted bool
	// Watched: attn shows those of its sessions that you start on this Mac, and
	// starts none itself yet, here or on a host.
	Watched bool
	// LocalOnly: attn starts and shows its agents on this Mac, and none on a host
	// yet.
	LocalOnly bool
	// IDAtPrompt: it names a conversation itself, at your first prompt there if it
	// hasn't before, so an agent of its can be at work a moment before attn knows of
	// one, and one with an id is resumed by it, never begun, also where it has no
	// prompt yet. Any other has an id as soon as attn shows it.
	IDAtPrompt bool
	// OneProcess: a conversation of its is safe in one process at a time. So attn
	// looks before it resumes one, never brings two agents back on one, and tells you
	// no command that would open one without that look.
	OneProcess bool
	// Unplaced: nothing says which terminal shows a session its server runs, so
	// attn names one only where it can be no other.
	Unplaced bool
	// Queues: it keeps a queue of messages for each conversation, where attn puts
	// a reply for it to take, rather than type it at its prompt.
	Queues bool
	// Guarded: it takes a paste, and Enter, while it asks you something too. So
	// attn types a reply only between two looks at what it does (harness.Guards),
	// and none that could be a command or an answer.
	Guarded bool
	// Errands: it runs the chief of staff's errands. ErrandsTo is the company that
	// gets what they read then, which attn says beside them; "" on Claude, where it
	// says nothing.
	Errands   bool
	ErrandsTo string
	// Accounts: it works through whatever accounts you connect to it, and may
	// have a model to run with none. Any other has one sign-in, and runs nothing
	// signed out, which a doctor calls a failure (but see SignInEnds).
	Accounts bool
	// SignInEnds: beginning its sign-in ends the one it has. So attn begins none
	// that you didn't ask for, and asks first where it may have one; and signed
	// out it is a harness you may not use there, not one to fix.
	SignInEnds bool
	// SignInMayEnd: whether it does so isn't known. attn then does as for one that
	// does, and says that it may.
	SignInMayEnd bool
	// SignIn is its own command that signs it in, or connects an account in it,
	// and SignInHow how that goes on, which the board says over it.
	SignIn, SignInHow string
	// Install says to install it, where a sign-in finds it missing.
	Install string
	// MovesBeside: a move opens the session in attn's tmux beside the client of
	// yours that shows it, which goes on, as its server runs it for both. So it
	// ends nothing, and waits for nothing.
	MovesBeside bool
}

// SignInDefault is the harness attn host signin signs in where none is named.
const SignInDefault = HarnessClaude

// HarnessFactsOf is harness id's facts, from Harnesses; for one attn doesn't
// know, that it reports by hooks in a file it shares, and has one sign-in.
func HarnessFactsOf(id string) HarnessFacts { return HarnessWordsOf(id).Facts }

// InstallWords says to install harness id on a host, and where it says how to:
// install Claude Code (https://…).
func InstallWords(id string) string {
	words := HarnessFactsOf(id).Install
	if site := HarnessSite(id); site != "" {
		words += " (" + site + ")"
	}
	return words
}

// OnHosts reports whether attn has the harness's agents on a host too, rather
// than on this Mac alone.
func (f HarnessFacts) OnHosts() bool { return !f.Watched && !f.LocalOnly }

// ErrandsGoTo says who gets what the chief's errands read as they run on harness
// id, which is every agent's text, another company's agents' too; "" where attn
// says nothing of it.
func ErrandsGoTo(id string) string {
	w := HarnessWordsOf(id)
	if w.Facts.ErrandsTo == "" {
		return ""
	}
	return "on " + w.Word + ": what they read, " + HarnessWord(HarnessClaude) + " agents' text included, goes to " + w.Facts.ErrandsTo
}

// NoneInstalledWords says that no harness attn runs is installed, naming the
// commands of those it runs, ids.
func NoneInstalledWords(ids []string) string {
	commands := make([]string, len(ids))
	for i, id := range ids {
		commands[i] = cmp.Or(HarnessWordsOf(id).Command, id)
	}
	return "no coding agent found here: attn shows " + strings.Join(commands, ", ") + " once one is installed"
}

// DefaultHarnessOf is the harness a run starts on where neither it nor
// config.yaml says: the first of ids, those attn runs in its order (Claude's
// first), that attn starts and that there says is installed; Claude for none.
func DefaultHarnessOf(ids []string, there func(id string) bool) string {
	for _, id := range ids {
		if !HarnessFactsOf(id).Watched && there(id) {
			return id
		}
	}
	return HarnessClaude
}

// WatchedWords says why attn starts no agent of harness id, one it only
// watches; "" for one it starts.
func WatchedWords(id string) string {
	w := HarnessWordsOf(id)
	if !w.Facts.Watched {
		return ""
	}
	return "attn doesn't start " + w.Word + " yet; run " + w.Command + " in a terminal, and it is on the board"
}

// LocalOnlyWords says why attn starts no agent of harness id on a host, one it
// starts on this Mac alone; "" for any other.
func LocalOnlyWords(id string) string {
	w := HarnessWordsOf(id)
	if !w.Facts.LocalOnly {
		return ""
	}
	return "attn doesn't start " + w.Word + " on a host yet"
}

// OffersHooks reports whether attn offers its hooks as one of the harness's
// agents starts on a host, which goes on without them after a no: attn sees it
// without them, and they are a plugin, or run once you trust them there. Claude's
// go in as the host is added, and no OpenCode starts there without its plugin.
func (f HarnessFacts) OffersHooks() bool { return f.Polled && (f.Plugin || f.HooksTrusted) }

// HooksWord is what attn's hooks in the harness are called.
func (f HarnessFacts) HooksWord() string { return f.Agree("plugin", "hooks") }

// Agree returns the word that goes with HooksWord in a sentence: one with a
// plugin, many with hooks, as isn't or aren't, it or them.
func (f HarnessFacts) Agree(one, many string) string {
	if f.Plugin {
		return one
	}
	return many
}

// NewCommand is the attn new that asks for r on its host, less the harness's
// arguments.
func (r RunRequest) NewCommand() string {
	words := []string{"attn", "new", "--host", shellQuote(r.Host), "--harness", shellQuote(r.Harness), "--dir", shellQuote(r.Dir)}
	if r.Hooks {
		words = append(words, "--hooks")
	}
	return strings.Join(words, " ")
}

// Command is the shell command that does r by hand in a terminal, as attn
// would, with the command of r's harness (Claude's where it names none). For a
// harness whose command attn doesn't know it is the cd alone.
func (r RunRequest) Command() string {
	cd, h := "cd "+shellQuote(r.Dir), HarnessWordsOf(r.Harness)
	if h.Command == "" {
		return cd
	}
	words := make([]string, 0, 2+len(r.Args))
	words = append(words, h.Command)
	if h.Alone != "" && !slices.Contains(r.Args, h.Alone) {
		words = append(words, h.Alone)
	}
	for _, a := range r.Args {
		words = append(words, shellQuote(a))
	}
	return cd + " && " + strings.Join(words, " ")
}
