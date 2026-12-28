package cmd

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

func TestStatusRunning(t *testing.T) {
	h := withClaude(healthy, func(c *node.HarnessHealth) { c.Version = "2.1.301" })
	s := startAPI(t, boardRuns(), h)
	lock, err := daemon.AcquireLock(home.Home{Path: s.Home}.PIDFile())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()

	c := &testCLI{t: t}
	if code := c.run("status"); code != 0 {
		t.Fatalf("exit %d: %s%s", code, c.stdout.String(), c.stderr.String())
	}
	out := c.stdout.String()
	if !regexp.MustCompile(`\ndb      \d+\.\d [KM]iB · no backup yet\n`).MatchString(out) {
		t.Errorf("no db line in:\n%s", out)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"daemon  pid " + strconv.Itoa(os.Getpid()) + " · version dev · up 1h",
		"binary  " + exe,
		"home    " + s.Home,
		"socket  " + s.Socket,
		"log     " + filepath.Join(s.Home, "logs", "daemon.log"),
		"trust   ● all 4 agents reporting",
		"poll    every 2s · last success 0s ago · took 104ms · 0 watchers",
		"claude  /opt/test/claude (2.1.301) · config /Users/test/.claude",
		"hooks   not installed (attn install hooks)",
		"usage   not read yet",
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("no line %q in:\n%s", want, out)
		}
	}
	if c.ensured != 0 {
		t.Error("status started the daemon")
	}

	if code := c.run("status", "--json"); code != 0 {
		t.Fatalf("--json: exit %d", code)
	}
	var st model.Status
	if err := json.Unmarshal(c.stdout.Bytes(), &st); err != nil || st.Daemon.Home != s.Home {
		t.Errorf("--json: %v %+v", err, st)
	}
}

func TestStoreLine(t *testing.T) {
	failing := time.Date(2026, 10, 2, 11, 30, 0, 0, time.UTC)
	tests := []struct {
		store model.StoreInfo
		want  string
	}{
		{model.StoreInfo{SizeBytes: 512}, "512 B · no backup yet"},
		{model.StoreInfo{SizeBytes: 94768, LastBackupAt: cliNow.Add(-3 * time.Hour)}, "92.5 KiB · backed up 3h ago"},
		{
			model.StoreInfo{
				SizeBytes: 3 << 30, LastBackupAt: cliNow.Add(-50 * time.Hour), BackupError: "disk I/O error",
				WriteError: "database or disk is full", FailingSince: failing,
			},
			"3.0 GiB · backed up 2d ago · backup failing (disk I/O error) · can't save since 11:30:00 (database or disk is full)",
		},
	}
	for _, tt := range tests {
		if got := storeLine(tt.store, cliNow); got != tt.want {
			t.Errorf("storeLine(%+v) = %q, want %q", tt.store, got, tt.want)
		}
	}
}

func TestHooksLine(t *testing.T) {
	tests := []struct {
		hooks model.Hooks
		want  string
	}{
		{model.Hooks{}, "not installed (attn install hooks)"},
		{model.Hooks{LastEventAt: cliNow.Add(-time.Minute), Events: 1}, "not installed (attn install hooks) · last heard 1m ago · 1 event, 0 from the spool"},
		{model.Hooks{Installed: true}, "installed · none heard yet"},
		{
			model.Hooks{Installed: true, LastEventAt: cliNow.Add(-3 * time.Second), Events: 12, FromSpool: 1},
			"installed · last heard 3s ago · 12 events, 1 from the spool",
		},
		{
			model.Hooks{Installed: true, LastEventAt: cliNow.Add(-2 * time.Minute), Events: 4, Unreadable: 2, Quiet: 1},
			"installed · last heard 2m ago · 4 events, 0 from the spool · 2 spooled lines unreadable · 1 agent quiet",
		},
		{
			model.Hooks{Installed: true, LastEventAt: cliNow.Add(-time.Second), Events: 9, Unmatched: model.UnmatchedHooks{AfterEnd: 1}},
			"installed · last heard 1s ago · 9 events, 0 from the spool · 1 unmatched: 1 after its session ended",
		},
		{
			model.Hooks{Installed: true, LastEventAt: cliNow.Add(-time.Second), Events: 9, Unmatched: model.UnmatchedHooks{AfterEnd: 2, UnknownSession: 3, NoSession: 1}},
			"installed · last heard 1s ago · 9 events, 0 from the spool · 6 unmatched: 2 after their sessions ended, 3 from sessions attn doesn't show, 1 naming no session",
		},
		{
			model.Hooks{Installed: true, LastEventAt: cliNow.Add(-time.Second), Events: 9, Unmatched: model.UnmatchedHooks{UnknownSession: 1, NoProcess: 4}},
			"installed · last heard 1s ago · 9 events, 0 from the spool · 5 unmatched: 1 from a session attn doesn't show, 4 not from a session's own process",
		},
	}
	for _, tt := range tests {
		if got := hooksLine(tt.hooks, cliNow); got != tt.want {
			t.Errorf("hooksLine(%+v) = %q, want %q", tt.hooks, got, tt.want)
		}
	}
}

// The token reader's line: its progress, what it skipped, and its last
// error with its conversation.
func TestTokensLine(t *testing.T) {
	tests := []struct {
		tokens model.TokensStatus
		want   string
	}{
		{model.TokensStatus{}, "no pass yet"},
		{model.TokensStatus{Files: 1, LastPassAt: cliNow.Add(-time.Minute), LastPassMS: 40}, "1 file · all read · last pass 1m ago, took 40ms"},
		{
			model.TokensStatus{Files: 1300, FilesBehind: 120, BytesBehind: 3 << 30, LastPassAt: cliNow.Add(-5 * time.Second), LastPassMS: 2300, SkippedLines: 2,
				LastError: "read a transcript: permission denied", ErrorSession: "00000000-0000-4000-8000-0000000000e1"},
			"1300 files · 120 behind (3.0 GiB left) · last pass 5s ago, took 2.3s · 2 lines skipped (too long, or not understood) · " +
				"last error (conversation 00000000-0000-4000-8000-0000000000e1): read a transcript: permission denied",
		},
		{
			model.TokensStatus{Files: 2, LastPassAt: cliNow, LastError: "load where the token reader is: database is locked"},
			"2 files · all read · last pass 0s ago, took 0s · last error: load where the token reader is: database is locked",
		},
	}
	for _, tt := range tests {
		if got := tokensLine(tt.tokens, cliNow); got != tt.want {
			t.Errorf("tokensLine(%+v) = %q, want %q", tt.tokens, got, tt.want)
		}
	}
}

// A client of another build than the daemon's: which, how long ago, for
// whom, and what to do. The chief's desk reloads itself, a board is
// reopened, and doctor says the same.
func TestClientLine(t *testing.T) {
	ago := cliNow.Add(-2 * time.Minute)
	tests := []struct {
		client model.ClientBuild
		want   string
	}{
		{model.ClientBuild{Client: "attn-mcp", Version: "v1", LastRequest: ago, Older: true},
			"an attn mcp of an older build is running (2m ago): restart its session"},
		{model.ClientBuild{Client: "attn-mcp", Actor: "chief", Version: "v1", LastRequest: ago, Older: true},
			"an attn mcp of an older build is running (as chief, 2m ago): the desk reloads onto this build at its next safe point"},
		{model.ClientBuild{Client: "attn-mcp", Version: "v9-dirty", LastRequest: ago},
			"an attn mcp of another build (v9-dirty) is running (2m ago): restart its session"},
		{model.ClientBuild{Client: "attn", Version: "v1", LastRequest: ago, Older: true},
			"an attn of an older build is running (2m ago): a board open since the build, or another attn on your PATH, which Claude's hooks run"},
	}
	for _, tt := range tests {
		if got := clientLine(tt.client, cliNow); got != tt.want {
			t.Errorf("clientLine(%+v) = %q, want %q", tt.client, got, tt.want)
		}
	}
	st := model.Status{Clients: []model.ClientBuild{tests[0].client, tests[2].client}}
	if f := checkClients(st, true, cliNow); f.verdict != warn || f.text != tests[0].want+"; "+tests[2].want {
		t.Errorf("doctor: %+v", f)
	}
	if f := checkClients(model.Status{}, true, cliNow); f.text != "" {
		t.Errorf("doctor with none: %+v, want nothing said", f)
	}
}

func TestStatusNotRunning(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "never-made")
	t.Setenv("ATTN_HOME", dir)
	c := &testCLI{t: t}
	if code := c.run("status"); code != exitFailure || c.stdout.String() != "attn daemon: not running (home "+dir+")\n" {
		t.Errorf("exit %d, stdout %q", code, c.stdout.String())
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("status created the home: %v", err)
	}
}

func TestStatusLockHeldButSilent(t *testing.T) {
	h := home.Home{Path: t.TempDir()}
	t.Setenv("ATTN_HOME", h.Path)
	lock, err := daemon.AcquireLock(h.PIDFile())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	c := &testCLI{t: t}
	want := "attn daemon: pid " + strconv.Itoa(os.Getpid()) + " holds the lock but is not answering\n"
	if code := c.run("status"); code != exitFailure || c.stdout.String() != want {
		t.Errorf("exit %d, stdout %q", code, c.stdout.String())
	}
}

// Status counts a harness as not found only where nothing of it is there: hooks
// that are in, or sessions that report, keep its own row.
func TestStatusOfAMissingHarness(t *testing.T) {
	for _, tt := range []struct {
		name string
		hs   model.HarnessStatus
		want bool
	}{
		{"nothing of it", model.HarnessStatus{Missing: true, Hooks: model.Hooks{Reporting: &model.Reporting{}}}, true},
		{"its plugin is in", model.HarnessStatus{Missing: true, Hooks: model.Hooks{Installed: true}}, false},
		{"its server reports", model.HarnessStatus{Missing: true, Hooks: model.Hooks{Reporting: &model.Reporting{Servers: 1}}}, false},
		{"found", model.HarnessStatus{Path: "/opt/test/codex"}, false},
	} {
		if got := absent(tt.hs); got != tt.want {
			t.Errorf("%s: absent = %v, want %v", tt.name, got, tt.want)
		}
	}
}
