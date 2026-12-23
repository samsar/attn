package terminal

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
)

// The board hands its terminal to attn host login --board, by attn's path
// and a host's name, and the destination of one attn doesn't hold yet;
// refused, before anything runs, where Handover would be, and for what is no
// host's name.
func TestHereLogin(t *testing.T) {
	h := &Here{Attn: attnPath}
	for _, tt := range []struct {
		dest, run string
		argv      []string
	}{
		{"", "attn host login vm", []string{attnPath, "host", "login", "vm", "--board"}},
		{"dev@vm.example", "attn host login vm --ssh dev@vm.example", []string{attnPath, "host", "login", "vm", "--board", "--ssh", "dev@vm.example"}},
	} {
		ho, err := h.Login(t.Context(), "vm", tt.dest)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(ho.cmd.Args, tt.argv) || ho.cmd.Path != attnPath || ho.cmd.Env != nil {
			t.Errorf("runs %q in %v, want %q in the board's environment", ho.cmd.Args, ho.cmd.Env, tt.argv)
		}
		if got := LoginCommand("vm", tt.dest); got != tt.run {
			t.Errorf("run yourself: %q, want %q", got, tt.run)
		}
	}
	for name, tt := range map[string]struct {
		h       *Here
		host    string
		cantRun bool
	}{
		"in attn's own tmux":  {&Here{Attn: attnPath, InAttnTmux: true}, "vm", true},
		"without attn's path": {&Here{}, "vm", true},
		"no host's name":      {h, "vm; rm -rf ~", false},
	} {
		if _, err := tt.h.Login(t.Context(), tt.host, ""); err == nil || errors.Is(err, ErrCantOpen) != tt.cantRun {
			t.Errorf("%s: %v, ErrCantOpen %v", name, err, tt.cantRun)
		}
	}
}

// Why a login failed is attn's own word, or that ssh failed and the command
// that shows what it said: nothing ssh asked or said comes to the board.
func TestLoginHandover(t *testing.T) {
	const run = "attn host login vm --ssh dev@vm.example in a terminal"
	for _, tt := range []struct {
		name, script, said string
		left               bool
	}{
		{"logged in", `echo "Welcome to vm"`, "", false},
		{"wrong three times", `echo "dev@vm.example: Permission denied (password)." >&2; exit 255`, "ssh failed: " + run + " shows what it says", false},
		{"ssh saying nothing", `exit 255`, "ssh failed: " + run + " shows what it says", false},
		{"left", `echo "dev@vm.example's password:"; exit 130`, "", true},
		{"left by a signal", `kill -INT $$`, "", true},
		{"attn's refusal", `echo "attn: vm: asleep since 10:42" >&2; exit 1`, "vm: asleep since 10:42", false},
		{"another status", `echo "dev@vm.example's password:"; exit 3`, "it ended with exit status 3: " + run + " shows more", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := NewLogin(t.Context(), "vm", "dev@vm.example", []string{"/bin/sh", "-c", tt.script})
			var out bytes.Buffer
			h.SetStdin(strings.NewReader(""))
			h.SetStdout(&out)
			h.SetStderr(&out)
			err := h.Run()
			if tt.name == "logged in" {
				if err != nil || !strings.Contains(out.String(), "Welcome to vm") {
					t.Errorf("%v, the terminal shows %q", err, out.String())
				}
				return
			}
			e, ok := errors.AsType[*HandoverError](err)
			if !ok || e.What != "attn host login" || e.Said != tt.said || e.Left != tt.left {
				t.Errorf("%+v, want %q, left %v", err, tt.said, tt.left)
			}
		})
	}
}
