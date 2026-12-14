package terminal

import (
	"bytes"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// The board hands its terminal to attn host signin --board, by attn's path
// and a host's name, inheriting the board's environment; refused, before
// anything runs, where Handover would be, and for what is no host's name.
func TestHereSignIn(t *testing.T) {
	h := &Here{Attn: attnPath}
	ho, err := h.SignIn(t.Context(), "sb6")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{attnPath, "host", "signin", "--board", "--", "sb6"}; !slices.Equal(ho.cmd.Args, want) || ho.cmd.Path != attnPath || ho.cmd.Env != nil {
		t.Errorf("runs %q in %v, want %q in the board's environment", ho.cmd.Args, ho.cmd.Env, want)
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
		if _, err := tt.h.SignIn(t.Context(), tt.host); err == nil || errors.Is(err, ErrCantOpen) != tt.cantRun {
			t.Errorf("%s: %v, ErrCantOpen %v", name, err, tt.cantRun)
		}
	}
}

// The terminal shows what a sign-in prints, as it prints it, between Before
// and After. Why it failed is attn's own word, there or here, ssh's where
// ssh failed, or Claude's last line where it reads as a failure; nothing
// else Claude printed comes to the board: not its link, its prompt, the code
// pasted at it, nor an address.
func TestSignInHandover(t *testing.T) {
	const link, code = "https://claude.invalid/oauth/authorize?e2e", "pasted-code"
	asks := `printf 'Use the url below to sign in:\r\n\r\n` + link + `\r\n\r\nPaste code here if prompted > '; `
	for _, tt := range []struct {
		name, script, said string
		exit               int
	}{
		{"signed in", asks + `printf '` + code + `\r\n\r\nLogin successful.\r\n'`, "", 0},
		{"left at the prompt", asks + `exit 1`, "", 1},
		{"left, the code typed", asks + `printf '` + code + `\r\n'; exit 130`, "", 130},
		{"a code that failed", asks + `printf '` + code + `\r\n\r\n\033[31mOAuth error: invalid code\033[39m\r\n'; exit 1`, "OAuth error: invalid code", 1},
		{"a failure not ended by a line", asks + `printf 'x\r\nLogin failed'; exit 1`, "Login failed", 1},
		{"a failure naming a link", `echo "couldn't open ` + link + `"; exit 1`, "", 1},
		{"a failure naming an address", `echo "someone@example.invalid was denied"; exit 1`, "", 1},
		{"no claude there", `printf "attn: claude isn't on the login PATH here: install Claude Code\r\n"; exit 1`, "claude isn't on the login PATH here: install Claude Code", 1},
		{"attn's refusal here", `echo "attn: sb6: asleep since 10:42" >&2; exit 1`, "sb6: asleep since 10:42", 1},
		{"ssh failing", asks + `echo "client_loop: send disconnect: Broken pipe" >&2; exit 255`, "client_loop: send disconnect: Broken pipe", 255},
		{"ssh's aside, then left", `echo "mux_client_request_session: session request failed" >&2; ` + asks + `exit 1`, "", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := NewSignIn(t.Context(), []string{"/bin/sh", "-c", tt.script})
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
			if tt.exit == 0 {
				if err != nil {
					t.Errorf("Run = %v", err)
				}
				return
			}
			herr, ok := errors.AsType[*HandoverError](err)
			exit, exited := errors.AsType[*exec.ExitError](err)
			if !ok || herr.Said != tt.said || !exited || exit.ExitCode() != tt.exit || !strings.HasPrefix(err.Error(), "attn host signin: ") {
				t.Errorf("Run = %v, want why %q and exit %d", err, tt.said, tt.exit)
			}
			if words := err.Error(); strings.Contains(words, link) || strings.Contains(words, code) {
				t.Errorf("the error tells what Claude printed: %q", words)
			}
		})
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
	if got := s.stdout.text(); got != "last" || len(s.stdout.line) != 0 {
		t.Errorf("the last line is %q", got)
	}
}
