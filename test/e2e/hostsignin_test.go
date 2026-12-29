//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/cvt"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"github.com/creack/pty"
	"golang.org/x/sys/unix"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/platform"
)

// signInStalls names the file by a stand-in's auth that has its sign-in still
// connecting, forever.
const signInStalls = ".connecting"

// signInNodeEnv is the home of the node a stand-in for attn host signin
// tells that the sign-in ended.
const signInNodeEnv = "ATTN_E2E_SIGN_IN_NODE"

// signInsAsked names the file by a stand-in's auth that has a line for each
// sign-in asked of it: ifNeeded, or alone for one that begins whatever Claude
// says there.
const (
	signInsAsked = ".asked"
	ifNeeded     = "--if-needed"
	alone        = "alone"
)

// N in Hosts, on a host whose Claude isn't signed in, hands the board's own
// terminal to the sign-in there: ctrl+c ends one that is still connecting,
// nothing typed at it reaching the board; its link and prompt are on the
// screen, a code that fails brings the board back saying why, and one that works goes
// on to the folder picker on that host, though the node took a moment to ask
// Claude again. Enter in the picker signs in first as well, then starts the
// agent in the folder typed; the palette's row signs in alone. Signed in on the
// host itself since its node last asked, N begins none, says so and goes on.
// Neither link nor code reaches a log, nor stays in the terminal's scrollback.
func TestSignInFromHosts(t *testing.T) {
	boardOnMacOS(t)
	r := newRented(t)
	const sb1 = "sb1-0a1b2c"
	auth := filepath.Join(r.dir, "auth.json")
	dial := slices.Insert(r.dial(t, "sb1"), 2, authEnv+"="+auth)
	there := home.Home{Path: r.homes[len(r.homes)-1]}
	r.edit(t, func(f *rentedFile) { f.Machines = []rentedMachine{{sb1, model.MachineRunning, dial, true}} })
	if err := r.daemon.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.daemon.Config(), []byte("view: full\nhosts:\n  sb1:\n    provider: fake\n    machine: "+sb1+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	signedIn := func(want bool) {
		t.Helper()
		waitUntil(t, fmt.Sprintf("sb1 to say its Claude is signed in: %v", want), func() bool {
			h := hostNamed(t, r.bin, r.env, "sb1", model.HostConnected)
			return len(h.Harnesses) == 1 && h.Harnesses[0].SignedIn != nil && *h.Harnesses[0].SignedIn == want
		})
	}
	signOut := func() {
		t.Helper()
		if err := os.Remove(auth); err != nil {
			t.Fatal(err)
		}
		if err := wire.SignedIn(t.Context(), there.NodeSocket()); err != nil {
			t.Fatal(err)
		}
		signedIn(false)
	}
	signedIn(false)

	b := r.signInBoard(t, auth, there)
	b.waitRow(t, "sb1", "connected", "claude not signed in")
	b.send(t, "j")
	b.waitFor(t, "sb1 selected", showsAll("▌ sb1 connected"))

	asks := func(s string) bool {
		return showsAll("Signing Claude in on sb1", "ctrl+c goes back to the board", "https://claude.invalid/oauth/authorize?e2e", "Paste code here if prompted >")(s) &&
			!strings.Contains(s, "NAME")
	}
	stalls := auth + signInStalls
	if err := os.WriteFile(stalls, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	b.send(t, "N")
	b.waitFor(t, "a sign-in still connecting", showsAll("Signing Claude in on sb1", "connecting as you"))
	waitUntil(t, "ctrl+c to be the sign-in's", func() bool {
		modes, err := term.GetState(b.ptm.Fd()) // the board's terminal, from its other end
		return err == nil && modes.Lflag&unix.ISIG != 0
	})
	b.send(t, "Xy") // which in Hosts destroys a host
	b.waitFor(t, "that typed", showsAll("connecting as youXy"))
	// The terminal tells the sign-in of its new size, and not the board.
	b.emu.Resize(180, 40)
	if err := pty.Setsize(b.ptm, &pty.Winsize{Cols: 180, Rows: 40}); err != nil {
		t.Fatal(err)
	}
	b.send(t, "\x03")
	b.waitFor(t, "Hosts again, as wide as its terminal, the sign-in left", func(s string) bool {
		return showsAll("▌ sb1 connected", "claude not signed in", "Claude still isn't signed in on sb1")(s) &&
			slices.ContainsFunc(strings.Split(s, "\n"), func(line string) bool {
				return strings.Contains(line, "hosts (2)") && ansi.StringWidth(strings.TrimRight(line, " ")) > 170
			})
	})
	if err := os.Remove(stalls); err != nil {
		t.Fatal(err)
	}

	b.send(t, "N")
	b.waitFor(t, "Claude's sign-in in the board's place", asks)
	b.send(t, "wrong\r")
	b.waitFor(t, "Hosts again, and why", showsAll("▌ sb1 connected", "claude not signed in", "Couldn't sign Claude in on sb1: OAuth error: invalid"))

	b.send(t, "N")
	b.waitFor(t, "the sign-in again", asks)
	b.send(t, loginCode+"\r")
	b.waitFor(t, "the picker on sb1", showsAll("New agent", "Claude on sb1"))
	signedIn(true)
	b.send(t, "\x1b")
	b.waitRow(t, "sb1", "connected", "ok")

	signOut()
	b.waitRow(t, "sb1", "connected", "claude not signed in")
	if err := os.WriteFile(auth, []byte(`{"loggedIn":true,"authMethod":"claude.ai"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	b.send(t, "N")
	b.waitFor(t, "the picker on sb1, nothing signed in", showsAll("New agent", "Claude on sb1 says it needs no sign-in now"))
	b.send(t, "\x1b")
	b.waitRow(t, "sb1", "connected", "ok")

	signOut()
	b.waitRow(t, "sb1", "connected", "claude not signed in")
	b.send(t, ":")
	b.send(t, "sign in")
	b.waitFor(t, "the palette's row", showsAll("Sign in Claude on sb1"))
	b.send(t, "\r")
	b.waitFor(t, "the palette's sign-in", asks)
	b.send(t, loginCode+"\r")
	b.waitFor(t, "signed in, and nothing more", func(s string) bool {
		return showsAll("Claude is signed in on sb1", "▌ sb1 connected")(s) && !strings.Contains(s, "New agent")
	})

	signOut()
	b.waitRow(t, "sb1", "connected", "claude not signed in")
	b.send(t, "\x1b")
	b.waitFor(t, "the board", func(s string) bool { return !strings.Contains(s, "hosts (2)") })
	b.send(t, "N")
	b.waitFor(t, "the picker on this machine", showsAll("New agent", "Claude on this machine"))
	b.send(t, "\t\x1b[C")
	b.waitFor(t, "the picker on sb1", showsAll("New agent", "Claude on sb1"))
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b.send(t, dir+"\r")
	b.waitFor(t, "a sign-in from the picker", asks)
	b.send(t, loginCode+"\r")
	awaitRows(t, r.bin, r.env, "the agent in the folder picked, on sb1", func(rows []model.Agent) bool {
		return slices.ContainsFunc(rows, func(a model.Agent) bool { return a.Host == "sb1" && a.Cwd == dir && a.Hosted() })
	})
	// fake reaches sb1 by a command, which has no terminal to attach in.
	b.waitFor(t, "the board back from opening it", showsAll("Couldn't show “"))
	if h := hostNamed(t, r.bin, r.env, "sb1", model.HostConnected); !*h.Harnesses[0].SignedIn {
		t.Error("sb1 says its Claude isn't signed in, after it started one")
	}
	asked, err := os.ReadFile(auth + signInsAsked)
	if want := []string{ifNeeded, ifNeeded, ifNeeded, ifNeeded, alone, ifNeeded}; err != nil || !slices.Equal(strings.Fields(string(asked)), want) {
		t.Errorf("sign-ins asked for: %q, %v; want %q", strings.Fields(string(asked)), err, want)
	}
	b.send(t, "\x03")
	if err := b.exited(t); err != nil {
		t.Errorf("the board ended: %v", err)
	}
	// The main screen, as the board leaves it, and what scrolled off it.
	var onScreen strings.Builder
	onScreen.WriteString(ansi.Strip(b.emu.Render()))
	for i := range b.emu.ScrollbackLen() {
		for x := range b.emu.Width() {
			if c := b.emu.ScrollbackCellAt(x, i); c != nil {
				onScreen.WriteString(c.Content)
			}
		}
	}
	left := onScreen.String()
	private := []string{"oauth/authorize", loginCode, accountEmail}
	for _, s := range append(private, "Signing Claude in") {
		if strings.Contains(left, s) {
			t.Errorf("the terminal is left with %q:\n%s", s, left)
		}
	}

	stopDaemon(t, r.bin, r.env, r.daemon, daemonPID(t, r.daemon))
	checkLog(t, r.daemon, private)
	log, err := os.ReadFile(there.NodeLog())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range private {
		if strings.Contains(string(log), s) {
			t.Errorf("the node's log has %q", s)
		}
	}
}

// signInBoard is the board in Hosts, its attn host signin standing in for
// ssh and attn node sign-in on there, which no test on a Mac reaches: this
// binary (fakeHostSignIn), signing the fake claude of auth in. The board
// runs by a link of its own, since what it runs is put there once it has
// started.
func (r *rented) signInBoard(t *testing.T, auth string, there home.Home) *attached {
	t.Helper()
	built, err := filepath.EvalSymlinks(r.bin)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "attn")
	if err := os.Symlink(built, bin); err != nil {
		t.Fatal(err)
	}
	b := runOn(t, exec.Command(bin), r.env, cvt.NewSafeEmulator(200, 40))
	b.waitFor(t, "the board", showsAll("? keys"))
	script := fmt.Sprintf("#!/bin/sh\ncase \"$1 $2\" in\n'host signin') exec /usr/bin/env %s=signin '%s=%s' '%s=%s' '%s' \"$@\" ;;\nesac\nexec '%s' \"$@\"\n",
		modeEnv, authEnv, auth, signInNodeEnv, there.Path, r.self, built)
	if err := os.WriteFile(bin+".next", []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(bin+".next", bin); err != nil {
		t.Fatal(err)
	}
	b.send(t, "3")
	b.waitRow(t, model.HostLocal, "connected")
	return b
}

// fakeHostSignIn is attn host signin --board -- sb1, with --if-needed or without:
// Claude's sign-in on the terminal it is given, begun, with the flag, only where
// auth doesn't say it is signed in, which its node hears of as it ends, as attn
// node sign-in has it.
func fakeHostSignIn() int {
	args, how := os.Args[1:], alone
	if i := slices.Index(args, ifNeeded); i >= 0 {
		args, how = slices.Delete(slices.Clone(args), i, i+1), ifNeeded
	}
	if want := []string{"host", "signin", "--board", "--", "sb1"}; !slices.Equal(args, want) || !platform.IsTerminal(os.Stdin.Fd()) {
		fmt.Fprintf(os.Stderr, "attn: run as %q, its stdin a terminal: %v\n", os.Args[1:], platform.IsTerminal(os.Stdin.Fd()))
		return 2
	}
	auth := os.Getenv(authEnv)
	f, err := os.OpenFile(auth+signInsAsked, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = fmt.Fprintln(f, how)
		err = errors.Join(err, f.Close())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "attn:", err)
		return 2
	}
	if _, err := os.Stat(auth + signInStalls); err == nil {
		fmt.Print("connecting as you")
		time.Sleep(time.Hour)
	}
	code := model.SignInNotNeeded
	if _, err := os.Stat(auth); how == ifNeeded && err == nil {
		fmt.Println("Claude is signed in (claude.ai) here.")
	} else {
		code = fakeAuthLogin(auth)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := wire.SignedIn(ctx, home.Home{Path: os.Getenv(signInNodeEnv)}.NodeSocket()); err != nil && code == 0 {
		fmt.Fprintln(os.Stderr, "attn: the node didn't hear of it:", err)
		return 1
	}
	return code
}
