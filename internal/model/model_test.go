package model

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDisplayFor(t *testing.T) {
	blocking := Display{Glyph: "◆", Label: "needs you", Token: TokenNeedsBlocking}
	turn := Display{Glyph: "◆", Label: "needs you", Token: TokenNeedsTurn}
	errored := Display{Glyph: "✖", Label: "needs you", Token: TokenNeedsError}

	tests := []struct {
		state   State
		because Because
		want    Display
	}{
		{StateNeedsYou, BecauseApproval, blocking},
		{StateNeedsYou, BecauseQuestion, blocking},
		{StateNeedsYou, BecauseDialog, blocking},
		{StateNeedsYou, BecauseTurnDone, turn},
		{StateNeedsYou, BecauseError, errored},
		{StateNeedsYou, BecauseExited, errored},
		{StateRunning, "", Display{Glyph: "●", Label: "running", Token: TokenRunning}},
		{StateWaiting, "", Display{Glyph: "◌", Label: "waiting", Token: TokenWaiting}},
		{StatePaused, "", Display{Glyph: "‖", Label: "paused", Token: TokenPaused}},
		{StateUnknown, "", Display{Glyph: "?", Label: "unknown", Token: TokenUnknown}},
		{StateDone, "", Display{Glyph: "✓", Label: "done", Token: TokenDone}},
		{StateDropped, "", Display{Glyph: "·", Label: "dropped", Token: TokenDropped}},
		{StateEnded, "", Display{Glyph: "·", Label: "ended", Token: TokenEnded}},
		// A paused agent that needs you shows as paused: the intent wins.
		{StatePaused, BecauseApproval, Display{Glyph: "‖", Label: "paused", Token: TokenPaused}},
	}
	for _, tt := range tests {
		if got := DisplayFor(tt.state, tt.because); got != tt.want {
			t.Errorf("DisplayFor(%s, %q) = %+v, want %+v", tt.state, tt.because, got, tt.want)
		}
	}
}

func TestStateOf(t *testing.T) {
	tests := []struct {
		intent   Intent
		activity Activity
		want     State
		onBoard  bool
	}{
		{IntentActive, ActivityNeedsYou, StateNeedsYou, true},
		{IntentActive, ActivityRunning, StateRunning, true},
		{IntentActive, ActivityUnknown, StateUnknown, true},
		{IntentActive, ActivityEnded, StateEnded, false},
		{IntentWaiting, ActivityRunning, StateWaiting, true},
		{IntentWaiting, ActivityEnded, StateWaiting, true},
		{IntentPaused, ActivityNeedsYou, StatePaused, true},
		{IntentDone, ActivityRunning, StateDone, false},
		{IntentDropped, ActivityNeedsYou, StateDropped, false},
	}
	for _, tt := range tests {
		got := StateOf(tt.intent, tt.activity)
		if got != tt.want || got.OnBoard() != tt.onBoard {
			t.Errorf("StateOf(%s, %s) = %s (on the board %v), want %s (%v)", tt.intent, tt.activity, got, got.OnBoard(), tt.want, tt.onBoard)
		}
	}
}

func TestFormatSince(t *testing.T) {
	tests := []struct {
		d    time.Duration
		want string
	}{
		{-5 * time.Second, "0s"},
		{0, "0s"},
		{45*time.Second + 900*time.Millisecond, "45s"},
		{59 * time.Second, "59s"},
		{time.Minute, "1m"},
		{12*time.Minute + 59*time.Second, "12m"},
		{59 * time.Minute, "59m"},
		{time.Hour, "1h"},
		{3*time.Hour + 59*time.Minute, "3h"},
		{23 * time.Hour, "23h"},
		{24 * time.Hour, "1d"},
		{49 * time.Hour, "2d"},
	}
	for _, tt := range tests {
		if got := FormatSince(tt.d); got != tt.want {
			t.Errorf("FormatSince(%s) = %q, want %q", tt.d, got, tt.want)
		}
	}
}

// Optional fields are omitted, never sent as null, and times carry an
// offset.
func TestJSONOmitsUnsetFields(t *testing.T) {
	b, err := json.Marshal(Agent{ID: "a-1", Since: time.Date(2026, 10, 2, 12, 0, 0, 0, time.FixedZone("", -7*3600))})
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, absent := range []string{`"pid"`, `"session_id"`, `"because"`, `"waiting_on"`, `"note"`, `"until"`, `"actions"`, `"machine`, "null"} {
		if strings.Contains(s, absent) {
			t.Errorf("agent JSON has %s: %s", absent, s)
		}
	}
	if !strings.Contains(s, `"since":"2026-10-02T12:00:00-07:00"`) {
		t.Errorf("since is not RFC 3339 with an offset: %s", s)
	}

	b, err = json.Marshal(Board{View: "board", Columns: []Column{}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "observed_at") {
		t.Errorf("an unset observed_at is sent: %s", b)
	}
}

// An agent's host's machine crosses JSON as its state and since when; a
// state this build doesn't know reads as unknown.
func TestAgentsMachine(t *testing.T) {
	b, err := json.Marshal(Agent{ID: "a-1", Machine: MachineAsleep, MachineSince: time.Date(2026, 12, 10, 10, 42, 0, 0, time.UTC)})
	if err != nil || !strings.Contains(string(b), `"machine":"asleep","machine_since":"2026-12-10T10:42:00Z"`) {
		t.Errorf("an agent on an asleep host: %s (%v)", b, err)
	}
	var newer Agent
	if err := json.Unmarshal([]byte(`{"id":"a-1","machine":"hibernating"}`), &newer); err != nil || newer.Machine != MachineUnknown {
		t.Errorf("a newer daemon's machine read as %q (%v), want unknown", newer.Machine, err)
	}
}

// Two executables are one file when both are known and their device and
// inode agree, whatever their paths; no file has inode 0.
func TestExecutableSameFile(t *testing.T) {
	a := Executable{Path: "/Users/test/bin/attn", Device: 16777230, Inode: 1001}
	tests := []struct {
		name string
		b    Executable
		want bool
	}{
		{"itself", a, true},
		{"by another path", Executable{Path: "/opt/homebrew/bin/attn", Device: 16777230, Inode: 1001}, true},
		{"a new build at its path", Executable{Path: a.Path, Device: 16777230, Inode: 1002}, false},
		{"another device", Executable{Path: a.Path, Device: 16777231, Inode: 1001}, false},
		{"unknown", Executable{Path: a.Path}, false},
	}
	for _, tt := range tests {
		if got := a.SameFile(tt.b); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
	if (Executable{Path: a.Path}).SameFile(Executable{Path: a.Path}) {
		t.Error("two unknown files are the same")
	}
}

func TestFormatUntil(t *testing.T) {
	from := time.Date(2026, 10, 5, 10, 0, 0, 0, time.Local) // a Monday
	tests := []struct {
		until time.Time
		want  string
	}{
		{from.Add(3 * time.Hour), "13:00"},
		{time.Date(2026, 10, 6, 9, 0, 0, 0, time.Local), "Tue 09:00"},
		{time.Date(2026, 10, 10, 9, 0, 0, 0, time.Local), "Sat 09:00"},
		{time.Date(2026, 10, 12, 9, 0, 0, 0, time.Local), "Oct 12 09:00"},
	}
	for _, tt := range tests {
		if got := FormatUntil(tt.until, from); got != tt.want {
			t.Errorf("FormatUntil(%s) = %q, want %q", tt.until, got, tt.want)
		}
	}
}

func TestTerminalName(t *testing.T) {
	for term, want := range map[Terminal]string{
		TerminalITerm2: "iTerm2", TerminalGhostty: "Ghostty", TerminalRex: "Rex", TerminalApple: "Terminal", TerminalVSCode: "VS Code", TerminalTmux: "tmux", "warp": "",
	} {
		if got := term.Name(); got != want {
			t.Errorf("%q: %q, want %q", term, got, want)
		}
	}
}

func TestFormatBytes(t *testing.T) {
	for n, want := range map[uint64]string{
		0: "0 KB", 980_400: "980 KB", 1_000_000: "1 MB", 412_900_000: "412 MB", 999_999_999: "999 MB", 1_000_000_000: "1.0 GB", 1_260_000_000: "1.3 GB",
	} {
		if got := FormatBytes(n); got != want {
			t.Errorf("FormatBytes(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestProcessCountString(t *testing.T) {
	if got := (ProcessCount{Name: "zsh", Count: 2}).String(); got != "zsh ×2" {
		t.Errorf("two: %q", got)
	}
	if got := (ProcessCount{Name: "gopls", Count: 1}).String(); got != "gopls" {
		t.Errorf("one: %q", got)
	}
}

// Breakdown names the top process and those under it; Counted covers all
// of them, or only the readable ones when some are another user's.
func TestProcessWords(t *testing.T) {
	p := Process{Processes: 4, Under: []ProcessCount{{Name: "zsh", Count: 2}, {Name: "sudo", Count: 1}}}
	if got, want := p.Breakdown("the agent"), "4: the agent, and under it zsh ×2, sudo"; got != want {
		t.Errorf("Breakdown = %q, want %q", got, want)
	}
	if got, want := (Process{Processes: 1}).Breakdown("its TUI"), "1: its TUI"; got != want {
		t.Errorf("alone: Breakdown = %q, want %q", got, want)
	}
	if got := p.Counted(); got != "all 4" {
		t.Errorf("Counted = %q, want all 4", got)
	}
	p.Unreadable = 1
	if got := p.Counted(); got != "3 of 4" {
		t.Errorf("one unreadable: Counted = %q, want 3 of 4", got)
	}
}

// Each way of leaving the board has its own words, and an archived agent
// whose process lives says its session is still open.
func TestLeftHowWords(t *testing.T) {
	for how, want := range map[LeftHow]string{
		LeftMarkedDone:   "you marked it done",
		LeftEndedSession: "you ended its session",
		LeftDropped:      "you dropped it",
		LeftProcessEnded: "its process ended",
	} {
		if got := how.Words(); got != want {
			t.Errorf("%s: %q, want %q", how, got, want)
		}
	}
	a := Agent{Activity: ActivityNeedsYou}
	if got := a.LeftWords(); got != "" {
		t.Errorf("on the board: %q", got)
	}
	a.Left = &Left{How: LeftMarkedDone}
	if got := a.LeftWords(); got != "you marked it done · session still open" {
		t.Errorf("live: %q", got)
	}
	a.Activity = ActivityEnded
	if got := a.LeftWords(); got != "you marked it done" {
		t.Errorf("ended: %q", got)
	}
}

// A process attn ended that hasn't exited has one set of words for every
// harness, on this Mac and on a host: each with the command that ends it, at
// its end, only where attn knows the process, or with what attn waits for.
func TestNotExitedWords(t *testing.T) {
	const which = "; attn can't tell which process is its own, so resume it once it has"
	for _, tt := range []struct {
		name                 string
		harness, host        string
		n                    NotExited
		left, refusal, toast string
	}{
		{
			"Claude", HarnessClaude, HostLocal, NotExited{PID: 4242}, "its Claude hasn't exited: kill -9 4242",
			"attn ended its Claude as you archived it, but it hasn't exited; to end it, run this in a terminal: kill -9 4242",
			"its Claude hasn't exited; to end it, run this in a terminal: kill -9 4242",
		},
		{
			"OpenCode, on a host", HarnessOpenCode, "box", NotExited{PID: 4242}, "its OpenCode hasn't exited: kill -9 4242 on box",
			"attn ended its OpenCode as you archived it, but it hasn't exited; to end it, run this in a terminal on box: kill -9 4242",
			"its OpenCode hasn't exited; to end it, run this in a terminal on box: kill -9 4242",
		},
		{
			"Codex, its process unknown", HarnessCodex, HostLocal, NotExited{}, "its Codex hasn't exited",
			"attn ended its Codex as you archived it, but it hasn't exited" + which, "its Codex hasn't exited" + which,
		},
		{
			"its host silent", HarnessCodex, "box", NotExited{Unsure: UnsureHost}, "its Codex may still run: box isn't answering",
			"attn ended its Codex as you archived it, and can't tell whether it has exited: box isn't answering; resume it once it does", "",
		},
		{
			"its process not seen", HarnessClaude, HostLocal, NotExited{Unsure: UnsureProcess}, "its Claude may still run: attn can't look at its process now",
			"attn ended its Claude as you archived it, and can't tell whether it has exited: attn can't look at its process now; resume it once it can", "",
		},
		{
			"its harness not seen on a host", HarnessClaude, "box", NotExited{Unsure: UnsureHarness}, "its Claude may still run: attn can't see Claude on box now",
			"attn ended its Claude as you archived it, and can't tell whether it has exited: attn can't see Claude on box now; resume it once it can", "",
		},
	} {
		a := Agent{Harness: tt.harness, Host: tt.host, Activity: ActivityNeedsYou, Left: &Left{How: LeftDropped, NotExited: &tt.n}}
		if got := a.LeftWords(); got != "you dropped it · "+tt.left {
			t.Errorf("%s: left %q, want %q", tt.name, got, tt.left)
		}
		if got := a.NotExitedRefusal(tt.n); got != tt.refusal {
			t.Errorf("%s: refused %q, want %q", tt.name, got, tt.refusal)
		}
		if got := a.NotExitedNews(tt.n); tt.toast != "" && got != tt.toast {
			t.Errorf("%s: told %q, want %q", tt.name, got, tt.toast)
		}
	}
}

// PickUp is cd then resume, shell-quoted; without a session, cd alone.
func TestPickUp(t *testing.T) {
	tests := []struct {
		cwd, session string
		want         []string
	}{
		{"/Users/you/projects/attn", "00000000-0000-4000-8000-00000000000b",
			[]string{"cd /Users/you/projects/attn", "claude --resume 00000000-0000-4000-8000-00000000000b"}},
		{"/Users/you/My Projects/it's here", "00000000-0000-4000-8000-00000000000b",
			[]string{`cd '/Users/you/My Projects/it'\''s here'`, "claude --resume 00000000-0000-4000-8000-00000000000b"}},
		{"/Users/you/$(rm -rf ~)", "", []string{`cd '/Users/you/$(rm -rf ~)'`}},
		{"", "s; rm", []string{"cd ''", `claude --resume 's; rm'`}},
	}
	for _, tt := range tests {
		if got := (Agent{Cwd: tt.cwd, SessionID: tt.session}).PickUp(); !slices.Equal(got, tt.want) {
			t.Errorf("%q, %q: %q, want %q", tt.cwd, tt.session, got, tt.want)
		}
	}
}

// Each harness's agent is picked up by its own command, but for one that has a
// conversation in one process at a time (TestAntigravitysWords).
func TestPickUpInItsHarness(t *testing.T) {
	for harness, want := range map[string]string{
		"": "claude --resume s1", HarnessClaude: "claude --resume s1", HarnessOpenCode: "opencode --session s1", HarnessCodex: "codex resume s1",
	} {
		if got := (Agent{Harness: harness, Cwd: "/p", SessionID: "s1"}).PickUp(); !slices.Equal(got, []string{"cd /p", want}) {
			t.Errorf("%q: %q, want %q", harness, got, want)
		}
	}
}

// Each harness says where attn starts none of its agents: nowhere those of one it
// only watches, and on no host those of one that attn has on this Mac alone.
func TestWhereAttnStartsNone(t *testing.T) {
	known := Harnesses
	t.Cleanup(func() { Harnesses = known })
	Harnesses = append(slices.Clip(known), HarnessWords{ID: "third", Word: "Third", Command: "third", Facts: HarnessFacts{Watched: true}},
		HarnessWords{ID: "fourth", Word: "Fourth", Facts: HarnessFacts{LocalOnly: true}})
	for id, want := range map[string]struct {
		watched, localOnly string
		onHosts            bool
	}{
		"fourth":           {localOnly: "attn doesn't start Fourth on a host yet"},
		"third":            {watched: "attn doesn't start Third yet; run third in a terminal, and it is on the board"},
		HarnessAntigravity: {onHosts: true},
		HarnessCodex:       {onHosts: true},
		HarnessClaude:      {onHosts: true},
		HarnessOpenCode:    {onHosts: true},
		"another":          {onHosts: true},
	} {
		if watched, localOnly, onHosts := WatchedWords(id), LocalOnlyWords(id), HarnessFactsOf(id).OnHosts(); watched != want.watched || localOnly != want.localOnly || onHosts != want.onHosts {
			t.Errorf("%s: %q, %q, on hosts %v; want %+v", id, watched, localOnly, onHosts, want)
		}
	}
}

// A harness whose conversations have no id before your first prompt is an exception,
// and goes by rules of its own: attn starts one with none afresh.
func TestWhichNameAConversationAtItsFirstPrompt(t *testing.T) {
	want := []string{HarnessAntigravity}
	if ids := harnessesThat(func(f HarnessFacts) bool { return f.IDAtPrompt }); !slices.Equal(ids, want) {
		t.Errorf("%q, want %q", ids, want)
	}
}

// Which have a conversation in one process at a time: attn's words on an ended one
// differ for them.
func TestWhichHaveOneProcess(t *testing.T) {
	want := []string{HarnessAntigravity}
	if ids := harnessesThat(func(f HarnessFacts) bool { return f.OneProcess }); !slices.Equal(ids, want) {
		t.Errorf("%q, want %q", ids, want)
	}
}

func harnessesThat(is func(HarnessFacts) bool) []string {
	var ids []string
	for _, h := range Harnesses {
		if is(h.Facts) {
			ids = append(ids, h.ID)
		}
	}
	return ids
}

// A host's words, as attn host list and the Hosts view say them.
func TestHostWords(t *testing.T) {
	at := time.Date(2026, 11, 18, 10, 42, 7, 0, time.Local)
	for _, c := range []struct{ got, want string }{
		{Host{State: HostConnected}.StateWords(), "connected"},
		{Host{State: HostOffline, Since: at}.StateWords(), "offline since 10:42:07"},
		{Host{State: HostRefused}.StateWords(), "refused"},
		{HostKept{By: KeptBySystemd, Unit: "attn-node.service"}.Words(), "kept by systemd (attn-node.service)"},
		{HostKept{By: KeptDetached}.Words(), "kept detached"},
		{HostGap{From: at, To: at.Add(time.Minute), Records: 12, Why: "the log passed its cap"}.Words(), "a gap from 10:42:07 to 10:43:07, 12 records: the log passed its cap"},
		{HostGap{Why: "the node restarted"}.Words(), "a gap: the node restarted"},
		{HostNode{Version: "v0.9.0", Commit: "d2d4c1f0123456789"}.Build(), "v0.9.0 (d2d4c1f)"},
		{SkewWords(40 * time.Millisecond), "in step"},
		{SkewWords(1234 * time.Millisecond), "1.2s ahead"},
		{SkewWords(-2 * time.Second), "2s behind"},
	} {
		if c.got != c.want {
			t.Errorf("%q, want %q", c.got, c.want)
		}
	}
}

// What a host's OpenCode says, as Hosts and the doctors word it: no account
// and no plugin yet are nothing to fix; no model to run is a warning, naming
// the command that connects an account; Claude signed out still fails.
func TestAHostsHarnessWords(t *testing.T) {
	box := Host{Name: "box", Kind: HostKindSSH, State: HostConnected}
	for _, c := range []struct {
		name string
		hh   HostHarness
		want Finding
	}{
		{"not installed", HostHarness{ID: HarnessOpenCode, Name: "OpenCode", Missing: true},
			Finding{Verdict: VerdictPass, Topic: "opencode", Text: "OpenCode · not installed"}},
		{"not asked yet", HostHarness{ID: HarnessOpenCode, Name: "OpenCode", Version: "2.6.7"},
			Finding{Verdict: VerdictPass, Topic: "opencode", Text: "OpenCode 2.6.7 · attn's plugin goes in as an agent starts"}},
		{"no account", HostHarness{ID: HarnessOpenCode, Name: "OpenCode", Version: "2.6.7", SignedIn: new(true), Accounts: &HostAccounts{}, Hooks: true},
			Finding{Verdict: VerdictPass, Topic: "opencode", Text: "OpenCode 2.6.7 · no account connected · attn's plugin in it"}},
		{"one account", HostHarness{ID: HarnessOpenCode, Name: "OpenCode", Version: "2.6.7", SignedIn: new(true), Accounts: &HostAccounts{Count: 1, To: []string{"anthropic"}}, Hooks: true},
			Finding{Verdict: VerdictPass, Topic: "opencode", Text: "OpenCode 2.6.7 · 1 account connected (anthropic) · attn's plugin in it"}},
		{"two", HostHarness{ID: HarnessOpenCode, Name: "OpenCode", Version: "2.6.7", SignedIn: new(true), Accounts: &HostAccounts{Count: 2, To: []string{"anthropic", "openai"}}, Hooks: true},
			Finding{Verdict: VerdictPass, Topic: "opencode", Text: "OpenCode 2.6.7 · 2 accounts connected (anthropic, openai) · attn's plugin in it"}},
		{"no model", HostHarness{ID: HarnessOpenCode, Name: "OpenCode", Version: "2.6.7", SignedIn: new(false), Accounts: &HostAccounts{}, Hooks: true},
			Finding{Verdict: VerdictWarn, Topic: "opencode", Text: "OpenCode 2.6.7 · no account connected, and no model to run: attn host signin box --harness opencode · attn's plugin in it"}},
		{"hooks waiting for you", HostHarness{ID: "third", Name: "Third", Version: "1.1", HooksWaiting: "run third-cli and approve attn's hooks"},
			Finding{Verdict: VerdictWarn, Topic: "third", Text: "Third 1.1 · attn's hooks in it wait for you: run third-cli and approve attn's hooks"}},
		{"hooks that go in as it starts", HostHarness{ID: "third", Name: "Third"}, Finding{Verdict: VerdictPass, Topic: "third", Text: "Third · attn's hooks go in as an agent starts"}},
		{"another's hooks in it", HostHarness{ID: "third", Name: "Third", Hooks: true}, Finding{Verdict: VerdictPass, Topic: "third", Text: "Third · attn's hooks in it"}},
		{"a plugin waiting for you", HostHarness{ID: HarnessOpenCode, Name: "OpenCode", HooksWaiting: "turn it on"},
			Finding{Verdict: VerdictWarn, Topic: "opencode", Text: "OpenCode · attn's plugin in it waits for you: turn it on"}},
		{"Claude signed out", HostHarness{ID: HarnessClaude, Name: "Claude Code", Version: "2.1.322", SignedIn: new(false), Hooks: true},
			Finding{Verdict: VerdictFail, Topic: "claude", Text: "Claude Code 2.1.322 · not signed in: attn host signin box · attn's hooks there"}},
		{"another signed out", HostHarness{ID: "third", Name: "Third", Version: "1.1", SignedIn: new(false), Hooks: true},
			Finding{Verdict: VerdictFail, Topic: "third", Text: "Third 1.1 · not signed in: attn host signin box --harness third · attn's hooks in it"}},
		{"another signed in", HostHarness{ID: "third", Name: "Third", Version: "1.1", SignedIn: new(true), Method: "device", Hooks: true},
			Finding{Verdict: VerdictPass, Topic: "third", Text: "Third 1.1 · signed in (device) · attn's hooks in it"}},
		{"Claude without hooks", HostHarness{ID: HarnessClaude, Name: "Claude Code", Version: "2.1.322", SignedIn: new(true), Method: "claude.ai"},
			Finding{Verdict: VerdictWarn, Topic: "claude", Text: "Claude Code 2.1.322 · signed in (claude.ai) · attn's hooks not there: attn host add box --hooks puts them there"}},
		{"Codex, its hooks not in yet", HostHarness{ID: HarnessCodex, Name: "Codex", Version: "0.180.0", SignedIn: new(true), Method: "chatgpt"},
			Finding{Verdict: VerdictPass, Topic: "codex", Text: "Codex 0.180.0 · signed in (chatgpt) · attn's hooks go in as an agent starts"}},
		{"Codex, its hooks trusted", HostHarness{ID: HarnessCodex, Name: "Codex", SignedIn: new(true), Hooks: true},
			Finding{Verdict: VerdictPass, Topic: "codex", Text: "Codex · signed in · attn's hooks there"}},
		{"Codex, its hooks not trusted", HostHarness{ID: HarnessCodex, Name: "Codex", SignedIn: new(true), HooksWaiting: "trust them there"},
			Finding{Verdict: VerdictWarn, Topic: "codex", Text: "Codex · signed in · attn's hooks in it wait for you: trust them there"}},
		{"Codex, its hooks unsure", HostHarness{ID: HarnessCodex, Name: "Codex", SignedIn: new(true), HooksUnsure: "Codex didn't say whether it runs them"},
			Finding{Verdict: VerdictWarn, Topic: "codex", Text: "Codex · signed in · attn's hooks there, but Codex didn't say whether it runs them"}},
		{"Codex signed out, alone", HostHarness{ID: HarnessCodex, Name: "Codex", SignedIn: new(false), Hooks: true},
			Finding{Verdict: VerdictFail, Topic: "codex", Text: "Codex · not signed in: attn host signin box --harness codex · attn's hooks there"}},
	} {
		if got := box.HarnessFinding(c.hh); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
	box.Kind = HostKindExec
	if got := box.HarnessFinding(HostHarness{ID: HarnessClaude, Name: "Claude Code", Version: "2.1.322"}); got.Verdict != VerdictWarn || !strings.Contains(got.Text, "attn install hooks, run there in its node's home") {
		t.Errorf("a host attn puts nothing on: %+v", got)
	}
}

// A signed-out Codex is one you may not use where another harness there can run,
// and what stops agents there where none can; Claude always counts.
func TestASignInLeftToYou(t *testing.T) {
	codex, claude := HostHarness{ID: HarnessCodex, Name: "Codex", SignedIn: new(false)}, HostHarness{ID: HarnessClaude, Name: "Claude Code"}
	out, missing := claude, claude
	out.SignedIn, missing.Missing = new(false), true
	for _, c := range []struct {
		name  string
		hh    HostHarness
		other []HostHarness
		want  string
	}{
		{"beside a Claude that can run", codex, []HostHarness{claude}, VerdictWarn},
		{"beside a Claude signed out", codex, []HostHarness{out}, VerdictFail},
		{"beside no Claude", codex, []HostHarness{missing}, VerdictFail},
		{"alone", codex, nil, VerdictFail},
		{"Claude beside a Codex that can run", out, []HostHarness{{ID: HarnessCodex, SignedIn: new(true)}}, VerdictFail},
	} {
		box := Host{Name: "box", Kind: HostKindSSH, Harnesses: append([]HostHarness{c.hh}, c.other...)}
		if got := box.HarnessFinding(c.hh); got.Verdict != c.want || box.LeavesSignIn(c.hh) != (c.want == VerdictWarn) {
			t.Errorf("%s: %+v, left to you %v; want %s", c.name, got, box.LeavesSignIn(c.hh), c.want)
		}
	}
}

// A harness attn sees without its hooks isn't given them as an agent starts, so
// the words name what puts them there; the doctors and Hosts say the same.
func TestHooksWordsOfAPolledHarness(t *testing.T) {
	known := Harnesses
	t.Cleanup(func() { Harnesses = known })
	Harnesses = append(slices.Clip(known), HarnessWords{ID: "third", Word: "Third", Facts: HarnessFacts{Polled: true}})
	for _, c := range []struct {
		on   Host
		hh   HostHarness
		want string
	}{
		{Host{Name: "box", Kind: HostKindSSH}, HostHarness{}, "attn's hooks not there: attn host add box --hooks puts them there"},
		{Host{Name: "local", Kind: HostKindLocal}, HostHarness{}, "attn's hooks not there: attn install hooks puts them there"},
		{Host{Name: "box", Kind: HostKindSSH}, HostHarness{Hooks: true}, "attn's hooks there"},
		{Host{Name: "box", Kind: HostKindSSH}, HostHarness{HooksWaiting: "approve them"}, "attn's hooks in it wait for you: approve them"},
		{Host{Name: "box", Kind: HostKindSSH}, HostHarness{HooksUnsure: "it didn't say"}, "attn's hooks there, but it didn't say"},
	} {
		c.hh.ID, c.hh.Name = "third", "Third"
		if got := c.on.HooksWords(c.hh); got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
		if got := c.on.HarnessFinding(c.hh); got.Text != "Third · "+c.want {
			t.Errorf("the doctors say %q, want %q after its name", got.Text, c.want)
		}
	}

	// One whose hooks are a plugin.
	local := Host{Name: "local", Kind: HostKindLocal}
	for _, c := range []struct {
		facts   HarnessFacts
		hh      HostHarness
		verdict string
		want    string
	}{
		{HarnessFacts{Polled: true, Plugin: true}, HostHarness{}, VerdictPass, "attn's plugin not there: attn install hooks puts it there"},
		{HarnessFacts{Polled: true, Plugin: true}, HostHarness{Hooks: true}, VerdictPass, "attn's plugin there"},
	} {
		Harnesses = append(slices.Clip(known), HarnessWords{ID: "third", Word: "Third", Facts: c.facts})
		c.hh.ID, c.hh.Name = "third", "Third"
		if got := local.HooksWords(c.hh); got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
		if got, want := local.HarnessFinding(c.hh), (Finding{Verdict: c.verdict, Topic: "third", Text: "Third · " + c.want}); got != want {
			t.Errorf("the doctors say %+v, want %+v", got, want)
		}
	}
}

// Claude's agents start without attn's hooks; any other harness there gets them
// first, though not approved yet. One that isn't there says where to get it.
func TestWhatAHostsHarnessLacks(t *testing.T) {
	for _, c := range []struct {
		hh   HostHarness
		want bool
	}{
		{HostHarness{ID: HarnessClaude}, false},
		{HostHarness{ID: HarnessOpenCode}, true},
		{HostHarness{ID: HarnessOpenCode, Hooks: true}, false},
		{HostHarness{ID: HarnessOpenCode, Missing: true}, false},
		{HostHarness{ID: "third"}, true},
		{HostHarness{ID: "third", HooksWaiting: "approve them"}, false},
		{HostHarness{ID: HarnessCodex}, true},
		{HostHarness{ID: HarnessCodex, Hooks: true}, false},
		{HostHarness{ID: HarnessCodex, HooksWaiting: "trust them"}, false},
		{HostHarness{ID: HarnessCodex, HooksUnsure: "it didn't say"}, false},
		{HostHarness{ID: HarnessCodex, Missing: true}, false},
		{HostHarness{ID: HarnessAntigravity}, true},
		{HostHarness{ID: HarnessAntigravity, Hooks: true}, false},
		{HostHarness{ID: HarnessAntigravity, HooksWaiting: "turn it on"}, false},
	} {
		if got := c.hh.LacksHooks(); got != c.want {
			t.Errorf("%+v lacks hooks: %v", c.hh, got)
		}
	}
	for _, c := range []struct{ id, name, want string }{
		{HarnessOpenCode, "OpenCode", "OpenCode isn't on box's login PATH: install it there (https://opencode.ai)"},
		{"pi", "pi", "pi isn't on box's login PATH: install it there"},
	} {
		if got := (HostHarness{ID: c.id, Name: c.name}).MissingWords("box"); got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
}

// What to install names where it says how, where attn knows.
func TestInstallWords(t *testing.T) {
	known := Harnesses
	t.Cleanup(func() { Harnesses = known })
	Harnesses = append(slices.Clip(known), HarnessWords{ID: "third", Word: "Third", Facts: HarnessFacts{Install: "install third"}})
	for id, want := range map[string]string{
		HarnessClaude: "install Claude Code (" + HarnessSite(HarnessClaude) + ")", HarnessOpenCode: "install it there (" + HarnessSite(HarnessOpenCode) + ")", "third": "install third",
	} {
		if got := InstallWords(id); got != want {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
	}
}
