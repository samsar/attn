package terminal

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/samsar/attn/internal/procutil"
)

// osascript gets each script line as its own -e, then the args, with a
// timeout and capped output, and the args never in the script.
func TestOsascriptCmd(t *testing.T) {
	cmd := osascriptCmd("on run argv\n\treturn item 1 of argv\nend run\n", []string{"/dev/ttys003", "-v"})
	want := []string{"-e", "on run argv", "-e", "\treturn item 1 of argv", "-e", "end run", "/dev/ttys003", "-v"}
	if cmd.Path != "/usr/bin/osascript" || !slices.Equal(cmd.Args, want) {
		t.Errorf("osascript %v %q, want /usr/bin/osascript %q", cmd.Path, cmd.Args, want)
	}
	if cmd.Timeout != scriptTimeout || cmd.MaxStdout == 0 || cmd.MaxStderr == 0 {
		t.Errorf("bounds: %+v", cmd)
	}
}

// osascript gets the locale and the variables any process expects from
// the board's environment, and nothing else.
func TestScriptEnv(t *testing.T) {
	env := []string{
		"HOME=/Users/test", "PATH=/usr/bin:/bin", "LANG=en_US.UTF-8", "LC_CTYPE=UTF-8", "__CF_USER_TEXT_ENCODING=0x1F5:0x0:0x0",
		"GITHUB_TOKEN=ghp_test", "ANTHROPIC_API_KEY=sk-test", "ATTN_HOME=/tmp/attn", "HOMEBREW_PREFIX=/opt/homebrew",
	}
	want := []string{"HOME=/Users/test", "PATH=/usr/bin:/bin", "LANG=en_US.UTF-8", "LC_CTYPE=UTF-8", "__CF_USER_TEXT_ENCODING=0x1F5:0x0:0x0"}
	if got := scriptEnv(env); !slices.Equal(got, want) {
		t.Errorf("scriptEnv = %q, want %q", got, want)
	}
}

// An AppleScript error number is read only from the end of osascript's
// message.
func TestErrorNumber(t *testing.T) {
	tests := []struct {
		err  error
		want int
		ok   bool
	}{
		{&procutil.ExitError{Code: 1, Stderr: "123:456: execution error: iTerm2 got an error: Can’t get window 1. (-1728)"}, -1728, true},
		{fmt.Errorf("ask Ghostty: %w: %w", ErrFailed, &procutil.ExitError{Code: 1, Stderr: "execution error: Ghostty got an error: Application isn’t running. (-600)"}), -600, true},
		{&procutil.ExitError{Code: 1, Stderr: "0:5: syntax error: Expected end of line but found identifier. (-2741)"}, -2741, true},
		{&procutil.ExitError{Code: 1, Stderr: "osascript: no such file (2) or something"}, 0, false},
		{&procutil.ExitError{Code: 1}, 0, false},
		{fmt.Errorf("%w after 15s: %w", procutil.ErrTimeout, context.DeadlineExceeded), 0, false},
	}
	for _, tt := range tests {
		if n, ok := ErrorNumber(tt.err); n != tt.want || ok != tt.ok {
			t.Errorf("ErrorNumber(%v) = %d, %v; want %d, %v", tt.err, n, ok, tt.want, tt.ok)
		}
	}
}

// A focusing script's result or failure becomes Focus's errors, or the
// app's id for the focused tab; an AppleScript error never reaches the
// user verbatim.
func TestFocused(t *testing.T) {
	denied := &procutil.ExitError{Code: 1, Stderr: "123:456: execution error: Not authorized to send Apple events to iTerm2. (-1743)"}
	unasked := &procutil.ExitError{Code: 1, Stderr: "execution error: Not allowed to ask. (-1744)"}
	other := &procutil.ExitError{Code: 1, Stderr: "execution error: iTerm2 got an error: Can’t get window 1. (-1728)"}
	timedOut := fmt.Errorf("%w after 15s: %w", procutil.ErrTimeout, context.DeadlineExceeded)
	const id = "0D5F2A6E-1111-4222-8333-944455556666"
	tests := []struct {
		out    string
		err    error
		wantID string
		want   error
	}{
		{id, nil, id, nil},
		{"focused", nil, "", nil},
		{"none", nil, "", ErrNotFound},
		{"several", nil, "", ErrAmbiguous},
		{"", nil, "", ErrFailed},
		{"missing value", nil, "", ErrFailed},
		{id + "\n" + id, nil, "", ErrFailed},
		{"", denied, "", ErrNotPermitted},
		{"", unasked, "", ErrNotPermitted},
		{"", other, "", ErrFailed},
		{"", timedOut, "", ErrFailed},
	}
	for _, tt := range tests {
		got, err := Focused("iTerm2", tt.out, tt.err)
		if got != tt.wantID || !errors.Is(err, tt.want) || (tt.want == nil) != (err == nil) {
			t.Errorf("Focused(%q, %v) = %q, %v; want %q, %v", tt.out, tt.err, got, err, tt.wantID, tt.want)
		}
		if tt.err != nil && !errors.Is(err, tt.err) {
			t.Errorf("Focused(%q, %v) = %v, which loses the cause", tt.out, tt.err, err)
		}
	}
}

// An opening script's result or failure becomes OpenTab's and Split's
// errors, or the id of what it opened.
func TestOpened(t *testing.T) {
	denied := &procutil.ExitError{Code: 1, Stderr: "execution error: Not authorized to send Apple events to Ghostty. (-1743)"}
	tests := []struct {
		out    string
		err    error
		wantID string
		want   error
	}{
		{"opened", nil, "", nil},
		{"7F1A9C2E-0B44-4D0B-9E55-0C1D2E3F4A5B", nil, "7F1A9C2E-0B44-4D0B-9E55-0C1D2E3F4A5B", nil},
		{"none", nil, "", ErrNotFound},
		{"", nil, "", ErrFailed},
		{"two\nlines", nil, "", ErrFailed},
		{"two words", nil, "", ErrFailed},
		{"", denied, "", ErrNotPermitted},
		{"", &procutil.ExitError{Code: 1, Stderr: "execution error: Ghostty got an error: Can’t get window 1. (-1719)"}, "", ErrFailed},
	}
	for _, tt := range tests {
		id, err := Opened("Ghostty", tt.out, tt.err)
		if id != tt.wantID || !errors.Is(err, tt.want) || (tt.want == nil) != (err == nil) {
			t.Errorf("Opened(%q, %v) = %q, %v; want %q, %v", tt.out, tt.err, id, err, tt.wantID, tt.want)
		}
	}
}
