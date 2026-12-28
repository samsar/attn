package model

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// HostLocal names the daemon's own machine; every other host is named in
// config.yaml's hosts:.
const HostLocal = "local"

// Remote reports whether a runs on a host other than this Mac.
func (a Agent) Remote() bool { return a.Host != "" && a.Host != HostLocal }

// HostKind is how attn reaches a host's node.
type HostKind string

const (
	// HostKindLocal is the daemon's own node, in its process.
	HostKindLocal HostKind = "local"
	// HostKindExec is a node reached by running config.yaml's exec:
	// command, whose stdin and stdout reach attn node dial-stdio there.
	HostKindExec HostKind = "exec"
	// HostKindSSH is a node attn put on a host it reaches by ssh, as
	// config.yaml's ssh: names it, and keeps at this Mac's build.
	HostKindSSH HostKind = "ssh"
	// HostKindNone is a host attn has no way into yet: one of a provider
	// this build lacks.
	HostKindNone HostKind = "none"
)

// MachineState is a provider's machine as its provider last said.
type MachineState string

const (
	MachineRunning  MachineState = "running"
	MachineStarting MachineState = "starting"
	MachineAsleep   MachineState = "asleep"
	MachineStopped  MachineState = "stopped"
	// MachineMissing: its provider lists it no more.
	MachineMissing MachineState = "missing"
	MachineError   MachineState = "error"
	// MachineUnknown: its provider hasn't said, or said a state attn
	// doesn't know.
	MachineUnknown MachineState = "unknown"
)

// Known reports whether s is one of the states attn knows.
func (s MachineState) Known() bool {
	switch s {
	case MachineRunning, MachineStarting, MachineAsleep, MachineStopped, MachineMissing, MachineError, MachineUnknown:
		return true
	}
	return false
}

// UnmarshalText reads a state attn doesn't know, from a newer provider or
// daemon, as unknown.
func (s *MachineState) UnmarshalText(text []byte) error {
	*s = MachineState(text)
	if !s.Known() {
		*s = MachineUnknown
	}
	return nil
}

// HostState is how a host's node is answering.
type HostState string

const (
	// HostConnecting: not yet reached since the daemon started.
	HostConnecting HostState = "connecting"
	HostConnected  HostState = "connected"
	// HostOffline: its node doesn't answer now. Its agents show since
	// when, and are never marked ended.
	HostOffline HostState = "offline"
	// HostRefused: its node answers but attn won't use it: another attn
	// build, or a node another host already reaches.
	HostRefused HostState = "refused"
	// HostUpgrading: attn is putting this Mac's build on an ssh host. Its
	// agents show offline meanwhile.
	HostUpgrading HostState = "upgrading"
)

// Host is one entry of GET /v1/hosts.
type Host struct {
	// Name is the host's name in config.yaml, or local.
	Name  string    `json:"name"`
	Kind  HostKind  `json:"kind"`
	State HostState `json:"state"`
	// Why says why it isn't connected.
	Since time.Time `json:"since,omitzero"`
	Why   string    `json:"why,omitempty"`
	// NeedsLogin says it isn't connected as ssh can't log in there by
	// itself: attn host login has ssh ask you, in a terminal.
	NeedsLogin bool `json:"needs_login,omitempty"`
	// TooManyKeys says, beside NeedsLogin, that ssh offers it more keys than
	// it allows: attn host login --no-keys offers none, so it asks you.
	TooManyKeys bool `json:"too_many_keys,omitempty"`
	// KeyChanged says it isn't connected as ssh refuses its host key, another
	// than the one you trust: attn host key shows both, and replaces it.
	KeyChanged bool `json:"key_changed,omitempty"`
	// Node is what its last handshake said; absent before any.
	Node *HostNode `json:"node,omitempty"`
	// Gap is the last gap in what attn read of the node's log, kept until
	// the next gap or a daemon restart.
	Gap *HostGap `json:"gap,omitempty"`
	// SSH is an ssh host's destination, as config.yaml gives it. A provider
	// host's is never shown: a reach may hold a credential.
	SSH string `json:"ssh,omitempty"`
	// Provider and Machine are a provider host's provider and its name for
	// the machine, MachineState the machine's state as it last said, and
	// MachineSince since when, by the Mac's clock: the first answer that
	// gave that state, zero before any. All four are empty for every other
	// host.
	Provider     string       `json:"provider,omitempty"`
	Machine      string       `json:"machine,omitempty"`
	MachineState MachineState `json:"machine_state,omitempty"`
	MachineSince time.Time    `json:"machine_since,omitzero"`
	// LeftS is the seconds until the provider pauses, stops or ends the
	// machine by itself, absent where it names no such time.
	LeftS int64 `json:"left_s,omitempty"`
	// Location is where a provider host's machine is, in its provider's
	// words (box (lon)), and MachineKind what kind it is (standalone);
	// Ours says this attn made it; MachineWhy is the provider's words on
	// its state; MachineUnlisted says its provider's lists don't name its
	// machine, whose state attn doesn't know; ProviderFailing why its
	// provider isn't answering, while attn holds its hosts for it. Each is
	// absent for any other host.
	Location        string `json:"location,omitempty"`
	MachineKind     string `json:"machine_kind,omitempty"`
	Ours            bool   `json:"ours,omitempty"`
	MachineWhy      string `json:"machine_why,omitempty"`
	MachineUnlisted bool   `json:"machine_unlisted,omitempty"`
	ProviderFailing string `json:"provider_failing,omitempty"`
	// Kept and Tmux are what the node's last handshake said of how it runs.
	Kept *HostKept `json:"kept,omitempty"`
	Tmux *HostTmux `json:"tmux,omitempty"`
	// Upgrade is attn putting this Mac's build on the host: under way while
	// the host is upgrading, else the last that failed.
	Upgrade *HostUpgrade `json:"upgrade,omitempty"`
	// Home is the host's user's home folder, as its node's handshake says,
	// where a new agent there starts by default.
	Home string `json:"home,omitempty"`
	// Harnesses is each harness there as its node last said, while it
	// answers.
	Harnesses []HostHarness `json:"harnesses,omitempty"`
}

// HostHarness is a harness on a host as its node says: its id and name,
// its version, and its running server's where its sessions live in one,
// whether it is signed in and how (absent where the node can't tell), and
// whether attn's hooks run there. Missing says it isn't installed there: not
// on the login PATH.
type HostHarness struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Missing       bool   `json:"missing,omitempty"`
	Version       string `json:"version,omitempty"`
	ServerVersion string `json:"server_version,omitempty"`
	SignedIn      *bool  `json:"signed_in,omitempty"`
	Method        string `json:"method,omitempty"`
	// Accounts is which accounts are connected, for a harness that works
	// through any it is given (OpenCode); absent for any other, or unknown.
	// SignedIn then says whether it has a model to run, which it may with
	// none connected.
	Accounts *HostAccounts `json:"accounts,omitempty"`
	Hooks    bool          `json:"hooks"`
	// HooksWaiting is what you do before the harness runs attn's hooks, which
	// are in it (Hooks is false until then); "" for any other.
	HooksWaiting string `json:"hooks_waiting,omitempty"`
	// HooksUnsure is why nothing tells that the harness runs attn's hooks, which
	// are in it (Hooks is false then too); "" for any other.
	HooksUnsure string `json:"hooks_unsure,omitempty"`
}

// HostAccounts is the accounts a harness on a host has connected: how many,
// and to what (anthropic, openai), nothing naming one.
type HostAccounts struct {
	Count int      `json:"count"`
	To    []string `json:"to,omitempty"`
}

// Words says how many accounts are connected, and to what: 2 accounts
// connected (anthropic, openai), or no account connected.
func (a HostAccounts) Words() string {
	words := "no account connected"
	switch {
	case a.Count == 1:
		words = "1 account connected"
	case a.Count > 1:
		words = fmt.Sprintf("%d accounts connected", a.Count)
	}
	if len(a.To) > 0 {
		words += " (" + strings.Join(a.To, ", ") + ")"
	}
	return words
}

// Harness is what the host's node says of harness id; false where it runs
// none.
func (h Host) Harness(id string) (HostHarness, bool) {
	i := slices.IndexFunc(h.Harnesses, func(hh HostHarness) bool { return hh.ID == id })
	if i < 0 {
		return HostHarness{}, false
	}
	return h.Harnesses[i], true
}

// Replacing reports that a start of the harness there replaces its running
// server, and with which version.
func (hh HostHarness) Replacing() (ServerReplaced, bool) {
	return replacing(hh.Version, hh.ServerVersion)
}

// SignedIn reports whether harness id there says it is signed in, and
// SignedOut whether it says it isn't; an answer the node couldn't read, or
// none, is neither.
func (h Host) SignedIn(id string) bool { return h.signedIn(id, true) }

func (h Host) SignedOut(id string) bool { return h.signedIn(id, false) }

func (h Host) signedIn(id string, says bool) bool {
	return slices.ContainsFunc(h.Harnesses, func(hh HostHarness) bool { return hh.ID == id && hh.SignedIn != nil && *hh.SignedIn == says })
}

// Ways a node is kept running.
const (
	// KeptBySystemd: a transient systemd user unit restarts it if it fails.
	KeptBySystemd = "systemd"
	// KeptDetached: it runs in a session of its own until it stops or the
	// machine does; the next dial starts it again.
	KeptDetached = "detached"
)

// HostKept is how a node is kept running: By is KeptBySystemd, with the
// unit, or KeptDetached.
type HostKept struct {
	By   string `json:"by"`
	Unit string `json:"unit,omitempty"`
}

// HostTmux is the tmux a node's runtime found: its version, empty for
// none, and whether attn starts agents with it, else Why not. Own is set
// where it is attn's own, to what is wrong with the system's: the system's
// 3.4 is too old.
type HostTmux struct {
	Version string `json:"version,omitempty"`
	Starts  bool   `json:"starts"`
	Why     string `json:"why,omitempty"`
	Own     string `json:"own,omitempty"`
}

// HostUpgrade is attn putting a build on a host: the build it goes to (a
// version and short commit), the step under way or that failed, since
// when, and Failed, why it failed; empty while it runs.
type HostUpgrade struct {
	To     string    `json:"to"`
	Step   string    `json:"step"`
	Since  time.Time `json:"since"`
	Failed string    `json:"failed,omitempty"`
}

// HostGap is a stretch of a host's log attn couldn't read, by the host's
// clock. Records is 0 when the node can't count them. Why is the log
// over its cap, restarted, a failed write there, or a skipped record.
type HostGap struct {
	From    time.Time `json:"from,omitzero"`
	To      time.Time `json:"to,omitzero"`
	Records int       `json:"records,omitempty"`
	Why     string    `json:"why"`
}

// HostNode is a host's node as its handshake says. Hash is the SHA-256 of
// its executable; SkewMS is its clock's offset from this Mac's, positive
// when ahead.
type HostNode struct {
	ID      string `json:"id"`
	Machine string `json:"machine"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Hash    string `json:"hash,omitempty"`
	SkewMS  int64  `json:"skew_ms"`
}

// Hosts is GET /v1/hosts, local first, and the machines attn made that
// none of them holds.
type Hosts struct {
	Hosts []Host        `json:"hosts"`
	Kept  []KeptMachine `json:"kept,omitempty"`
}

// KeptMachine is a provider's machine this attn made that no host holds,
// as a put that failed or was cut off leaves it: it may be billing with
// nothing else pointing at it. Name is the host it was made for, "" where
// its id doesn't say; the rest is as its provider last said.
type KeptMachine struct {
	Provider string       `json:"provider"`
	Machine  string       `json:"machine"`
	Name     string       `json:"name,omitempty"`
	State    MachineState `json:"state"`
	Location string       `json:"location,omitempty"`
	Kind     string       `json:"kind,omitempty"`
}

// HostForgotten is POST /v1/hosts/{name}/forget's answer: the host whose
// machine is gone, and how many of its agents ended.
type HostForgotten struct {
	Host  string `json:"host"`
	Ended int    `json:"ended"`
}

// The problems of the routes on a host's machine, which clients branch on.
const (
	// ProblemNoReach: a provider host attn has no way into now: its
	// provider hasn't said, or its machine isn't running.
	ProblemNoReach = "urn:attn:problem:no-reach"
	// ProblemNotAMachine: a host reached as config.yaml's ssh: or exec:
	// says, not a provider's machine.
	ProblemNotAMachine = "urn:attn:problem:not-a-machine"
	// ProblemNotMissing: a host forgotten whose machine isn't missing.
	ProblemNotMissing = "urn:attn:problem:not-missing"
)

// The words a host's state, node and log say, the same in attn host list
// and the board's Hosts view.

// StateWords is how h's node is answering: connected, connecting, offline
// since 15:04:05, refused or upgrading.
func (h Host) StateWords() string {
	switch h.State {
	case HostConnected:
		return "connected"
	case HostConnecting:
		return "connecting"
	case HostOffline:
		return "offline since " + h.Since.Local().Format(time.TimeOnly)
	case HostRefused:
		return "refused"
	case HostUpgrading:
		return "upgrading"
	}
	return string(h.State)
}

// MachineShown reports whether h's state is its machine's: a provider
// host whose machine, as its provider last said, isn't running.
func (h Host) MachineShown() bool {
	return h.Provider != "" && h.MachineState != "" && h.MachineState != MachineRunning
}

// MachineStateWords is h's machine's state and for how long by now, as
// the hosts' STATE says it: asleep 1h.
func (h Host) MachineStateWords(now time.Time) string {
	if h.MachineSince.IsZero() {
		return string(h.MachineState)
	}
	return string(h.MachineState) + " " + FormatSince(now.Sub(h.MachineSince))
}

// MachineSinceWords is h's machine's state and since when: asleep since
// 10:42.
func (h Host) MachineSinceWords() string {
	if h.MachineSince.IsZero() {
		return string(h.MachineState)
	}
	return string(h.MachineState) + " since " + h.MachineSince.Local().Format("15:04")
}

// MachineWords is where a provider host's machine is and what it is: exe
// sb1-3fa9c2 (lon) · standalone · attn's; "" for any other host.
func (h Host) MachineWords() string {
	if h.Provider == "" {
		return ""
	}
	location := h.Location
	if location == "" {
		location = h.Machine
	}
	words := []string{h.Provider + " " + location}
	if h.MachineKind != "" {
		words = append(words, h.MachineKind)
	}
	if h.Ours {
		words = append(words, "attn's")
	}
	return strings.Join(words, " · ")
}

// ProviderExe is exe.dev, as config.yaml's provider: names it.
const ProviderExe = "exe"

// RemovalWords is how a provider's machine is removed without attn: ssh
// exe.dev rm sb3-3fa9c2 removes it.
func RemovalWords(provider, machine string) string {
	if provider == ProviderExe {
		return "ssh exe.dev rm " + machine + " removes it"
	}
	return provider + "'s own tools remove it"
}

// Words says k, and both ways on: exe keeps sb3-3fa9c2 (lon), which attn
// made and no host holds: attn host new sb3 exe goes on with it, or ssh
// exe.dev rm sb3-3fa9c2 removes it.
func (k KeptMachine) Words() string {
	goesOn := "attn host new " + k.Name + " " + k.Provider + " goes on with it"
	if k.Name == "" {
		goesOn = "attn host add <name> " + k.Provider + " " + k.Machine + " holds it"
	}
	return fmt.Sprintf("%s keeps %s, which attn made and no host holds: %s, or %s", k.Provider, cmp.Or(k.Location, k.Machine), goesOn,
		RemovalWords(k.Provider, k.Machine))
}

// Words says how a node is kept running: kept by systemd
// (attn-node.service), or kept detached.
func (k HostKept) Words() string {
	if k.By == KeptBySystemd {
		return "kept by systemd (" + k.Unit + ")"
	}
	return "kept " + k.By
}

// Words describes a gap in what attn read of a host's log: a gap from
// 10:01:02 to 10:03:04, 12 records: why.
func (g HostGap) Words() string {
	words := "a gap"
	switch {
	case !g.From.IsZero() && !g.To.IsZero():
		words += " from " + g.From.Local().Format(time.TimeOnly) + " to " + g.To.Local().Format(time.TimeOnly)
	case !g.To.IsZero():
		words += " until " + g.To.Local().Format(time.TimeOnly)
	}
	if g.Records > 0 {
		words += fmt.Sprintf(", %d records", g.Records)
	}
	return words + ": " + g.Why
}

// Build is the node's build as attn names one: its version and short
// commit, v0.9.0 (d2d4c1f).
func (n HostNode) Build() string {
	commit := n.Commit
	if len(commit) > 7 {
		commit = commit[:7]
	}
	return n.Version + " (" + commit + ")"
}

// Skew is the node's clock against this Mac's.
func (n HostNode) Skew() time.Duration { return time.Duration(n.SkewMS) * time.Millisecond }

// SkewWords says how far a clock is from this Mac's: in step (within a
// tenth of a second), or 1.2s ahead or behind.
func SkewWords(skew time.Duration) string {
	if skew.Abs() < 100*time.Millisecond {
		return "in step"
	}
	words := skew.Abs().Round(100 * time.Millisecond).String()
	if skew > 0 {
		return words + " ahead"
	}
	return words + " behind"
}

// Words says a host's harness: its name and version, and whether it is
// signed in, Claude Code 2.1.322 · signed in (claude.ai), or not, with the
// command that signs it in on host; for one that works through any account,
// how many are connected: OpenCode 2.6.7 · no account connected. What the
// node couldn't read goes unsaid.
func (hh HostHarness) Words(host string) string {
	words := strings.TrimSpace(hh.Name + " " + hh.Version)
	switch {
	case hh.Missing:
		return hh.Name + " · not installed"
	case hh.Accounts != nil && hh.NoModel():
		words += " · " + hh.Accounts.Words() + ", and no model to run: " + SignInCommand(host, hh.ID)
	case hh.Accounts != nil:
		words += " · " + hh.Accounts.Words()
	case hh.SignedIn == nil:
	case *hh.SignedIn && hh.Method != "":
		words += " · signed in (" + hh.Method + ")"
	case *hh.SignedIn:
		words += " · signed in"
	default:
		words += " · not signed in: " + SignInCommand(host, hh.ID)
	}
	return words
}

// HooksWords says how attn's hooks, or its plugin, stand in hh, a harness on h,
// and what puts them there where a start of one of its agents doesn't.
func (h Host) HooksWords(hh HostHarness) string {
	facts := HarnessFactsOf(hh.ID)
	what := "attn's " + facts.HooksWord()
	switch {
	case hh.HooksWaiting != "" && !hh.Hooks:
		return HooksWaitingWords(hh.ID, hh.HooksWaiting)
	case hh.HooksUnsure != "" && !hh.Hooks:
		return what + " there, but " + hh.HooksUnsure
	case facts.Polled && facts.Plugin && !hh.Hooks && h.Kind == HostKindLocal:
		return what + " not there: attn install hooks puts it there"
	case facts.Polled && hh.Hooks:
		return what + " there"
	case facts.Polled && h.Kind == HostKindLocal:
		return what + " not there: attn install hooks puts them there"
	case facts.OffersHooks():
		return what + facts.Agree(" goes", " go") + " in as an agent starts"
	case facts.Polled && h.Kind == HostKindExec:
		return what + " not there: attn install hooks, run there in its node's home, puts them there"
	case facts.Polled:
		return what + " not there: attn host add " + h.Name + " --hooks puts them there"
	case hh.Hooks:
		return what + " in it"
	case facts.Plugin:
		return what + " goes in as an agent starts"
	}
	return what + " go in as an agent starts"
}

// HooksWaitingWords says that attn's hooks are in harness id and don't run
// until you do waiting.
func HooksWaitingWords(id, waiting string) string {
	if HarnessFactsOf(id).Plugin {
		return "attn's plugin in it waits for you: " + waiting
	}
	return "attn's hooks in it wait for you: " + waiting
}

// LacksHooks reports whether a start of the harness there puts attn's hooks in
// it first: they aren't in it, and its agents report by them alone, or attn
// offers them then (OffersHooks). Hooks that wait for you are in it.
func (hh HostHarness) LacksHooks() bool {
	facts := HarnessFactsOf(hh.ID)
	return (!facts.Polled || facts.OffersHooks()) && !hh.Missing && !hh.Hooks && hh.HooksWaiting == "" && hh.HooksUnsure == ""
}

// MissingWords says the harness isn't installed on host, and where it says how
// to: OpenCode isn't on box's login PATH: install it there
// (https://opencode.ai).
func (hh HostHarness) MissingWords(host string) string {
	words := fmt.Sprintf("%s isn't on %s's login PATH: install it there", hh.Name, host)
	if site := HarnessSite(hh.ID); site != "" {
		words += " (" + site + ")"
	}
	return words
}

// NoModel reports whether the harness said it has nothing to run on: it
// isn't signed in, or has no account and no model of its own.
func (hh HostHarness) NoModel() bool { return hh.SignedIn != nil && !*hh.SignedIn }

// SignInCommand is what signs harness in on host, in a terminal: attn host
// signin box, which signs in SignInDefault, or names another.
func SignInCommand(host, harness string) string {
	command := "attn host signin " + host
	if harness != SignInDefault {
		command += " --harness " + harness
	}
	return command
}

// Words says what the node makes of the tmux there.
func (t HostTmux) Words() string {
	switch {
	case t.Starts && t.Own != "":
		return "tmux " + t.Version + ", attn's own: " + t.Own
	case t.Starts:
		return "tmux " + t.Version + " there"
	case t.Version != "":
		return "tmux " + t.Version + " there is " + t.Why
	}
	return "tmux there: " + t.Why
}

// ReachFindings is how attn reaches h from this Mac, as attn doctor --host
// says it: its connection, its node's build against this Mac's (version and
// commit), how it is kept, and the last gap in its log.
func (h Host) ReachFindings(version, commit string) []Finding {
	reach := Finding{Verdict: VerdictFail, Topic: "connection", Text: fmt.Sprintf("%s %s%s: %s", h.Name, h.StateWords(), h.reachedBy(), h.Why)}
	switch h.State {
	case HostConnected:
		reach = Finding{Verdict: VerdictPass, Topic: "connection", Text: h.Name + " connected" + h.reachedBy()}
	case HostConnecting, HostUpgrading:
		reach.Verdict = VerdictWarn
	case HostOffline, HostRefused:
	}
	out := []Finding{reach}
	if n := h.Node; n != nil {
		build := fmt.Sprintf("attn %s there, sha256 %.16s", n.Build(), n.Hash)
		if n.Version == version && n.Commit == commit {
			out = append(out, Finding{Verdict: VerdictPass, Topic: "build", Text: build + ", this machine's build"})
		} else {
			out = append(out, Finding{Verdict: VerdictWarn, Topic: "build", Text: build + ", not this machine's " + HostNode{Version: version, Commit: commit}.Build()})
		}
	}
	if h.Kept != nil {
		out = append(out, Finding{Verdict: VerdictPass, Topic: "kept", Text: h.Kept.Words()})
	}
	if h.Gap != nil {
		out = append(out, Finding{Verdict: VerdictWarn, Topic: "gap", Text: h.Gap.Words()})
	}
	return out
}

// HarnessFinding is hh, a harness on h, as attn's doctors say it: its version
// and sign-in or accounts, and whether attn's hooks run there. One that needs
// a sign-in and has none fails, or warns where attn leaves its sign-in to you
// (SignInEnds) and another harness there can run; hooks that wait for you, or
// may not run, warn, as none does where attn puts them in only at attn host
// add; a harness that isn't there, has no account or gets its hooks as an agent
// starts is nothing to fix.
func (h Host) HarnessFinding(hh HostHarness) Finding {
	text, verdict, facts := hh.Words(h.Name), VerdictPass, HarnessFactsOf(hh.ID)
	if !hh.Missing {
		text += " · " + h.HooksWords(hh)
		if atAdd := facts.Polled && !facts.OffersHooks(); !hh.Hooks && (atAdd || hh.HooksWaiting != "" || hh.HooksUnsure != "") {
			verdict = VerdictWarn
		}
	}
	switch {
	case !hh.NoModel():
	case facts.Accounts, h.LeavesSignIn(hh):
		verdict = VerdictWarn
	default:
		verdict = VerdictFail
	}
	return Finding{Verdict: verdict, Topic: hh.ID, Text: text}
}

// LeavesSignIn reports whether hh, a harness on h that isn't signed in, may be
// one you don't use there: attn leaves its sign-in to you (SignInEnds), and
// another harness there can run.
func (h Host) LeavesSignIn(hh HostHarness) bool {
	return HarnessFactsOf(hh.ID).SignInEnds && slices.ContainsFunc(h.Harnesses, func(other HostHarness) bool {
		return other.ID != hh.ID && !other.Missing && !other.NoModel()
	})
}

// reachedBy says how attn reaches h: (ssh dev@box), or its kind.
func (h Host) reachedBy() string {
	if h.SSH != "" {
		return " (ssh " + h.SSH + ")"
	}
	return " (" + string(h.Kind) + ")"
}

// SignInUnchanged is the status attn node sign-in exits with, on a host, where
// you left it before the harness's own began: any sign-in it has stands.
const SignInUnchanged = 4

// SignInNotNeeded is the status it exits with where, asked for a sign-in only if
// one is needed, it began none: the harness says that it is signed in, or needs
// no sign-in.
const SignInNotNeeded = 5
