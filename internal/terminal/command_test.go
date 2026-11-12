package terminal

import (
	"errors"
	"slices"
	"testing"
)

// A tab or split runs attn's path, a verb and an attn-made id as one line,
// after env and ATTN_HOME when the board has a home; anything a command
// line would misread is refused before any terminal sees it.
func TestCommandLine(t *testing.T) {
	const attn = "/opt/homebrew/Cellar/attn@1/1.2.3+dev/bin/attn"
	good := []struct {
		cmd  Command
		want string
	}{
		{Command{Attn: attn, Verb: Attach, ID: "a-0123456789ab"}, attn + " attach a-0123456789ab"},
		{Command{Attn: "/Users/test/projects/attn/bin/attn", Verb: Shell, ID: "a-0123456789ab"}, "/Users/test/projects/attn/bin/attn shell --hold a-0123456789ab"},
		{Command{Attn: attn, Verb: Attach, ID: "r-0123456789ab"}, attn + " attach r-0123456789ab"},
		{Command{Attn: attn, Verb: Attach, ID: "a-0123456789ab", Beside: "/dev/ttys001"}, attn + " attach --beside /dev/ttys001 a-0123456789ab"},
		{Command{Attn: attn, Home: "/var/folders/xx/x_9/T/attn123/h", Verb: Attach, ID: "a-0123456789ab"},
			"/usr/bin/env ATTN_HOME=/var/folders/xx/x_9/T/attn123/h " + attn + " attach a-0123456789ab"},
	}
	for _, tt := range good {
		if got, err := tt.cmd.Line(); err != nil || got != tt.want {
			t.Errorf("%+v: %q, %v; want %q", tt.cmd, got, err, tt.want)
		}
	}

	bad := []struct {
		name string
		cmd  Command
		path bool // refused as ErrPath
	}{
		{"a space in the path", Command{Attn: "/Users/test/My Tools/attn", Verb: Attach, ID: "a-0123456789ab"}, true},
		{"a quote", Command{Attn: `/tmp/a"b/attn`, Verb: Attach, ID: "a-0123456789ab"}, true},
		{"a single quote", Command{Attn: "/tmp/it's/attn", Verb: Attach, ID: "a-0123456789ab"}, true},
		{"a substitution", Command{Attn: "/tmp/$(touch x)/attn", Verb: Attach, ID: "a-0123456789ab"}, true},
		{"backquotes", Command{Attn: "/tmp/`id`/attn", Verb: Attach, ID: "a-0123456789ab"}, true},
		{"a semicolon", Command{Attn: "/tmp/a;b/attn", Verb: Attach, ID: "a-0123456789ab"}, true},
		{"a glob", Command{Attn: "/tmp/*/attn", Verb: Attach, ID: "a-0123456789ab"}, true},
		{"a tilde", Command{Attn: "~/bin/attn", Verb: Attach, ID: "a-0123456789ab"}, true},
		{"a line break", Command{Attn: "/tmp/a\nb/attn", Verb: Attach, ID: "a-0123456789ab"}, true},
		{"a relative path", Command{Attn: "bin/attn", Verb: Attach, ID: "a-0123456789ab"}, true},
		{"no path", Command{Verb: Attach, ID: "a-0123456789ab"}, true},
		{"a home with a space", Command{Attn: "/tmp/attn", Home: "/Users/test/attn home", Verb: Attach, ID: "a-0123456789ab"}, true},
		{"a home with an assignment", Command{Attn: "/tmp/attn", Home: "/tmp/h PATH=/x", Verb: Attach, ID: "a-0123456789ab"}, true},
		{"a verb attn has none of", Command{Attn: "/tmp/attn", Verb: "daemon", ID: "a-0123456789ab"}, false},
		{"a title for an id", Command{Attn: "/tmp/attn", Verb: Attach, ID: "fix token refresh race"}, false},
		{"an id with more after it", Command{Attn: "/tmp/attn", Verb: Attach, ID: "a-0123456789ab; rm -rf ~"}, false},
		{"an id in capitals", Command{Attn: "/tmp/attn", Verb: Attach, ID: "a-0123456789AB"}, false},
		{"a flag for an id", Command{Attn: "/tmp/attn", Verb: Shell, ID: "--help"}, false},
		{"a shell beside the board's terminal", Command{Attn: "/tmp/attn", Verb: Shell, ID: "a-0123456789ab", Beside: "/dev/ttys001"}, false},
		{"a board's terminal that isn't one", Command{Attn: "/tmp/attn", Verb: Attach, ID: "a-0123456789ab", Beside: "/dev/ttys001; rm -rf ~"}, false},
		{"a board's terminal outside /dev", Command{Attn: "/tmp/attn", Verb: Attach, ID: "a-0123456789ab", Beside: "/tmp/ttys001"}, false},
	}
	for _, tt := range bad {
		line, err := tt.cmd.Line()
		if err == nil || line != "" || errors.Is(err, ErrPath) != tt.path {
			t.Errorf("%s: %q, %v; want refused (as ErrPath: %v)", tt.name, line, err, tt.path)
		}
	}
}

// For a terminal that runs attn by its arguments, paths may hold spaces
// and quotes; a relative path, or one env would read as a variable, is
// ErrPath, and the rest is refused as Line refuses it.
func TestCommandArgv(t *testing.T) {
	const spaced = "/Users/test/Library/Application Support/My Tools/attn's"
	good := []struct {
		cmd  Command
		want []string
	}{
		{Command{Attn: spaced, Verb: Attach, ID: "a-0123456789ab"}, []string{spaced, "attach", "a-0123456789ab"}},
		{Command{Attn: spaced, Verb: Shell, ID: "a-0123456789ab"}, []string{spaced, "shell", "--hold", "a-0123456789ab"}},
		{Command{Attn: spaced, Verb: Attach, ID: "r-0123456789ab", Beside: "/dev/ttys001"}, []string{spaced, "attach", "--beside", "/dev/ttys001", "r-0123456789ab"}},
		{Command{Attn: spaced, Home: "/Users/test/attn home", Verb: Attach, ID: "a-0123456789ab"},
			[]string{"/usr/bin/env", "ATTN_HOME=/Users/test/attn home", spaced, "attach", "a-0123456789ab"}},
		{Command{Attn: "/tmp/a=b/attn", Verb: Attach, ID: "a-0123456789ab"}, []string{"/tmp/a=b/attn", "attach", "a-0123456789ab"}},
	}
	for _, tt := range good {
		if got, err := tt.cmd.Argv(); err != nil || !slices.Equal(got, tt.want) {
			t.Errorf("%+v: %q, %v; want %q", tt.cmd, got, err, tt.want)
		}
	}

	bad := []struct {
		name string
		cmd  Command
		path bool // refused as ErrPath
	}{
		{"a relative path", Command{Attn: "bin/attn", Verb: Attach, ID: "a-0123456789ab"}, true},
		{"no path", Command{Verb: Attach, ID: "a-0123456789ab"}, true},
		{"a relative home", Command{Attn: "/tmp/attn", Home: "h", Verb: Attach, ID: "a-0123456789ab"}, true},
		{"a path env reads as a variable", Command{Attn: "/tmp/a=b/attn", Home: "/tmp/h", Verb: Attach, ID: "a-0123456789ab"}, true},
		{"a verb attn has none of", Command{Attn: spaced, Verb: "daemon", ID: "a-0123456789ab"}, false},
		{"an id with more after it", Command{Attn: spaced, Verb: Attach, ID: "a-0123456789ab; rm -rf ~"}, false},
		{"a flag for an id", Command{Attn: spaced, Verb: Shell, ID: "--help"}, false},
		{"a shell beside the board's terminal", Command{Attn: spaced, Verb: Shell, ID: "a-0123456789ab", Beside: "/dev/ttys001"}, false},
		{"a board's terminal that isn't one", Command{Attn: spaced, Verb: Attach, ID: "a-0123456789ab", Beside: "/dev/ttys001 x"}, false},
	}
	for _, tt := range bad {
		argv, err := tt.cmd.Argv()
		if err == nil || argv != nil || errors.Is(err, ErrPath) != tt.path {
			t.Errorf("%s: %q, %v; want refused (as ErrPath: %v)", tt.name, argv, err, tt.path)
		}
	}
}
