package tui

import (
	"crypto/sha256"
	"encoding/base64"
	hexenc "encoding/hex"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

const (
	// relaunchPath is attn's path as the board's terminal brings it back.
	relaunchPath = "/opt/homebrew/bin/attn"
	// resumeToken is a terminal's resume token (OSC 7577), the protocol's
	// own example.
	resumeToken = "dummy-token-replace-me"
)

// The board tells its terminal to bring it back with the command its
// terminal gives (Opener.Relaunch), on every view; nothing without one, and
// nothing once the user quits (q or ctrl+c), so the terminal doesn't bring
// back a board that was closed.
func TestProgramResume(t *testing.T) {
	m := newModel(t.Context(), &fakeAPI{}, apps(&fakeTerminal{}), &fakeOpener{app: model.TerminalRex, relaunch: []string{relaunchPath}}, func() time.Time { return testNow })
	if got := m.View().ProgramResume; got == nil || !slices.Equal(got.Args, []string{relaunchPath}) || got.Dir != "" {
		t.Errorf("before the first board: %+v, want %s", got, relaunchPath)
	}
	if got := boardModel(t, loadFixture(t, "mixed"), 120, 32).View().ProgramResume; got != nil {
		t.Errorf("without a command: %+v, want none", got)
	}
	for _, open := range []string{"", "d", "a", ":", "?"} {
		m := boardModel(t, loadFixture(t, "mixed"), 120, 32)
		m.relaunch = []string{relaunchPath}
		if open != "" {
			m = press(t, m, open)
		}
		if got := m.View().ProgramResume; got == nil || !slices.Equal(got.Args, []string{relaunchPath}) {
			t.Errorf("with %q pressed: %+v, want %s", open, got, relaunchPath)
		}
	}
	for _, key := range []string{"q", "ctrl+c"} {
		m := boardModel(t, loadFixture(t, "mixed"), 120, 32)
		m.relaunch = []string{relaunchPath}
		if got := press(t, m, key).View().ProgramResume; got != nil {
			t.Errorf("quitting with %s: %+v, want none", key, got)
		}
	}
}

// Bubble Tea gets the board's environment with the terminal's resume token,
// and the token is gone from the process's, which everything the board
// starts inherits.
func TestTakeResumeToken(t *testing.T) {
	t.Setenv(ansi.ProgramResumeTokenEnv, resumeToken)
	env := takeResumeToken()
	if !slices.Contains(env, ansi.ProgramResumeTokenEnv+"="+resumeToken) {
		t.Errorf("Bubble Tea's environment has no token: %q", env)
	}
	if got, ok := os.LookupEnv(ansi.ProgramResumeTokenEnv); ok {
		t.Errorf("the board's environment still has the token %q", got)
	}
}

// resumeReport matches the board's OSC 7577 reports as the terminal reads
// them, capturing the body before the mac, and the mac.
var resumeReport = regexp.MustCompile("\x1b\\]7577;([^\x07]*):mac=([0-9a-f]{64})\x07")

// resumeReports are the reports in out, each body checked against its mac
// with resumeToken, as a terminal verifies them.
func resumeReports(t *testing.T, out []byte) []string {
	t.Helper()
	found := resumeReport.FindAllSubmatch(out, -1)
	bodies := make([]string, 0, len(found))
	for _, r := range found {
		sum := sha256.Sum256([]byte(string(r[1]) + ":" + resumeToken))
		if hexenc.EncodeToString(sum[:]) != string(r[2]) {
			t.Errorf("a report whose mac the terminal rejects: %q", r[0])
		}
		bodies = append(bodies, string(r[1]))
	}
	return bodies
}

// In a terminal that gave it a token (Rex), the board reports attn as the
// command that brings it back, signed with the token; again once it has its
// terminal back from an agent shown in its place; and clears it when the
// user quits. A terminal without a token gets no report.
func TestTerminalReportsHowToBringTheBoardBack(t *testing.T) {
	argv := "argv=" + base64.StdEncoding.EncodeToString([]byte(relaunchPath))
	attach := `printf '\033[?1049h\033[2J\033[HFAKE-ATTACH %s' "$0" >&0; read line; printf '\033[?1049l' >&0`
	here := &fakeOpener{app: model.TerminalRex, attach: []string{"/bin/sh", "-c", attach}, relaunch: []string{relaunchPath}}
	b := startIn(t, hostedFixture(t), 120, 32, here, terminalAnswers{token: resumeToken})
	b.waitForView(t, "the first frame")
	b.waitForWritten(t, "the report", func(out []byte) bool { return strings.Contains(string(out), argv) })
	reports := resumeReports(t, b.written())
	if len(reports) != 1 || !strings.HasSuffix(reports[0], ":"+argv) || !strings.HasPrefix(reports[0], "pid=") {
		t.Fatalf("reported %q, want one report of %s", reports, argv)
	}

	b.typeKeys(t, "j", "⏎  open here")
	if _, err := b.pty.Write([]byte("\r")); err != nil {
		t.Fatal(err)
	}
	b.waitForScreen(t, "the agent in the board's place", "FAKE-ATTACH a-000000000002")
	since := len(b.written())
	if _, err := b.pty.Write([]byte("x\r")); err != nil {
		t.Fatal(err)
	}
	b.waitForWritten(t, "the report again, the board back", func(out []byte) bool { return strings.Contains(string(out[since:]), argv) })
	b.waitForView(t, "the board back")

	since = len(b.written())
	if _, err := b.pty.Write([]byte{0x03}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-b.ended:
	case <-time.After(5 * time.Second):
		t.Fatal("ctrl+c didn't quit the board")
	}
	if quit := resumeReports(t, b.written()[since:]); len(quit) != 1 || !strings.HasSuffix(quit[0], ":clear=1") {
		t.Errorf("quitting reported %q, want the command cleared", quit)
	}

	b = startIn(t, hostedFixture(t), 120, 32, &fakeOpener{app: model.TerminalITerm2, relaunch: []string{relaunchPath}}, terminalAnswers{})
	b.waitForView(t, "the first frame")
	b.quit(t, altScrollReset+titlesBack)
	if out := b.written(); strings.Contains(string(out), "\x1b]7577;") {
		t.Errorf("a terminal without a token was sent a report:\n%q", out)
	}
}
