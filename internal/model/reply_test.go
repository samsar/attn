package model

import (
	"errors"
	"strings"
	"testing"
)

// Claude's normalization of a prompt (line breaks, trimmed ends,
// whitespace runs, stripped invisible characters) leaves its hash the
// same; any other change doesn't.
func TestPromptHash(t *testing.T) {
	reply := "first line\nsecond\tline 🙂"
	for _, same := range []string{
		"first line\r\nsecond\tline 🙂",
		"  first line\nsecond line 🙂\n",
		"first line\n\nsecond   line\u200b 🙂",
		"first\u2066 line\nsecond line 🙂\ufe0f",
	} {
		if PromptHash(same) != PromptHash(reply) {
			t.Errorf("%q hashes otherwise than %q", same, reply)
		}
	}
	for _, other := range []string{"first line second line", "First line\nsecond line 🙂", "first line\nsecond line 🙃", ""} {
		if PromptHash(other) == PromptHash(reply) {
			t.Errorf("%q hashes as %q", other, reply)
		}
	}
	if h := PromptHash(reply); len(h) != 32 || strings.Contains(h, "line") {
		t.Errorf("PromptHash = %q, want 32 hex digits", h)
	}
}

// A reply must be non-blank, short enough, UTF-8, and free of control
// characters other than tabs and line breaks.
func TestCheckReply(t *testing.T) {
	for _, ok := range []string{"yes", "a\tb\nc", "日本語 🙂", strings.Repeat("x", MaxReplyBytes)} {
		if err := CheckReply(ok); err != nil {
			t.Errorf("CheckReply(%.20q) = %v", ok, err)
		}
	}
	for name, bad := range map[string]string{
		"blank":     " \n\t ",
		"too long":  strings.Repeat("x", MaxReplyBytes+1),
		"not UTF-8": string([]byte{0xff}),
		"an escape": "a\x1b[201~b",
		"a CR":      "a\rb",
		"a C1":      "a\u0085b",
	} {
		if err := CheckReply(bad); !errors.Is(err, ErrNotReply) {
			t.Errorf("%s: CheckReply = %v, want ErrNotReply", name, err)
		}
	}
	if got := NormalizeReply("a\r\nb\rc\nd"); got != "a\nb\nc\nd" {
		t.Errorf("NormalizeReply = %q", got)
	}
}

// A reply beginning with ! or /, past its spaces, is a command to Claude.
func TestIsCommand(t *testing.T) {
	for text, want := range map[string]bool{
		"!ls": true, "/compact": true, "  \n/clear": true, "\t!git status": true,
		"yes": false, "use ! here": false, "a/b": false, "": false,
	} {
		if got := IsCommand(text); got != want {
			t.Errorf("IsCommand(%q) = %v, want %v", text, got, want)
		}
	}
}

// Only a reply that failed with ReplyOpenInTerminal is open in a terminal.
func TestOperationOpenInTerminal(t *testing.T) {
	for _, tt := range []struct {
		op   Operation
		want bool
	}{
		{Operation{State: OperationFailed, Detail: ReplyOpenInTerminal}, true},
		{Operation{State: OperationFailed, Detail: "it isn't taking a paste at its prompt"}, false},
		{Operation{State: OperationUnconfirmed, Detail: ReplyOpenInTerminal}, false},
		{Operation{State: OperationDelivered}, false},
	} {
		if got := tt.op.OpenInTerminal(); got != tt.want {
			t.Errorf("%+v: OpenInTerminal = %v, want %v", tt.op, got, tt.want)
		}
	}
}
