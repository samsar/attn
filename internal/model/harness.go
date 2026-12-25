package model

import (
	"regexp"
	"slices"
	"strings"
	"time"
)

// HarnessWords is what attn's words and commands need to know of one
// harness, beyond what its adapter does. An empty field is something the
// harness doesn't do, or attn doesn't know: attn leaves it out or says so
// plainly, never in another harness's words.
type HarnessWords struct {
	// ID is the harness's id, and Word names it in a sentence.
	ID, Word string
	// Command is its executable as you type it, which needn't be its id.
	Command string
	// Site is where it says how to install it.
	Site string
	// Resume and Begin go between Command and a conversation's id, an
	// option or a subcommand: Resume resumes the conversation, Begin begins
	// one under that id. The same words in both do either, as the id is
	// known or not.
	Resume, Begin string
	// Alone is the option that has it run a session in its own process, as attn
	// has it, where it would otherwise use a server its sessions share.
	Alone string
	// Next is what begins the next conversation in a running session.
	Next string
	// Shows says that a session is there to be seen, after Word: "shows it"
	// unless given.
	Shows string
	// Unseen says that a session isn't there to be seen yet, after Word:
	// "hasn't shown it yet" unless given.
	Unseen string
	// Background says that a session runs with no terminal showing it, after
	// the agent's name; Unshown says so as a sentence. Attach goes before
	// such a session's job id to show it in a terminal, and Lists is the
	// command that lists them.
	Background, Unshown, Attach, Lists string
	// Served says one server of its own can serve its sessions, with no process
	// each: Resume shows one no terminal does, in its folder.
	Served bool
	// PrintsResume says it prints the command that resumes its conversation
	// as it ends.
	PrintsResume bool
	// LeavesModes says that ended by a signal, as a move ends it, it leaves on
	// what it set of its terminal (a screen of its own, the mouse, how keys and
	// pastes come), so that you run reset there.
	LeavesModes bool
	// Unwritten is why a conversation in progress may have no transcript yet.
	Unwritten string
	// Cuts says what became of a transcript once what was read of it no
	// longer fits, and what may have done it.
	Cuts string
	// NoVersion is why a run doesn't say its version.
	NoVersion string
	// HooksIn is where attn's hooks go in it: Word unless given.
	HooksIn string
	// Commands is how it takes a prompt that begins with ! or /, after Word.
	Commands string
	// NoReply is why attn doesn't reply to its agents; empty for one attn
	// replies to, and for one it gives no reason for.
	NoReply string
	// UsageNotes are what stats_usage says of its account's samples: what
	// fits any harness's unless given.
	UsageNotes []string
	// ExitWait is how long it may take to exit once attn ends it, given the
	// environment it began in as far as attn knows.
	ExitWait func(env []string) time.Duration
	// Facts are what attn does by a kind of harness, whatever its words.
	Facts HarnessFacts
}

// Harnesses is the one table of what attn says and types for each harness
// it runs. HarnessWordsOf looks one up.
var Harnesses = []HarnessWords{
	{
		ID: HarnessClaude, Word: "Claude", Command: "claude", Site: "https://code.claude.com/docs/en/setup",
		Resume: "--resume", Begin: "--session-id", Next: "/clear, a resume or a rollover", Shows: "lists it", Unseen: "hasn't listed it yet",
		Background: "runs in Claude's background, and no terminal attn can find shows it",
		Unshown:    "Claude runs it in the background, and no terminal attn can find shows it",
		Attach:     "claude attach", Lists: "claude agents", PrintsResume: true,
		Unwritten: "Claude writes it from the conversation's first message",
		Cuts:      "the transcript was replaced or cut short (a /clear?)",
		NoVersion: "Claude's session registry doesn't say",
		HooksIn:   "Claude's settings", Commands: "takes as a shell command or a slash command",
		UsageNotes: []string{
			"attn keeps a sample each time Claude fetches the numbers (every 10 minutes while a board is open or errands are due, and when the user runs /usage): none from before attn kept them, and none while nothing fetched them.",
			"One account: the Claude config directory attn follows.",
		},
		ExitWait: claudeExitWait,
		Facts: HarnessFacts{
			Polled: true, Errands: true,
			SignIn: "claude auth login", SignInHow: "Open the link in your browser, then paste the code it gives you here.",
			Install: "install Claude Code",
		},
	},
	{
		ID: HarnessOpenCode, Word: "OpenCode", Command: "opencode", Site: "https://opencode.ai",
		Resume: "--session", Begin: "--session",
		Background: "is in no TUI attn can find",
		Unshown:    "attn found no TUI showing it", Served: true,
		Cuts:     "the transcript was cut short (a revert?), or more changed than attn reads at once",
		NoReply:  "OpenCode takes a reply only on its command line, where other processes and its log would read it",
		ExitWait: func([]string) time.Duration { return openCodeExitWait },
		Facts: HarnessFacts{
			Plugin: true, Accounts: true,
			SignIn: "opencode auth login", SignInHow: "OpenCode asks which account to connect, then how.",
			Install: "install it there",
		},
	},
	{
		ID: HarnessCodex, Word: "Codex", Command: "codex", Site: "https://github.com/openai/codex",
		Resume: "resume", Alone: "--no-daemon", Next: "/new, a resume or a fork", Served: true, LeavesModes: true,
		Unwritten: "Codex writes it from the conversation's first prompt",
		Cuts:      "the transcript was cut short (a revert?)",
		HooksIn:   "Codex's hooks.json",
		UsageNotes: []string{
			"attn keeps a sample each time it has new numbers: as a turn's answer brings Codex some, a minute apart at least while they barely move, and every 10 minutes while a board is open or errands are due. " +
				"None from before attn kept them, and none while nothing brought any.",
			"One account: the Codex home attn follows, whoever is signed in there.",
		},
		ExitWait: func([]string) time.Duration { return codexExitWait },
		Facts: HarnessFacts{
			Polled: true, Unplaced: true, HooksTrusted: true, SignInEnds: true, Queues: true, Errands: true, ErrandsTo: "OpenAI",
			SignIn:    "codex login --device-auth",
			SignInHow: "Open the link in a browser on any machine and type the code there: it is good for 15 minutes.",
			Install:   "install Codex",
		},
	},
	{
		ID: HarnessAntigravity, Word: "Antigravity", Command: "agy", Site: "https://antigravity.google/cli",
		Resume: "--conversation", Alone: "--no-server", Next: "/clear, a resume or a fork",
		Cuts:    "the transcript was cut short (a /rewind?)",
		NoReply: "a reply typed as it asks for your approval would give it",
		UsageNotes: []string{
			"attn keeps a sample each time it has agy ask for the numbers, every 10 minutes while a board is open or errands are due: none from before attn kept them, and none while nothing asked.",
			"One account: the Antigravity home attn follows, whoever is signed in there.",
		},
		ExitWait: func([]string) time.Duration { return antigravityExitWait },
		Facts: HarnessFacts{
			Polled: true, Plugin: true, IDAtPrompt: true, OneProcess: true,
			SignInEnds: true, SignInMayEnd: true, SignIn: "agy login --no-browser",
			SignInHow: "Open the link in your browser, then paste the code it gives you here.", Install: "install Antigravity's CLI",
			// Until a waiting step in agy's records stands over a hook's word:
			// a turn's end could hide an approval that still waits. Without this
			// line attn install hooks puts them in.
			HooksHeld: "it goes by Antigravity's own records",
		},
	},
}

// HarnessWordsOf returns the table's entry for harness id, Claude's when id
// is empty. For an id it doesn't hold, the words are neutral and name the id,
// and there are no commands.
func HarnessWordsOf(id string) HarnessWords {
	if id == "" {
		id = HarnessClaude
	}
	w := HarnessWords{ID: id, Word: id}
	if i := slices.IndexFunc(Harnesses, func(h HarnessWords) bool { return h.ID == id }); i >= 0 {
		w = Harnesses[i]
	}
	if w.Shows == "" {
		w.Shows = "shows it"
	}
	if w.Unseen == "" {
		w.Unseen = "hasn't shown it yet"
	}
	if w.Background == "" {
		w.Background = "runs in the background, and no terminal attn can find shows it"
	}
	if w.Unshown == "" {
		w.Unshown = "it runs in the background, and no terminal attn can find shows it"
	}
	if w.Cuts == "" {
		w.Cuts = "the transcript was replaced or cut short"
	}
	if w.HooksIn == "" {
		w.HooksIn = w.Word
	}
	if w.Commands == "" {
		w.Commands = "may take as a command"
	}
	if w.ExitWait == nil {
		w.ExitWait = func([]string) time.Duration { return unknownExitWait }
	}
	return w
}

// A is w's Word with its article: a Claude, an OpenCode.
func (w HarnessWords) A() string {
	if strings.ContainsAny(w.Word[:min(1, len(w.Word))], "AEIOUaeiou") {
		return "an " + w.Word
	}
	return "a " + w.Word
}

// InDaemon is why attn neither replies to, restarts nor moves a session that a
// shared server of w's harness runs, where it hosts none there, and what to do.
func (w HarnessWords) InDaemon() string {
	return w.Word + "'s daemon runs it: quit it there, and once it has ended here, u resumes it in attn's tmux"
}

// ResumeCommand is the command that resumes a conversation, less its id, or
// "" when attn doesn't know it.
func (w HarnessWords) ResumeCommand() string {
	if w.Command == "" || w.Resume == "" {
		return ""
	}
	return w.Command + " " + w.Resume
}

// ByHand is the ResumeCommand that attn tells you to run yourself, or "" where it tells
// you none: where it doesn't know it, and for a harness that has a conversation in one
// process at a time (HarnessFacts.OneProcess), whose command would open it without a
// look at whether it is open already.
func (w HarnessWords) ByHand() string {
	if w.Facts.OneProcess {
		return ""
	}
	return w.ResumeCommand()
}

// SeeWhy ends a sentence on a run of w in dir that exited at once with the
// command that shows why: the one that resumed session, or began it afresh.
// It is "" when attn doesn't know the command, or doesn't say it (ByHand).
func (w HarnessWords) SeeWhy(dir, session string, fresh bool) string {
	r := RunRequest{Harness: w.ID, Dir: dir}
	switch {
	case w.Command == "", !fresh && w.ByHand() == "":
		return ""
	case !fresh && w.Alone != "":
		r.Args = []string{w.Resume, session, w.Alone}
	case !fresh:
		r.Args = []string{w.Resume, session}
	case w.Begin != "":
		r.Args = []string{w.Begin, session}
	}
	return "; to see why, run this in a terminal: " + r.Command()
}

// WhyNoReply is why attn replies to none of w's agents, name being the node's
// name for the harness.
func (w HarnessWords) WhyNoReply(name string) string {
	why := "attn doesn't reply to " + name + " agents yet: "
	if w.NoReply != "" {
		why += w.NoReply + "; "
	}
	return why + "reply in its own window"
}

// jobShape is the shape of a background session's id, as Claude's API
// documents it; anything else counts as none.
var jobShape = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Opening is the command that opens a session no terminal shows, or lists it:
// Does says which ("opens", "lists"). Folder is where it must run, "" for
// anywhere.
type Opening struct {
	Command, Does, Folder string
}

// OpensUnshown is what opens a, a session that runs in the background with no
// terminal showing it: by its job id, or, without one, what lists it; zero
// when attn knows no such command. An agent attn hosts runs in attn's tmux,
// which attach opens, whatever serves others of its harness.
func (w HarnessWords) OpensUnshown(a Agent) Opening {
	switch {
	case a.Hosted():
		return Opening{}
	case w.Attach != "" && jobShape.MatchString(a.Job):
		return Opening{Command: w.Attach + " " + a.Job, Does: "opens"}
	case w.Lists != "":
		return Opening{Command: w.Lists, Does: "lists"}
	case w.Served && a.SessionID != "":
		return Opening{Command: w.ResumeCommand() + " " + a.SessionID, Does: "opens", Folder: a.Cwd}
	}
	return Opening{}
}
