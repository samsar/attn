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
		if err := CheckReply(ok, HarnessClaude); err != nil {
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
		if err := CheckReply(bad, HarnessClaude); !errors.Is(err, ErrNotReply) {
			t.Errorf("%s: CheckReply = %v, want ErrNotReply", name, err)
		}
	}
	if got := NormalizeReply("a\r\nb\rc\nd"); got != "a\nb\nc\nd" {
		t.Errorf("NormalizeReply = %q", got)
	}
}

// Text attn would type as keys, or a harness would run, is refused in the words
// of the agent's harness; for one attn doesn't reply to, by why it doesn't,
// since no other text would do.
func TestReplyRefusedByHarness(t *testing.T) {
	const how = "; --command sends it"
	for harness, want := range map[string]struct{ key, command string }{
		"":              {"it holds a control character, which would reach Claude as a key", "it begins with ! or /, which Claude takes as a shell command or a slash command" + how},
		HarnessClaude:   {"it holds a control character, which would reach Claude as a key", "it begins with ! or /, which Claude takes as a shell command or a slash command" + how},
		HarnessOpenCode: {HarnessWordsOf(HarnessOpenCode).WhyNoReply("OpenCode"), HarnessWordsOf(HarnessOpenCode).WhyNoReply("OpenCode")},
		"pi":            {"it holds a control character, which would reach pi as a key", "it begins with ! or /, which pi may take as a command" + how},
	} {
		if err := CheckReply("a\x1bb", harness); !errors.Is(err, ErrNotReply) || err.Error() != want.key {
			t.Errorf("%q, a control character: %v\nwant %s", harness, err, want.key)
		}
		if err := CheckCommand(" !ls", harness, how); !errors.Is(err, ErrNotReply) || err.Error() != want.command {
			t.Errorf("%q, a command: %v\nwant %s", harness, err, want.command)
		}
		if err := CheckReply("", harness); err == nil || err.Error() != "there is nothing to send" {
			t.Errorf("%q, nothing: %v", harness, err)
		}
		if err := errors.Join(CheckReply("go on", harness), CheckCommand("go on", harness, how)); err != nil {
			t.Errorf("%q, a reply: %v", harness, err)
		}
	}
}

// A harness's queue takes words alone: neither a command, which it would read as
// words, nor a control character.
func TestCheckReplyForAQueue(t *testing.T) {
	const command = "it begins with ! or /, and Codex's queue takes words, not commands: give it the command in its session"
	for text, want := range map[string]string{
		"go on\n\tand push": "", "use /compact": "",
		"/compact": command, " \n!ls": command, "/a\x1b": command,
		"a\x1bb": "it holds a control character, which attn puts on no queue",
		" ":      "there is nothing to send",
	} {
		switch err := CheckReply(text, HarnessCodex); {
		case want == "" && err != nil, want != "" && (!errors.Is(err, ErrNotReply) || err.Error() != want):
			t.Errorf("%q: %v\nwant %s", text, err, want)
		}
	}
}

// A harness whose Enter could answer what it asks takes no text that could be a
// command or an answer, unless attn doesn't reply to it at all, which says why then.
func TestCheckReplyForAGuardedHarness(t *testing.T) {
	const (
		command = "it begins with ! or /, which Antigravity may take as a command without saying so: give it the command in its session"
		one     = "one character alone could answer something Antigravity asks: say it in a word or more"
	)
	for text, want := range map[string]string{
		"go on\n\tand push": "", "no": "", "12": "",
		"/clear": command, " \n!ls": command,
		"y": one, " 1\n": one, "好": one,
		"a\x1bb": "it holds a control character, which would reach Antigravity as a key",
	} {
		switch err := CheckReply(text, HarnessAntigravity); {
		case want == "" && err != nil, want != "" && (!errors.Is(err, ErrNotReply) || err.Error() != want):
			t.Errorf("%q: %v\nwant %s", text, err, want)
		}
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
