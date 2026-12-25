//go:build e2e

package e2e

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The fake codex on a host: this binary, copied there as Codex's installer puts
// one. Nothing of the test's environment reaches it, so its home is Codex's
// default, and it keeps what it records under ~/.e2e/codex. A sign-in ends the
// one it has at once, as Codex's does, and waits until the test has typed its
// code in a browser. Its TUI (openHosted) takes a line from its terminal as an
// answer while it asks something, trusting attn's hooks as it opens, else as a
// prompt, and ends as codexTUI does; and what else a session does from its FIFO, as
// codexHeld says it, with write <type> <json>, a line of its rollout. Its shared
// server (hostCodexServer) is driven over a FIFO of its own.
const (
	hostCodexVersion = "0.180.0"
	// hostCodexAt is where it is on a host, which its login PATH's codex links to.
	hostCodexAt = ".local/lib/codex/releases/rust-v" + hostCodexVersion + "-aarch64-unknown-linux-musl/bin/codex"
	// codexState is where it records, under the home: what it was asked
	// (codexAsked), each a line.
	codexState = hostState + "/codex"
	codexAsked = "asked"
	// codexApproved, a file there, is the code typed in a browser.
	codexApproved = "approved"
	codexCode     = "E2E1-CODEX"
	codexLink     = "https://codex.invalid/device"
	// codexServerFIFO, in its home, is its shared server's.
	codexServerFIFO = "e2e-server"
	// codexAuth is the sign-in in its home, which names the account.
	codexAuth = "auth.json"
)

func codexOnAHost(args []string) int {
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "fake codex:", err)
		return 1
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return fail(err)
	}
	dir, state := filepath.Join(userHome, ".codex"), filepath.Join(userHome, codexState)
	auth := filepath.Join(dir, codexAuth)
	if command := strings.Join(args, " "); slices.Contains([]string{"login status", "login --device-auth", "app-server"}, command) {
		if err := errors.Join(os.MkdirAll(state, 0o700), appendLine(filepath.Join(state, codexAsked), command)); err != nil {
			return fail(err)
		}
		switch command {
		case "login status":
			if _, err := os.Stat(auth); err != nil {
				fmt.Fprintln(os.Stderr, "Not logged in")
				return 1
			}
			fmt.Fprintln(os.Stderr, "Logged in using ChatGPT")
			return 0
		case "login --device-auth":
			err = signHostCodexIn(auth, filepath.Join(state, codexApproved))
		case "app-server":
			err = answerAppServer(dir)
		}
		if err != nil {
			return fail(err)
		}
		return 0
	}
	runs := hostCodexTUI
	if slices.Contains(args, "--managed-daemon") {
		runs = hostCodexServer
	}
	if err := runs(dir, args); err != nil {
		return fail(err)
	}
	return 0
}

// hostCodexServer is Codex's shared server: it runs a thread for each line run
// <text> of its FIFO, working on the text, does the others as codexHeld says,
// and ends at quit.
func hostCodexServer(dir string, _ []string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	lines, err := commandsAt(filepath.Join(dir, codexServerFIFO))
	if err != nil {
		return err
	}
	held := codexHeld{dir: dir, threads: map[string]*os.File{}, commands: map[string]io.Closer{}}
	for lines.Scan() && lines.Text() != "quit" {
		text, runs := strings.CutPrefix(lines.Text(), "run ")
		if !runs {
			_, err = held.do(lines.Text())
		} else if locks, globErr := filepath.Glob(filepath.Join(dir, "thread-writer-locks", "*.lock")); globErr != nil {
			err = globErr
		} else {
			n := len(locks) + 1
			// The lock first: a turn from before it was taken is another process's.
			if held.threads[codexThread(n)], err = openLock(dir, codexThread(n)); err == nil {
				err = writeRollout(codexTest{home: dir}.rollout(n), codexBegin(n, 0, cwd), codexTurn, codexPrompt(text))
			}
		}
		if err != nil {
			return fmt.Errorf("%s: %w", lines.Text(), err)
		}
	}
	return nil
}

// signHostCodexIn is a device code's sign-in, which goes on until approved is
// there.
func signHostCodexIn(auth, approved string) error {
	if err := os.Remove(auth); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	fmt.Printf("1. Open this link in your browser\r\n   %s\r\n\r\n2. Enter this one-time code (expires in 15 minutes)\r\n   %s\r\n", codexLink, codexCode)
	for os.Remove(approved) != nil {
		time.Sleep(50 * time.Millisecond)
	}
	fmt.Print("\r\nSuccessfully logged in\r\n")
	return errors.Join(os.MkdirAll(filepath.Dir(auth), 0o700), os.WriteFile(auth, []byte(accountEmail), 0o600))
}

func hostCodexTUI(dir string, args []string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	c, held := codexTest{home: dir}, codexHeld{dir: dir, threads: map[string]*os.File{}, commands: map[string]io.Closer{}}
	typed, told := make(chan string), make(chan string)
	if held.tui, err = newCodexTUI(dir, typed); err != nil {
		return err
	}
	commands, acks, err := openHosted(dir, args, held)
	if err != nil {
		return err
	}
	go func() {
		for commands.Scan() {
			told <- commands.Text()
		}
	}()
	asks := len(held.threads) == 0
	if asks {
		fmt.Print("Hooks need review\r\n")
	}
	for {
		var line, text string
		var out []byte
		fromTerminal := false
		select {
		case text = <-typed:
			fromTerminal = true
		case line = <-told:
		}
		payload, writes := strings.CutPrefix(line, "write ")
		n := codexNumber(held.threads)
		switch {
		case fromTerminal && asks:
			asks = false
			_, err = held.do("open " + codexThread(1))
			err = errors.Join(err, os.WriteFile(filepath.Join(dir, "config.toml"), []byte("# trusted\n"), 0o600), os.Remove(codexAsks))
			fmt.Print("Trusted all\r\n")
		case fromTerminal:
			begins := []string{codexTurn, codexPrompt(text)}
			if _, statErr := os.Stat(c.rollout(n)); statErr != nil {
				begins = append([]string{codexBegin(n, 0, cwd), `turn_context {"model":"gpt-fake"}`}, begins...)
			}
			if err = writeRollout(c.rollout(n), begins...); err == nil {
				_, err = held.do(c.hook("UserPromptSubmit", n, 0, fmt.Sprintf(`,"prompt":%q`, text)))
			}
		case writes:
			err = writeRollout(c.rollout(n), payload)
		default:
			out, err = held.do(line)
		}
		if !fromTerminal {
			err = errors.Join(err, ackTo(acks, line, out, err))
		}
		if err != nil {
			return fmt.Errorf("%s: %w", line, err)
		}
	}
}

// codexNumber is the number of the one thread held, as codexThread takes it; 0
// for none.
func codexNumber(held map[string]*os.File) (n int) {
	for thread := range held {
		_, _ = fmt.Sscanf(thread[strings.LastIndex(thread, "-")+1:], "%d", &n)
	}
	return n
}
