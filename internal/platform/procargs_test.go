package platform

import (
	"encoding/binary"
	"errors"
	"slices"
	"strings"
	"testing"
)

// procargs builds a KERN_PROCARGS2 record as macOS writes one: argc, the
// executable's path, alignment NULs, NUL-terminated strings, then tail:
// the kernel's own strings, or what a process left after scrubbing them.
func procargs(path string, argv, env []string, pad int, tail string) []byte {
	b := binary.NativeEndian.AppendUint32(nil, uint32(len(argv)))
	b = append(append(b, path...), make([]byte, 1+pad)...)
	for _, s := range slices.Concat(argv, env) {
		b = append(append(b, s...), 0)
	}
	return append(b, tail...)
}

// retitled is the record of node running Claude with args after Claude
// sets process.title to title: libuv writes the title over the first
// argument and NULs over the rest, leaving the environment in place.
func retitled(title string, args, env []string) []byte {
	const path, pad = "/opt/homebrew/bin/node", 3
	argv := slices.Concat([]string{"node", "/opt/cli.js"}, args)
	b := procargs(path, argv, env, pad, scrubbed)
	at := 4 + len(path) + 1 + pad
	area := b[at : at+len(strings.Join(argv, "\x00"))+1]
	clear(area)
	copy(area, title)
	return b
}

// The kernel's strings after the environment, as recorded on a Mac with
// made-up values: for a process running a while (the first few scrubbed),
// and for one read at its very start.
const (
	scrubbed = "\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00ptr_munge=\x00\x00\x00\x00main_stack=\x00\x00\x00" +
		"executable_file=0x1a01000012,0x2b3c4d\x00dyld_file=0x1a01000012,0x5e6f70\x00executable_cdhash=0123456789abcdef\x00" +
		"th_port=\x00\x00\x00security_config=0x0\x00\x00\x00\x00"
	whole = "pfz=0xfffe28000\x00stack_guard=0x1111111111111111\x00malloc_entropy=0x2222,0x3333\x00ptr_munge=0x4444\x00\x00\x00"
)

// Arguments are the argc strings after the path, empty ones included; the
// environment runs from there to the kernel's own strings, however a
// process left them, or to the end; a value may contain "=".
func TestParseProcArgs(t *testing.T) {
	argv := []string{"claude", "--model", "opus", "", "fix the flaky test"}
	env := []string{"HOME=/Users/someone", "VIRTUAL_ENV=/work/.venv", "EMPTY=", "OPTS=a=b"}
	for _, tt := range []struct {
		name     string
		buf      []byte
		argv     []string
		env      []string
		notValid bool
	}{
		{"scrubbed by its start", procargs("/opt/claude/2.1.301", argv, env, 5, scrubbed), argv, env, false},
		{"read at its very start", procargs("/opt/claude/2.1.301", argv, env, 3, whole), argv, env, false},
		{"the kernel's strings right after, no NUL between", procargs("/x", argv, env, 0, "pfz=0x1\x00"), argv, env, false},
		{"Apple's own program: no environment", procargs("/bin/sleep", []string{"sleep", "30"}, nil, 5, ""), []string{"sleep", "30"}, nil, false},
		{"no environment, then the kernel's strings", procargs("/x", []string{"x"}, nil, 0, scrubbed), []string{"x"}, nil, false},
		{"an environment's string without an equals sign ends it", procargs("/x", []string{"x"}, []string{"A=1", "NOEQ", "B=2"}, 0, ""), []string{"x"}, []string{"A=1"}, false},
		{"its arguments written over by a title", retitled("claude", argv[1:], env), []string{"claude", "", "", "", "", ""}, nil, false},
		{"fewer arguments than argc", append(binary.NativeEndian.AppendUint32(nil, 3), "/x\x00x\x00"...), nil, nil, true},
		{"too short for argc", []byte{1, 0}, nil, nil, true},
		{"no executable's path", binary.NativeEndian.AppendUint32(nil, 1), nil, nil, true},
	} {
		gotArgv, gotEnv, err := parseProcArgs(tt.buf)
		switch {
		case tt.notValid:
			if !errors.Is(err, errNotProcArgs) {
				t.Errorf("%s: err = %v, want errNotProcArgs", tt.name, err)
			}
		case err != nil:
			t.Errorf("%s: %v", tt.name, err)
		case !slices.Equal(gotArgv, tt.argv) || !slices.Equal(gotEnv, tt.env):
			t.Errorf("%s: argv %q, env %q; want %q, %q", tt.name, gotArgv, gotEnv, tt.argv, tt.env)
		}
	}
}

// Past a title, the environment is where it was; one that holds none, as an
// Apple program's, has none there either.
func TestEnvPastTitle(t *testing.T) {
	env := []string{"HOME=/Users/someone", "EMPTY=", "OPTS=a=b"}
	for name, tt := range map[string]struct {
		buf  []byte
		want []string
	}{
		"a title":                 {retitled("npm run dev", []string{"run", "dev", "--port=3000"}, env), env},
		"without an environment":  {retitled("npm run dev", []string{"run", "dev", "--port=3000"}, nil), nil},
		"nothing after the title": {procargs("/x", []string{"x"}, nil, 0, ""), nil},
		"too short for argc":      {[]byte{1, 0}, nil},
	} {
		if got := envPastTitle(tt.buf); !slices.Equal(got, tt.want) {
			t.Errorf("%s: %q, want %q", name, got, tt.want)
		}
	}
}

// Linux's /proc keeps each string ended by a NUL.
func TestSplitNUL(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"claude\x00--model\x00opus\x00", []string{"claude", "--model", "opus"}},
		{"claude\x00\x00prompt\x00", []string{"claude", "", "prompt"}},
		{"A=1\x00B=\x00", []string{"A=1", "B="}},
	} {
		if got := splitNUL([]byte(tt.in)); !slices.Equal(got, tt.want) {
			t.Errorf("splitNUL(%q) = %q, want %q", strings.ReplaceAll(tt.in, "\x00", "|"), got, tt.want)
		}
	}
}

// Arguments count as overwritten only when there are several and all but
// the first are empty; an empty prompt among real ones, or a bare command,
// is taken as is.
func TestOverwritten(t *testing.T) {
	for _, tt := range []struct {
		argv []string
		want bool
	}{
		{[]string{"claude", "", "", ""}, true},
		{[]string{"claude", ""}, true},
		{[]string{"", ""}, true},
		{[]string{"claude"}, false},
		{nil, false},
		{[]string{"claude", "--model", "opus", ""}, false},
		{[]string{"node", "/opt/cli.js"}, false},
		{[]string{"claude", "", "fix it"}, false},
	} {
		if got := overwritten(tt.argv); got != tt.want {
			t.Errorf("overwritten(%q) = %t, want %t", tt.argv, got, tt.want)
		}
	}
}
