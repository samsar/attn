//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// The stand-ins this test binary becomes, by the name it is run as.
const (
	// fakeTerminalName and fakeGhosttyName are the processes attn finds above
	// a tab's shell for iTerm2 and Ghostty.
	fakeTerminalName = "iTerm2"
	fakeGhosttyName  = "ghostty"
	// fakeShellName is $SHELL, which writes what it was started with to
	// shellReportEnv's file.
	fakeShellName  = "fakesh"
	shellReportEnv = "ATTN_E2E_SHELL_REPORT"
	// The fake osascript appends each run to callsName in $TMPDIR, and fails
	// as macOS does without permission while denyName exists.
	callsName = "osascript.calls"
	denyName  = "osascript.deny"
	// fakeITermTab is a tab's ITERM_SESSION_ID session and fakeGhosttyTab the
	// terminal Ghostty reports as focused; both made up.
	fakeITermTab   = "0D5F2A6E-1111-4222-8333-944455556666"
	fakeGhosttyTab = "7F1A9C2E-0B44-4D0B-9E55-0C1D2E3F4A5B"
	// fakeSplitTab is the iTerm2 session of the split beside the board, and
	// fakeBesideTab that of a ⌘D split of a tab showing an agent; made up too.
	fakeSplitTab  = "3C9B7E10-2222-4333-8444-A55566677788"
	fakeBesideTab = "5E8D3A21-3333-4444-8555-B66677788899"
)

// fakeTerminal is a terminal app as attn recognizes one: a process named
// as the app above the command it runs, on its terminal, as iTerm2's
// session server sits above a tab's shell. It runs args, exits as they
// do, and passes on the signals a closing terminal sends.
func fakeTerminal(args []string) int {
	if len(args) == 0 {
		return 2
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "fake terminal:", err)
		return 127
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		for s := range signals {
			cmd.Process.Signal(s)
		}
	}()
	if err := cmd.Wait(); err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			return exit.ExitCode()
		}
		return 1
	}
	return 0
}

type osaCall struct {
	Source string
	Args   []string
}

// fakeOsascript is osascript as the board and attn attach run it (-e per
// script line, then the args). It is a shell script so it starts
// instantly, since the board waits for each run before taking the next
// Enter, b or s. It records each run, args one per line ended by a unit
// separator, and answers as the terminal apps answer attn's scripts, or
// fails as macOS does while attn may not control iTerm2.
const fakeOsascript = `#!/bin/sh
dir=${TMPDIR:?}
call=$(for arg in "$@"; do printf '%s\037' "$arg"; done)
printf '%s\n' "$call" >> "$dir/` + callsName + `"
if [ -e "$dir/` + denyName + `" ]; then
	echo '0:1: execution error: Not authorized to send Apple events to iTerm2. (-1743)' >&2
	exit 1
fi
case "$*" in
*'return id of focused terminal'*) printf ` + fakeGhosttyTab + ` ;;
*'create tab'* | *'split vertically'*) printf opened ;;
*'write text'*) printf typed ;;
*) printf focused ;;
esac
`

type shellReport struct {
	Argv0 string `json:"argv0"`
	Cwd   string `json:"cwd"`
	PWD   string `json:"pwd"`
}

// fakeShell is $SHELL as attn shell runs it: it records how it was started
// and exits.
func fakeShell() int {
	cwd, err := os.Getwd()
	if err != nil {
		return 1
	}
	b, err := json.Marshal(shellReport{Argv0: os.Args[0], Cwd: cwd, PWD: os.Getenv("PWD")})
	if err != nil || os.WriteFile(os.Getenv(shellReportEnv), b, 0o600) != nil {
		return 1
	}
	return 0
}

// TestEnterHosted runs the real board in a fake iTerm2, with a fake
// osascript, against agents attn new started, each open in one place at
// most. It covers o (open a tab running attn attach, then go to it), b
// (the split beside the board, taking the agent from its tab, then
// switching in place to another agent), ⌘D in a tab or split (iTerm2
// reruns its command, which opens your shell beside the agent), attn
// attach from inside the split, the card's "where" line, s (attn shell
// --hold in a split, and its failure with the folder gone), and o with
// scripting denied. No script ever holds an agent's title or folder.
func TestEnterHosted(t *testing.T) {
	e := enterSetup(t)
	h, srv, fakes, bin, env, work, report := e.home, e.srv, e.fakes, e.bin, e.env, e.work, e.report
	terminalApp := e.app(t, fakeTerminalName)
	out, code := attn(t, bin, env, "new", work)
	id, run := startedAgent(t, out, code)
	b := startBoardWith(t, exec.Command(terminalApp, bin), env)
	b.waitFor(t, "⏎  open here   o  open in a tab ↗   b  open beside ↗")
	// The card says where the agent is, at the right of its folder's line,
	// as it moves: shown nowhere yet, detached.
	b.waitFor(t, "e2e project   detached ▏")
	boardTTY := ttyOf(t, b.cmd.Process.Pid)

	// o with no terminal showing the agent opens a tab of the board's window
	// running attn attach with its id and the home.
	calls := pressFor(t, b, "o", fakes, 1)
	attachLine := "/usr/bin/env ATTN_HOME=" + h.Path + " " + bin + " attach " + id
	if c := calls[0]; !strings.Contains(c.Source, "create tab with default profile command commandLine") || !slices.Equal(c.Args, []string{boardTTY, attachLine}) {
		t.Fatalf("o ran a script with %q, want %q", c.Args, []string{boardTTY, attachLine})
	}

	// The tab's command opens the agent and notes its iTerm2 session and tab
	// from ITERM_SESSION_ID: a tab of the board's window (w0), not the
	// board's own (t2).
	tab := runIn(t, exec.Command(terminalApp, strings.Fields(attachLine)...), append(slices.Clone(env), "ITERM_SESSION_ID=w0t3p0:"+fakeITermTab))
	tab.waitFor(t, "the agent's screen in the tab", func(s string) bool { return strings.Contains(s, hostedMark) })
	viewers := shownIn(t, srv, run, 1)
	if viewers[0].ID != fakeITermTab || viewers[0].Beside != "" || viewers[0].Tab != "w0t3" {
		t.Errorf("the tab, as attn attach noted it: %+v, want session %q of tab w0t3, no board's", viewers[0], fakeITermTab)
	}
	b.waitFor(t, "e2e project   in a tab ▏")

	// ⌘D in the tab: iTerm2 reruns the tab's command in a new pane, which
	// opens your shell in the agent's folder and leaves the agent and its
	// note as they were.
	shellBeside(t, terminalApp, attachLine, env, "ITERM_SESSION_ID=w0t3p1:"+fakeBesideTab, report, work)
	if v := shownIn(t, srv, run, 1); v[0] != viewers[0] || tab.wrote("[detached") {
		t.Errorf("the agent, after ⌘D in its tab: shown in %+v, the tab detached %v; want the tab alone, as it was", v, tab.wrote("[detached"))
	}

	// o again focuses the tab showing it, by session id, or tty if iTerm2
	// has none: one script, never asking for a session alone.
	calls = pressFor(t, b, "o", fakes, 2)
	focusing := []string{viewers[0].TTY, fakeITermTab}
	if c := calls[1]; !strings.Contains(c.Source, "select session s of tab t of window id windowID") || strings.Contains(c.Source, "repeat with s in sessions") ||
		!slices.Equal(c.Args, focusing) {
		t.Errorf("o again ran a script with %q, want the focusing one with %q", c.Args, focusing)
	}

	// Once the daemon says the tab shows it, the status bar says Enter goes
	// to it, and offers no o, which does the same.
	b.waitFor(t, "⏎  go to it ↗   b  open beside ↗")

	// b with no split yet opens one running attn attach --beside the board's
	// terminal, which takes the agent from its tab: the tab's attn attach
	// exits 0, as ctrl+\ ends it, and the split's says so.
	calls = pressFor(t, b, "b", fakes, 3)
	splitLine := "/usr/bin/env ATTN_HOME=" + h.Path + " " + bin + " attach --beside " + boardTTY + " " + id
	if c := calls[2]; !strings.Contains(c.Source, "split vertically with default profile command commandLine") || !slices.Equal(c.Args, []string{boardTTY, splitLine}) {
		t.Fatalf("b ran a script with %q, want the split's with %q", c.Args, []string{boardTTY, splitLine})
	}
	split := runIn(t, exec.Command(terminalApp, strings.Fields(splitLine)...), append(slices.Clone(env), "ITERM_SESSION_ID=w0t2p1:"+fakeSplitTab))
	split.waitFor(t, "the agent's screen in the split", func(s string) bool { return strings.Contains(s, hostedMark) })
	if err := tab.exited(t); err != nil || !tab.wrote("[detached") {
		t.Errorf("the tab, as the split took the agent: exited %v, said it detached %v; want exit 0, saying so", err, tab.wrote("[detached"))
	}
	if !split.wrote("was open in another terminal") {
		t.Error("the split's attn attach didn't say it took the agent from another terminal")
	}
	inSplit := shownIn(t, srv, run, 1)[0]
	if inSplit.Beside != boardTTY || inSplit.ID != fakeSplitTab || inSplit.Tab != "w0t2" {
		t.Errorf("the split, as attn attach noted it: %+v, want the board's %s and session %q of tab w0t2", inSplit, boardTTY, fakeSplitTab)
	}
	b.waitFor(t, "e2e proje…  in a split ▏") // the folder cut for it

	// ⌘D in the split does the same, leaving the agent in the split.
	shellBeside(t, terminalApp, splitLine, env, "ITERM_SESSION_ID=w0t2p2:"+fakeBesideTab, report, work)
	if v := shownIn(t, srv, run, 1); v[0] != inSplit {
		t.Errorf("the agent, after ⌘D in the split: shown in %+v, want the split alone, as it was", v)
	}

	// b on a second agent switches the split to it in place, opening no
	// split, and focuses it by tty and id; the first is shown nowhere. b
	// again, and o, go there.
	work2 := filepath.Join(filepath.Dir(work), "e2e second")
	if err := os.Mkdir(work2, 0o700); err != nil {
		t.Fatal(err)
	}
	out, code = attn(t, bin, env, "new", work2, "--", "--second")
	_, run2 := startedAgent(t, out, code)
	b.send(t, "/second\r")
	b.waitFor(t, "1 of 2 match")
	toSplit := []string{inSplit.TTY, fakeSplitTab}
	for i, key := range []string{"b", "b", "o"} {
		calls = pressFor(t, b, key, fakes, 4+i)
		if c := calls[3+i]; !strings.Contains(c.Source, "select session s of tab t of window id windowID") || !slices.Equal(c.Args, toSplit) {
			t.Errorf("%q on the second agent ran a script with %q, want the focusing one with %q", key, c.Args, toSplit)
		}
	}
	split.waitFor(t, "the second agent in the split", func(s string) bool { return strings.Contains(s, `"--second"`) })
	if v := shownIn(t, srv, run2, 1)[0]; v.TTY != inSplit.TTY || v.Beside != boardTTY || v.ID != fakeSplitTab {
		t.Errorf("the second agent shown in %+v, want the split, its note with it", v)
	}
	shownIn(t, srv, run, 0)
	b.waitFor(t, "e2e second  in a split ▏")

	// ⌘D in the split showing the second agent reruns the split's line (with
	// the first agent's id), which opens your shell in the second agent's
	// folder; the first agent stays shown nowhere.
	inSplit2 := shownIn(t, srv, run2, 1)[0]
	shellBeside(t, terminalApp, splitLine, env, "ITERM_SESSION_ID=w0t2p2:"+fakeBesideTab, report, work2)
	if v := shownIn(t, srv, run2, 1); v[0] != inSplit2 {
		t.Errorf("the second agent, after ⌘D in the split: shown in %+v, want the split alone, as it was", v)
	}
	shownIn(t, srv, run, 0)

	// Open the first agent in a tab again, then attach it from inside the
	// split, as a ! command would: the split switches to it, the tab lets go,
	// and the split's note moves with it, so b on the second agent switches
	// the split back in place.
	b.send(t, "\x1b")
	b.waitForAgents(t, 2)
	b.send(t, "/project\r")
	b.waitFor(t, "1 of 2 match")
	b.waitFor(t, "e2e project   detached ▏")
	calls = pressFor(t, b, "o", fakes, 7)
	if c := calls[6]; !strings.Contains(c.Source, "create tab with default profile command commandLine") || !slices.Equal(c.Args, []string{boardTTY, attachLine}) {
		t.Fatalf("o on the agent shown nowhere ran a script with %q, want the tab's with %q", c.Args, []string{boardTTY, attachLine})
	}
	tab = runIn(t, exec.Command(terminalApp, strings.Fields(attachLine)...), append(slices.Clone(env), "ITERM_SESSION_ID=w0t3p0:"+fakeITermTab))
	tab.waitFor(t, "the agent's screen in the tab", func(s string) bool { return strings.Contains(s, hostedMark) })
	if v := shownIn(t, srv, run, 1)[0]; v.ID != fakeITermTab || v.Beside != "" {
		t.Errorf("the tab, as attn attach noted it: %+v, want session %q, no board's", v, fakeITermTab)
	}
	b.waitFor(t, "e2e project   in a tab ▏")
	// ⌘D in the split again opens the shell beside the second agent; the tab
	// keeps the first.
	shellBeside(t, terminalApp, splitLine, env, "ITERM_SESSION_ID=w0t2p3:"+fakeBesideTab, report, work2)
	if v := shownIn(t, srv, run, 1)[0]; v.ID != fakeITermTab || tab.wrote("[detached") {
		t.Errorf("the first agent, after ⌘D in the split: shown in %+v, its tab detached %v; want its tab still", v, tab.wrote("[detached"))
	}
	if out, code := attn(t, bin, append(slices.Clone(env), insidePane(t, srv, run2)...), "attach", id); code != 0 {
		t.Fatalf("attn attach from inside the split: exit %d: %s", code, out)
	}
	if err := tab.exited(t); err != nil || !tab.wrote("[detached") {
		t.Errorf("the tab, as the split took the agent from inside: exited %v, said it detached %v; want exit 0, saying so", err, tab.wrote("[detached"))
	}
	if v := shownIn(t, srv, run, 1)[0]; v.TTY != inSplit.TTY || v.Beside != boardTTY || v.ID != fakeSplitTab {
		t.Errorf("the first agent, attached from inside the split, shown in %+v, want the split, its note with it", v)
	}
	shownIn(t, srv, run2, 0)
	b.waitFor(t, "e2e proje…  in a split ▏")
	b.send(t, "\x1b")
	b.waitForAgents(t, 2)
	b.send(t, "/second\r")
	b.waitFor(t, "1 of 2 match")
	calls = pressFor(t, b, "b", fakes, 8)
	if c := calls[7]; !strings.Contains(c.Source, "select session s of tab t of window id windowID") || !slices.Equal(c.Args, toSplit) {
		t.Errorf("b on the second agent, the split switched from inside, ran a script with %q, want the focusing one with %q", c.Args, toSplit)
	}
	if v := shownIn(t, srv, run2, 1)[0]; v.TTY != inSplit.TTY || v.Beside != boardTTY {
		t.Errorf("the second agent shown in %+v, want the split again", v)
	}
	shownIn(t, srv, run, 0)

	// With the first agent shown nowhere, o opens a tab; s splits the board's
	// session running attn shell --hold, which opens a login shell in the
	// agent's folder.
	b.send(t, "\x1b")
	b.waitForAgents(t, 2)
	b.send(t, "/project\r")
	b.waitFor(t, "1 of 2 match")
	calls = pressFor(t, b, "o", fakes, 9)
	if c := calls[8]; !strings.Contains(c.Source, "create tab with default profile command commandLine") || !slices.Equal(c.Args, []string{boardTTY, attachLine}) {
		t.Errorf("o on the agent shown nowhere ran a script with %q, want the tab's with %q", c.Args, []string{boardTTY, attachLine})
	}
	calls = pressFor(t, b, "s", fakes, 10)
	shellLine := "/usr/bin/env ATTN_HOME=" + h.Path + " " + bin + " shell --hold " + id
	if c := calls[9]; !strings.Contains(c.Source, "split vertically with default profile command commandLine") || !slices.Equal(c.Args, []string{boardTTY, shellLine}) {
		t.Errorf("s ran a script with %q, want %q", c.Args, []string{boardTTY, shellLine})
	}
	words := strings.Fields(shellLine)
	sh := runIn(t, exec.Command(words[0], words[1:]...), env)
	if err := sh.exited(t); err != nil {
		t.Errorf("attn shell exited %v", err)
	}
	if r := readShellReport(t, report); r.Argv0 != "-"+fakeShellName || !samePath(r.Cwd, work) || r.PWD != work || !sh.wrote("\x1b]2;shell · e2e hosted session\x07") {
		t.Errorf("the shell: %+v, in its folder %v, titled %v", r, samePath(r.Cwd, work), sh.wrote("\x1b]2;shell · "))
	}

	// With the folder gone, s opens nothing and says so; the split's line,
	// run anyway, says why and waits for Enter, since the split would close
	// with it.
	if err := os.RemoveAll(work); err != nil {
		t.Fatal(err)
	}
	pressUntil(t, b, "s", "folder is gone")
	if n := len(readCalls(t, fakes)); n != 10 {
		t.Errorf("s with the folder gone ran osascript: %d runs, want 10", n)
	}
	// Read what it wrote, not the screen: the message holds the folder's long
	// $TMPDIR path, which the screen wraps mid-word.
	held := runIn(t, exec.Command(words[0], words[1:]...), env)
	waitUntil(t, "attn shell saying why", func() bool {
		return held.wrote("is gone") && held.wrote("Press Enter to close.")
	})
	select {
	case err := <-held.done:
		t.Fatalf("attn shell exited before Enter: %v", err)
	default:
	}
	held.send(t, "\r")
	if exit, ok := errors.AsType[*exec.ExitError](held.exited(t)); !ok || exit.ExitCode() != 1 {
		t.Errorf("attn shell, once Enter was pressed: %v, want exit status 1", exit)
	}

	// When macOS denies attn control of iTerm2, o says so, with the command
	// that opens the agent.
	if err := os.WriteFile(filepath.Join(fakes, denyName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	pressFor(t, b, "o", fakes, 11)
	b.waitFor(t, "attn attach "+id+" opens")
	b.waitFor(t, "Automation")

	for _, c := range readCalls(t, fakes) {
		if text := c.Source + strings.Join(c.Args, " "); strings.Contains(text, "e2e hosted session") || strings.Contains(text, work) || strings.Contains(text, work2) {
			t.Errorf("a script holds an agent's title or folder: %q", c.Args)
		}
	}
	b.send(t, "\x03")
	b.wait(t)
	split.send(t, "\x1c")
	if err := split.exited(t); err != nil {
		t.Errorf("detaching the split: %v", err)
	}
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{"e2e hosted session", work, work2})
}

// readShellReport reads and removes the fake shell's report.
func readShellReport(t *testing.T, report string) shellReport {
	t.Helper()
	var r shellReport
	if b, err := os.ReadFile(report); err != nil || json.Unmarshal(b, &r) != nil {
		t.Fatalf("the shell's report: %v", err)
	}
	if err := os.Remove(report); err != nil {
		t.Fatal(err)
	}
	return r
}

// shellBeside runs line, a tab's or split's command, in app with session
// as ITERM_SESSION_ID, as iTerm2's ⌘D reruns it in a pane of the same
// tab. attn attach there runs your (fake) login shell in dir, titled
// after the agent, and says nothing of taking it over.
func shellBeside(t *testing.T, app, line string, env []string, session, report, dir string) {
	t.Helper()
	sh := runIn(t, exec.Command(app, strings.Fields(line)...), append(slices.Clone(env), session))
	if err := sh.exited(t); err != nil {
		t.Errorf("attn attach in a pane of the agent's tab exited %v", err)
	}
	r := readShellReport(t, report)
	if r.Argv0 != "-"+fakeShellName || !samePath(r.Cwd, dir) || r.PWD != dir || !sh.wrote("\x1b]2;shell · e2e hosted session\x07") || sh.wrote("was open in another terminal") {
		t.Errorf("attn attach in a pane of the agent's tab: the shell %+v, in its folder %v, titled %v, took it over %v",
			r, samePath(r.Cwd, dir), sh.wrote("\x1b]2;shell · "), sh.wrote("was open in another terminal"))
	}
}

// insidePane is the environment tmux sets in run's pane: $TMUX, naming
// attn's server and the pane's session, and $TMUX_PANE, by which tmux
// finds the terminal showing the pane.
func insidePane(t *testing.T, srv *tmux.Server, run string) []string {
	t.Helper()
	installed, err := srv.Find(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), installed.Path, "-S", srv.Socket(), "display-message", "-p", "-t", "="+run+":", "#{pid} #{session_id} #{pane_id}").Output()
	f := strings.Fields(string(out))
	if err != nil || len(f) != 3 {
		t.Fatalf("find run %s's pane: %v, %q", run, err, out)
	}
	return []string{"TMUX=" + srv.Socket() + "," + f[0] + "," + strings.TrimPrefix(f[1], "$"), "TMUX_PANE=" + f[2]}
}

// shownIn is the terminals showing run, once attn's tmux lists n of them
// within 15 s.
func shownIn(t *testing.T, srv *tmux.Server, run string, n int) []tmux.Viewer {
	t.Helper()
	var viewers []tmux.Viewer
	waitUntil(t, fmt.Sprintf("%d terminals to show %s", n, run), func() bool {
		var err error
		viewers, err = srv.Viewers(context.Background(), run)
		return err == nil && len(viewers) == n
	})
	return viewers
}

// TestNewFromTheBoard runs the board in a fake iTerm2 with no agents: the
// status bar offers N; N opens the picker; Enter on a typed folder has the
// daemon start the fake Claude in attn's tmux and shows it in the board's
// own terminal, running no script; ctrl+\ brings the board back with the
// agent on it.
func TestNewFromTheBoard(t *testing.T) {
	e := enterSetup(t)
	terminalApp := e.app(t, fakeTerminalName)
	b := runIn(t, exec.Command(terminalApp, e.bin), e.env)
	shows := func(text string) func(string) bool { return func(s string) bool { return strings.Contains(s, text) } }
	b.waitFor(t, "the empty board", shows("N  new agent"))
	b.send(t, "N")
	b.waitFor(t, "the picker", shows("New agent"))
	b.send(t, e.work)
	b.waitFor(t, "the folder typed", shows("the folder you typed"))
	b.send(t, "\r")
	b.waitFor(t, "the agent in the board's terminal", func(s string) bool {
		return strings.Contains(s, hostedMark) && strings.Contains(s, tmux.DetachKey+" back to the board")
	})
	agents := agentsOf(t, e.bin, e.env)
	if len(agents) != 1 || !agents[0].Hosted() || !samePath(agents[0].Cwd, e.work) {
		t.Fatalf("the board's agents: %d, want one attn hosts, in the folder typed", len(agents))
	}
	if calls := readCalls(t, e.fakes); len(calls) != 0 {
		t.Errorf("N ran %d scripts, want none", len(calls))
	}
	b.send(t, "\x1c")
	b.waitFor(t, "the board back, the agent on it", func(s string) bool {
		return strings.Contains(s, "⏎  open here") && strings.Contains(s, "e2e hosted se")
	})
	b.send(t, "\x03")
	if err := b.exited(t); err != nil {
		t.Errorf("the board ended: %v", err)
	}
	stopDaemon(t, e.bin, e.env, e.home, daemonPID(t, e.home))
	checkLog(t, e.home, []string{"e2e hosted session", e.work})
}

// TestEnterAdoptedByItsSession runs a session in a fake iTerm2 whose
// environment names its iTerm2 session: attn's hooks report it, the API
// serves it as terminal_id, and Enter runs one focusing script with the
// session's tty and that id, and nothing else of the agent's. Nothing
// logs the id.
func TestEnterAdoptedByItsSession(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h, fakes := shortHome(t), shortDir(t)
	osascript := filepath.Join(fakes, "osascript")
	if err := os.WriteFile(osascript, []byte(fakeOsascript), 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "attn")
	build(t, bin, "-X github.com/samsar/attn/internal/terminal.osascriptPath="+osascript)
	terminalApp := copyAs(t, self, fakes, fakeTerminalName)
	stopDaemonAtEnd(t, h)
	env := append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "TMPDIR=") }),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+t.TempDir(),
		"ATTN_CLAUDE_BIN="+self,
		"PATH="+filepath.Dir(bin)+":/usr/bin:/bin",
		"CLAUDE_CODE_ENTRYPOINT=cli",
		modeEnv+"=claude",
		"TMPDIR="+fakes,
		"TERM=xterm-256color",
		"GORACE=atexit_sleep_ms=0",
	)
	if out, code := attn(t, bin, env, "install", "hooks"); code != 0 {
		t.Fatalf("attn install hooks: exit %d\n%s", code, out)
	}

	tty := openTTY(t)
	tab, send := startHookSessionOn(t, exec.Command(terminalApp, self), append(slices.Clone(env), "ITERM_SESSION_ID=w0t4p1:"+fakeITermTab), tty)
	s := session{pid: childOf(t, tab.Process.Pid), cwd: "/tmp/e2e/in-iterm", name: "in-iterm-name", sessionID: "00000000-0000-4000-8000-0000000000e1", status: "idle"}
	env = append(env, agentsEnv+"="+writeAgents(t, []session{s}))
	send(`SessionStart {"session_id":"` + s.sessionID + `","hook_event_name":"SessionStart","source":"startup"}`)
	a := awaitAgent(t, bin, env, func(a model.Agent) bool { return a.TerminalID != "" })
	if a.TerminalID != fakeITermTab || a.Terminal != model.TerminalITerm2 || a.TTY != tty.Name() {
		t.Fatalf("the agent: terminal %q, on %q, terminal_id %q; want iTerm2, %s, %s", a.Terminal, a.TTY, a.TerminalID, tty.Name(), fakeITermTab)
	}

	b := startBoardWith(t, exec.Command(terminalApp, bin), env)
	b.waitFor(t, "go to its iTerm2 tab")
	calls := pressFor(t, b, "\r", fakes, 1)
	if c := calls[0]; !strings.Contains(c.Source, "select session s of tab t of window id windowID") || !slices.Equal(c.Args, []string{tty.Name(), fakeITermTab}) {
		t.Errorf("Enter ran a script with %q, want the focusing one with %q", c.Args, []string{tty.Name(), fakeITermTab})
	}
	b.send(t, "\x03")
	b.wait(t)
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{fakeITermTab, s.name})
}

// childOf is the pid of pid's first child, within 10 s: the process a fake
// terminal app started.
func childOf(t *testing.T, pid int) int {
	t.Helper()
	var child int
	waitUntil(t, fmt.Sprintf("a child of %d", pid), func() bool {
		procs, err := platform.Processes()
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range procs {
			if p.PPID == pid {
				child = p.PID
				return true
			}
		}
		return false
	})
	return child
}

// enterTest is the setup for an e2e test of Enter on a hosted agent: a
// throwaway home and tmux server (killed at the end, as is the daemon),
// attn built with the fake osascript in fakes (the test's TMPDIR, where
// it records runs), a fake $SHELL reporting to report, a project folder
// work, and the environment attn and its fake claude run in.
type enterTest struct {
	home   home.Home
	srv    *tmux.Server
	fakes  string
	bin    string
	env    []string
	work   string
	report string
}

// enterSetup skips without tmux, and off macOS, where there is no board to
// enter from (boardOnMacOS).
func enterSetup(t *testing.T) enterTest {
	t.Helper()
	boardOnMacOS(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	e := enterTest{home: shortHome(t), fakes: shortDir(t), bin: filepath.Join(t.TempDir(), "attn")}
	e.srv = tmux.New(e.home.Tmux(), tmux.Options{Env: os.Environ()})
	installed, err := e.srv.Find(t.Context())
	if err != nil {
		t.Skipf("no tmux to test with: %v", err)
	}
	shell := copyAs(t, self, e.fakes, fakeShellName)
	osascript := filepath.Join(e.fakes, "osascript")
	if err := os.WriteFile(osascript, []byte(fakeOsascript), 0o700); err != nil {
		t.Fatal(err)
	}
	build(t, e.bin, "-X github.com/samsar/attn/internal/terminal.osascriptPath="+osascript)
	stopDaemonAtEnd(t, e.home)
	t.Cleanup(func() { killTmux(t, e.home, e.srv, installed) })
	hostedDir := t.TempDir()
	e.work, e.report = filepath.Join(t.TempDir(), "e2e project"), filepath.Join(t.TempDir(), "shell.json")
	if err := os.Mkdir(e.work, 0o700); err != nil {
		t.Fatal(err)
	}
	e.env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "TMUX_PANE=") || strings.HasPrefix(kv, "TMPDIR=") || strings.HasPrefix(kv, "SHELL=")
	}),
		"ATTN_HOME="+e.home.Path,
		"CLAUDE_CONFIG_DIR="+t.TempDir(),
		"ATTN_CLAUDE_BIN="+self,
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		hostedEnv+"="+hostedDir,
		"TMPDIR="+e.fakes,
		"SHELL="+shell,
		shellReportEnv+"="+e.report,
		"TERM=xterm-256color",
		"GORACE=atexit_sleep_ms=0",
	)
	return e
}

// app copies this test binary into fakes as the terminal app name.
func (e enterTest) app(t *testing.T, name string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return copyAs(t, self, e.fakes, name)
}

// TestEnterFindsAttachTypedInGhostty runs attn attach by hand in a fake
// Ghostty (TERM_PROGRAM agreeing): it asks Ghostty for the focused
// terminal, passing its script nothing, and notes the answer with the
// run. The board, in Ghostty too, then goes to that terminal on Enter and
// on o by its id alone, opening nothing and moving nothing.
func TestEnterFindsAttachTypedInGhostty(t *testing.T) {
	e := enterSetup(t)
	ghostty := e.app(t, fakeGhosttyName)
	out, code := attn(t, e.bin, e.env, "new", e.work)
	id, run := startedAgent(t, out, code)

	tab := runIn(t, exec.Command(ghostty, e.bin, "attach", id), append(slices.Clone(e.env), "TERM_PROGRAM=ghostty"))
	tab.waitFor(t, "the agent's screen in the terminal", func(s string) bool { return strings.Contains(s, hostedMark) })
	var viewers []tmux.Viewer
	waitUntil(t, "the terminal to show the agent", func() bool {
		var err error
		viewers, err = e.srv.Viewers(context.Background(), run)
		return err == nil && len(viewers) == 1
	})
	if viewers[0].ID != fakeGhosttyTab {
		t.Errorf("the terminal, as attn attach noted it: %q, want %q", viewers[0].ID, fakeGhosttyTab)
	}
	calls := readCalls(t, e.fakes)
	if len(calls) != 1 || !strings.Contains(calls[0].Source, "return id of focused terminal of selected tab of front window") || len(calls[0].Args) != 0 {
		t.Fatalf("attn attach ran %d scripts, the first with %q; want one asking which terminal is focused, given nothing", len(calls), calls)
	}

	b := startBoardWith(t, exec.Command(ghostty, e.bin), e.env)
	b.waitFor(t, "⏎  go to it ↗   b  ")
	for i, key := range []string{"\r", "o"} {
		calls = pressFor(t, b, key, e.fakes, 2+i)
		if c := calls[1+i]; !strings.Contains(c.Source, "focus terminal id wantedID") || strings.Contains(c.Source, "new tab") || !slices.Equal(c.Args, []string{"", "", fakeGhosttyTab, ""}) {
			t.Errorf("%q ran a script with %q, want the focusing one with the terminal's id alone", key, c.Args)
		}
	}
	if v := shownIn(t, e.srv, run, 1)[0]; v.ID != fakeGhosttyTab || tab.wrote("[detached") {
		t.Errorf("the agent, after Enter and o: shown in %+v, its terminal detached %v; want its terminal still", v, tab.wrote("[detached"))
	}
	for _, c := range calls {
		if text := c.Source + strings.Join(c.Args, " "); strings.Contains(text, "e2e hosted session") || strings.Contains(text, e.work) {
			t.Errorf("a script holds the agent's title or folder: %q", c.Args)
		}
	}
	b.send(t, "\x03")
	b.wait(t)
	tab.send(t, "\x1c")
	if err := tab.exited(t); err != nil {
		t.Errorf("detaching: %v", err)
	}
	stopDaemon(t, e.bin, e.env, e.home, daemonPID(t, e.home))
	checkLog(t, e.home, []string{"e2e hosted session", e.work, fakeGhosttyTab})
}

// copyAs copies src into dir as an executable named name: the kernel names
// a process by its file's name.
func copyAs(t *testing.T, src, dir, name string) string {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	path := filepath.Join(dir, name)
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	_, cerr := io.Copy(out, in)
	if err := errors.Join(cerr, out.Close()); err != nil {
		t.Fatal(err)
	}
	return path
}

func build(t *testing.T, path, ldflags string) {
	t.Helper()
	goBuild(t, path, "", ldflags)
}

// shortDir is a directory short enough to hold a socket's path, removed
// when the test ends.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "e2e")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func ttyOf(t *testing.T, pid int) string {
	t.Helper()
	p, err := platform.ProcInfo(pid)
	if err != nil || p.TTY == "" {
		t.Fatalf("the terminal of %d: %q, %v", pid, p.TTY, err)
	}
	return p.TTY
}

// recordedArgs is the arguments of each call of a fake in dir that recorded them
// as fakeOsascript does, in the file name. Only a line that has its end counts:
// sh writes a long one in pieces (macOS's, 1024 bytes at a time).
func recordedArgs(t *testing.T, dir, name string) [][]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	for line := range strings.Lines(string(b)) {
		if whole, ok := strings.CutSuffix(line, "\n"); ok {
			calls = append(calls, strings.Split(strings.TrimSuffix(whole, "\x1f"), "\x1f"))
		}
	}
	return calls
}

// A fake's record is read as it is written: a call counts once all of it is there.
func TestACallHalfWrittenDoesntCount(t *testing.T) {
	dir := t.TempDir()
	const whole = "-e\x1fon run argv\x1f-e\x1fend run\x1f/dev/ttys001\x1f"
	for _, half := range []string{"", "-e\x1f", whole} {
		for _, name := range []string{callsName, rexCallsName} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(whole+"\n"+half), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if calls := readCalls(t, dir); len(calls) != 1 || calls[0].Source != "on run argv\nend run" || !slices.Equal(calls[0].Args, []string{"/dev/ttys001"}) {
			t.Errorf("osascript's calls, with %q of the next: %q", half, calls)
		}
		if calls := readRexCalls(t, dir); len(calls) != 1 || len(calls[0]) != 5 {
			t.Errorf("rex's calls, with %q of the next: %q", half, calls)
		}
	}
}

// readCalls is every call of the fake osascript in dir so far.
func readCalls(t *testing.T, dir string) []osaCall {
	t.Helper()
	recorded := recordedArgs(t, dir, callsName)
	calls := make([]osaCall, 0, len(recorded))
	for _, args := range recorded {
		var source []string
		for len(args) >= 2 && args[0] == "-e" {
			source, args = append(source, args[1]), args[2:]
		}
		calls = append(calls, osaCall{Source: strings.Join(source, "\n"), Args: args})
	}
	return calls
}

// pressFor presses key until the fake osascript in dir has run n times,
// and returns its runs. The board ignores Enter, b or s while a script is
// in flight (a toast says so) and nothing on screen says when it ends, so
// a key pressed too soon is pressed again.
func pressFor(t *testing.T, b *board, key, dir string, n int) []osaCall {
	t.Helper()
	for range 5 {
		b.send(t, key)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			switch calls := readCalls(t, dir); {
			case len(calls) == n:
				return calls
			case len(calls) > n:
				t.Fatalf("osascript ran %d times, want %d", len(calls), n)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	t.Fatalf("osascript never ran a %dth time", n)
	return nil
}

// pressUntil presses key until the board shows text, as pressFor does for
// a key that runs no script.
func pressUntil(t *testing.T, b *board, key, text string) {
	t.Helper()
	for range 5 {
		b.send(t, key)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if strings.Contains(b.screen(), text) {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	t.Fatalf("the board never showed %q", text)
}

// samePath reports whether a and b name one file, links resolved: $TMPDIR
// is a link on macOS.
func samePath(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}
