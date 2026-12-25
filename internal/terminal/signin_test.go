package terminal

import (
	"bytes"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// The board hands its terminal to attn host signin --board, by attn's path
// and a host's name, inheriting the board's environment; refused, before
// anything runs, where Handover would be, and for what is no host's name.
func TestHereSignIn(t *testing.T) {
	h := &Here{Attn: attnPath}
	ho, err := h.SignIn(t.Context(), "sb6", model.HarnessClaude, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{attnPath, "host", "signin", "--board", "--", "sb6"}; !slices.Equal(ho.cmd.Args, want) || ho.cmd.Path != attnPath || ho.cmd.Env != nil {
		t.Errorf("runs %q in %v, want %q in the board's environment", ho.cmd.Args, ho.cmd.Env, want)
	}
	if ho, err = h.SignIn(t.Context(), "sb6", model.HarnessOpenCode, false); err != nil ||
		!slices.Equal(ho.cmd.Args, []string{attnPath, "host", "signin", "--board", "--harness", "opencode", "--", "sb6"}) {
		t.Errorf("OpenCode's runs %q, %v", ho.cmd.Args, err)
	}
	if ho, err = h.SignIn(t.Context(), "sb6", model.HarnessCodex, true); err != nil ||
		!slices.Equal(ho.cmd.Args, []string{attnPath, "host", "signin", "--board", "--harness", "codex", "--if-needed", "--", "sb6"}) {
		t.Errorf("only if it's needed, it runs %q, %v", ho.cmd.Args, err)
	}
	for name, tt := range map[string]struct {
		h       *Here
		host    string
		cantRun bool
	}{
		"in attn's own tmux":  {&Here{Attn: attnPath, InAttnTmux: true}, "sb6", true},
		"without attn's path": {&Here{}, "sb6", true},
		"no host's name":      {h, "sb6; rm -rf ~", false},
		"none":                {h, "", false},
	} {
		if _, err := tt.h.SignIn(t.Context(), tt.host, model.HarnessClaude, false); err == nil || errors.Is(err, ErrCantOpen) != tt.cantRun {
			t.Errorf("%s: %v, ErrCantOpen %v", name, err, tt.cantRun)
		}
	}
}

// The terminal shows what a sign-in prints, as it prints it, between Before
// and After. Why it failed is attn's own word, there or here, why ssh failed,
// how it ended, or Claude's last line where that is words alone; nothing
// else Claude printed comes to the board: not its link, its prompt, the code
// pasted at it, nor an address.
func TestSignInHandover(t *testing.T) {
	const link, code = "https://claude.invalid/oauth/authorize?e2e", "Zm9vYmFyYmF6cXV4#c3RhdGU"
	const again = "attn host signin sb6 in a terminal"
	const withheld = "Claude said why in words that may hold your code or a link: " + again + " shows them"
	asks := `printf 'Use the url below to sign in:\r\n\r\n` + link + `\r\n\r\nPaste code here if prompted > '; `
	for _, tt := range []struct {
		name, script, said string
		left               bool
	}{
		{"signed in", asks + `printf '` + code + `\r\n\r\nLogin successful.\r\n'`, "", false},
		{"left at the prompt", asks + `exit 1`, "", true},
		{"left, the code typed", asks + `printf '` + code + `\r\n'; exit 130`, "", true},
		{"none begun", `printf 'Go on? [y/N] n\r\nNothing changed.\r\n'; exit 4`, "", true},
		{"none begun, the question naming a failure", `printf "attn can't tell whether Codex is signed in here (codex login status exited with status 1). Go on? [y/N] "; exit 4`, "", true},
		{"not needed", `printf 'Codex is signed in (chatgpt) here.\r\n'; exit 5`, "", false},
		{"left by a signal", asks + `kill -INT $$`, "", true},
		{"ssh's aside, then left", `echo "mux_client_request_session: session request failed" >&2; ` + asks + `exit 1`, "", true},
		{"a code that failed", asks + `printf '` + code + `\r\n\r\n\033[31mOAuth error: invalid code\033[39m\r\n'; exit 1`, "OAuth error: invalid code", false},
		{"a failure in a sentence", `echo "Login failed: Request failed with status code 400 (it's expired)."; exit 1`, "Login failed: Request failed with status code 400 (it's expired).", false},
		{"a failure not ended by a line", asks + `printf 'x\r\nLogin failed'; exit 1`, "Login failed", false},
		{"a failure naming a link", `echo "couldn't open ` + link + `"; exit 1`, withheld, false},
		{"a failure naming a link without its scheme", `echo "couldn't open claude.invalid/oauth/authorize?code=e2e"; exit 1`, withheld, false},
		{"a failure naming a query", `echo "invalid request: code=e2e"; exit 1`, withheld, false},
		{"a failure naming the code", `echo "Invalid code: ` + code + `"; exit 1`, withheld, false},
		{"a failure naming a long word", `echo "Invalid code: ABCDEFGHIJKLMNOPQRSTUVWXYZ"; exit 1`, withheld, false},
		{"a failure naming a number too long to be a status", `echo "Invalid code: 12345678"; exit 1`, withheld, false},
		{"a failure naming an address", `echo "someone@example.invalid was denied"; exit 1`, withheld, false},
		{"no claude there", `printf "attn: claude isn't on the login PATH here: install Claude Code\r\n"; exit 1`, "claude isn't on the login PATH here: install Claude Code", false},
		{"attn's refusal here", `echo "attn: sb6: asleep since 10:42" >&2; exit 1`, "sb6: asleep since 10:42", false},
		{"attn's refusal, and its help", `printf "attn: unknown flag: --board\nRun 'attn host signin --help' for usage.\n" >&2; exit 2`, "unknown flag: --board", false},
		{"attn's word long before", `echo "attn: one"; ` + asks + `echo two; echo three; exit 1`, "", true},
		{"another status", asks + `exit 127`, "it ended with exit status 127: " + again + " shows more", false},
		{"ended by a signal", asks + `kill -KILL $$`, "it was ended by a signal (killed): " + again + " shows more", false},
		{"ssh failing", asks + `echo "client_loop: send disconnect: Broken pipe" >&2; exit 255`, "ssh lost its connection to sb6", false},
		{"ssh failing, saying nothing", asks + `exit 255`, "ssh to sb6 failed: attn doctor --host sb6 looks into it", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := NewSignIn(t.Context(), "sb6", model.HarnessClaude, []string{"/bin/sh", "-c", tt.script})
			h.Before, h.After = "<before>", "<after>"
			var out bytes.Buffer
			h.SetStdin(strings.NewReader(""))
			h.SetStdout(&out)
			h.SetStderr(&out)
			err := h.Run()
			shown, began := strings.CutPrefix(out.String(), h.Before)
			shown, ended := strings.CutSuffix(shown, h.After)
			if !began || !ended || strings.Contains(tt.script, link) && !strings.Contains(shown, link) {
				t.Errorf("the terminal shows %q", out.String())
			}
			notNeeded := tt.name == "not needed"
			if tt.said == "" && !tt.left && !notNeeded {
				if err != nil {
					t.Errorf("Run = %v", err)
				}
				return
			}
			herr, ok := errors.AsType[*HandoverError](err)
			if !ok || herr.Said != tt.said || herr.Left != tt.left || herr.Unchanged != strings.HasPrefix(tt.name, "none begun") || herr.NotNeeded != notNeeded || !strings.HasPrefix(err.Error(), "attn host signin: ") {
				t.Fatalf("Run = %v, want why %q, left %v", err, tt.said, tt.left)
			}
			if strings.ContainsAny(herr.Said, "@=?#/") || strings.Contains(herr.Said, code) {
				t.Errorf("the board is told what Claude printed: %q", herr.Said)
			}
		})
	}
}

// OpenCode's sign-in failing is told as Claude's is: by OpenCode's name, and
// how to run it again for OpenCode.
func TestOpenCodesSignInFailing(t *testing.T) {
	const again = "attn host signin sb6 --harness opencode in a terminal"
	for script, want := range map[string]string{
		`echo "Invalid: https://example.invalid/?k=1"; exit 1`: "OpenCode said why in words that may hold your code or a link: " + again + " shows them",
		`exit 7`: "it ended with exit status 7: " + again + " shows more",
	} {
		h := NewSignIn(t.Context(), "sb6", model.HarnessOpenCode, []string{"/bin/sh", "-c", script})
		h.SetStdin(strings.NewReader(""))
		h.SetStdout(&bytes.Buffer{})
		h.SetStderr(&bytes.Buffer{})
		if herr, ok := errors.AsType[*HandoverError](h.Run()); !ok || herr.Said != want {
			t.Errorf("%s: %v, want %q", script, herr, want)
		}
	}
}

// A sign-in that never ran says so.
func TestSignInCantStart(t *testing.T) {
	h := NewSignIn(t.Context(), "sb6", model.HarnessClaude, []string{filepath.Join(t.TempDir(), "attn"), "host", "signin"})
	var out bytes.Buffer
	h.After = "<after>"
	h.SetStdin(strings.NewReader(""))
	h.SetStdout(&out)
	herr, ok := errors.AsType[*HandoverError](h.Run())
	if !ok || herr.Left || !strings.HasPrefix(herr.Said, "it didn't start: ") || !strings.Contains(herr.Said, "no such file or directory") || !errors.Is(herr, fs.ErrNotExist) {
		t.Errorf("Run = %+v", herr)
	}
	if out.String() != "<after>" {
		t.Errorf("the terminal shows %q", out.String())
	}
}

// Why ssh failed is told of the host as attn names it: ssh's own line names
// it by its destination, or the address that stands for, which is never
// shown of a provider's machine. attn attach's, of an agent there, is told
// the same way, and otherwise as attn or tmux said it.
func TestSSHWhy(t *testing.T) {
	const user, addr = "k3y-s3cret", "vm-0a1b2c.example.invalid"
	for said, want := range map[string]string{
		user + "@" + addr + ": Permission denied (publickey).": "ssh can't log in to sb6 by itself: attn host login sb6 asks you",
		"Received disconnect from 192.0.2.7 port 22:2: Too many authentication failures": "ssh offers sb6 more keys than it allows: set IdentitiesOnly yes for it in your ssh config, " +
			"or attn host login sb6 --no-keys asks you",
		"ssh: Could not resolve hostname " + addr + ": nodename nor servname provided":         "ssh couldn't reach sb6: no such address",
		"ssh: connect to host " + addr + " port 22: Connection refused":                        "ssh couldn't reach sb6: the connection was refused",
		"ssh: connect to host " + addr + " port 22: Operation timed out":                       "ssh couldn't reach sb6: it didn't answer in time",
		"ssh: connect to host closed.example.invalid port 22: Operation timed out":             "ssh couldn't reach sb6: it didn't answer in time",
		"ssh: connect to host " + addr + " port 22: No route to host":                          "ssh couldn't reach sb6: no way there from this network",
		"ssh: connect to host " + addr + " port 22: Network is unreachable":                    "ssh couldn't reach sb6: no way there from this network",
		"Host key verification failed.":                                                        "ssh won't take sb6's host key, new to it or changed",
		"No ED25519 host key is known for " + addr + " and you have requested strict checking": "ssh won't take sb6's host key, new to it or changed",
		"Connection closed by 192.0.2.7 port 22":                                               "ssh lost its connection to sb6",
		"Timeout, server " + addr + " not responding.":                                         "ssh lost its connection to sb6",
		"client_loop: send disconnect: Broken pipe":                                            "ssh lost its connection to sb6",
		"Bad owner or permissions on /Users/" + user + "/.ssh/config":                          "ssh to sb6 failed: attn doctor --host sb6 looks into it",
		"": "ssh to sb6 failed: attn doctor --host sb6 looks into it",
	} {
		h := NewSignIn(t.Context(), "sb6", model.HarnessClaude, []string{"/bin/sh", "-c", `printf '%s\r\n' "$0" >&2; exit 255`, said})
		h.SetStdin(strings.NewReader(""))
		h.SetStdout(&bytes.Buffer{})
		h.SetStderr(&bytes.Buffer{})
		herr, ok := errors.AsType[*HandoverError](h.Run())
		if !ok || herr.Said != want || strings.Contains(herr.Error(), user) || strings.Contains(herr.Error(), addr) {
			t.Errorf("a sign-in, ssh saying %q: %v, want %q", said, herr, want)
		}

		a := NewHandover(t.Context(), []string{"/bin/sh", "-c", `printf '%s\r\n' "$0"; exit 255`, said})
		a.SetStdin(strings.NewReader(""))
		a.SetStdout(&bytes.Buffer{})
		herr, ok = errors.AsType[*HandoverError](a.Run())
		if !ok || herr.Why("sb6") != want || herr.Why("") != herr.Said {
			t.Errorf("attn attach, ssh saying %q: %q, want %q", said, herr.Why("sb6"), want)
		}
	}
	own := &HandoverError{Said: "a-000000000002 has ended", Err: errors.New("exit status 1")}
	if got := own.Why("sb6"); got != own.Said {
		t.Errorf("attn's own words on sb6: %q", got)
	}
}

// However much a sign-in prints, the board keeps no more of it than maxSaid
// a line.
func TestSignInKeepsALine(t *testing.T) {
	var s shown
	stdout, _ := s.streams()
	for range 3 {
		if _, err := stdout.Write(bytes.Repeat([]byte("x"), maxSaid)); err != nil {
			t.Fatal(err)
		}
	}
	if len(s.stdout.line) != maxSaid || len(s.stdout.last) != 0 {
		t.Errorf("kept %d bytes, and %d of the line before", len(s.stdout.line), len(s.stdout.last))
	}
	if _, err := stdout.Write([]byte("\nfirst\n\n  \nlast\n")); err != nil {
		t.Fatal(err)
	}
	if got := plain(s.stdout.last); got != "last" || len(s.stdout.line) != 0 {
		t.Errorf("the last line is %q", got)
	}
}
