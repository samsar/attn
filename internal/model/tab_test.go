package model

import (
	"strings"
	"testing"
)

// fakeRexPane is a made-up Rex pane id.
const (
	fakeRexSession = "session:01a19caf-0000-7000-8000-00000000000a"
	fakeRexBlock   = "block:01a19caf-0000-7000-8000-00000000000b"
	fakeRexPane    = fakeRexSession + "/" + fakeRexBlock
)

// A terminal id is a UUID in either case or a Rex pane id, and nothing
// else: no space, quote or line break. The values are made up.
func TestValidTerminalID(t *testing.T) {
	for id, want := range map[string]bool{
		"0D5F2A6E-1111-4222-8333-944455556666":   true,
		"0d5f2a6e-1111-4222-8333-944455556666":   true,
		fakeRexPane:                              true,
		fakeRexSession:                           false,
		fakeRexBlock:                             false,
		strings.ToUpper(fakeRexPane):             false,
		fakeRexPane + " ":                        false,
		fakeRexBlock + "/" + fakeRexSession:      false,
		"":                                       false,
		"0D5F2A6E11114222833394445555666":        false,
		"0D5F2A6E-1111-4222-8333-94445555666":    false,
		"0D5F2A6E-1111-4222-8333-9444555566667":  false,
		"0D5F2A6E-1111-4222-8333-94445555666G":   false,
		" 0D5F2A6E-1111-4222-8333-944455556666":  false,
		"0D5F2A6E-1111-4222-8333-944455556666\n": false,
		`0D5F2A6E" & (do shell script "x") & "`:  false,
	} {
		if got := ValidTerminalID(id); got != want {
			t.Errorf("ValidTerminalID(%q) = %v, want %v", id, got, want)
		}
	}
}

// iTerm2 and Ghostty ids are UUIDs in either case; a Rex pane id isn't
// one.
func TestValidUUID(t *testing.T) {
	for id, want := range map[string]bool{
		"0D5F2A6E-1111-4222-8333-944455556666": true,
		"0d5f2a6e-1111-4222-8333-944455556666": true,
		fakeRexPane:                            false,
		fakeRexBlock:                           false,
		"":                                     false,
		"0D5F2A6E-1111-4222-8333-94445555666G": false,
	} {
		if got := ValidUUID(id); got != want {
			t.Errorf("ValidUUID(%q) = %v, want %v", id, got, want)
		}
	}
}

// A terminal device is a /dev path of lowercase letters and digits, with
// no space, separator or command after it.
func TestValidTTY(t *testing.T) {
	for tty, want := range map[string]bool{
		"/dev/ttys012":       true,
		"/dev/pts/3":         true,
		"/dev/pts/":          false,
		"/dev/pts/x":         false,
		"/dev/pts/3/x":       false,
		"/dev/ttys012 x":     false,
		"/dev/ttys012;":      false,
		"/dev/../etc/passwd": false,
		"/tmp/ttys012":       false,
		"ttys012":            false,
		"/dev/":              false,
		"":                   false,
	} {
		if got := ValidTTY(tty); got != want {
			t.Errorf("ValidTTY(%q) = %v, want %v", tty, got, want)
		}
	}
}

// Only the id is taken from ITERM_SESSION_ID, and only from a value of
// exactly that shape.
func TestITermSession(t *testing.T) {
	const id = "0D5F2A6E-1111-4222-8333-944455556666"
	for env, want := range map[string]string{
		"w0t0p0:" + id:          id,
		"w12t30p4:" + id:        id,
		"":                      "",
		id:                      "",
		"w0t0p0":                "",
		"w0t0p0:":               "",
		"w0t0:" + id:            "",
		"wXt0p0:" + id:          "",
		"w0t0p0:" + id + ":x":   "",
		"w0t0p0: " + id:         "",
		"w0t0p0:not-a-uuid":     "",
		"w0t0p0:" + id + "\n":   "",
		"w0t0p0:" + id + "; rm": "",
	} {
		if got := ITermSession(env); got != want {
			t.Errorf("ITermSession(%q) = %q, want %q", env, got, want)
		}
	}
}

// The window and tab are taken from ITERM_SESSION_ID only when the whole
// value, id included, has exactly that shape.
func TestITermTab(t *testing.T) {
	const id = "0D5F2A6E-1111-4222-8333-944455556666"
	for env, want := range map[string]string{
		"w0t1p0:" + id:          "w0t1",
		"w0t1p1:" + id:          "w0t1",
		"w12t30p4:" + id:        "w12t30",
		"":                      "",
		"w0t1p0":                "",
		"w0t1p0:":               "",
		"w0t1:" + id:            "",
		"w0p0:" + id:            "",
		"wXt1p0:" + id:          "",
		"w0t1p0:not-a-uuid":     "",
		"w0t1p0:" + id + "; rm": "",
	} {
		if got := ITermTab(env); got != want {
			t.Errorf("ITermTab(%q) = %q, want %q", env, got, want)
		}
	}
}

// A noted tab is iTerm2's window and tab or a Rex window id, and nothing
// else.
func TestValidTab(t *testing.T) {
	for s, want := range map[string]bool{
		"w0t1": true, "w12t30": true, "window:01a19caf-0000-7000-8000-00000000000c": true,
		"": false, "w0t1p0": false, "w0": false, "t1": false, "w0t1 x": false, "w0t1;": false, "-": false,
		"window:01A19CAF-0000-7000-8000-00000000000C": false, fakeRexBlock: false, "window:01a19caf-0000-7000-8000-00000000000c x": false,
	} {
		if got := ValidTab(s); got != want {
			t.Errorf("ValidTab(%q) = %v, want %v", s, got, want)
		}
	}
}

// A Rex pane is taken only when REX_SESSION and REX_BLOCK are both valid,
// and parses back into both.
func TestRexPane(t *testing.T) {
	for _, tt := range []struct {
		session, block, want string
	}{
		{fakeRexSession, fakeRexBlock, fakeRexPane},
		{"", fakeRexBlock, ""},
		{fakeRexSession, "", ""},
		{fakeRexBlock, fakeRexSession, ""},
		{fakeRexSession + "\n", fakeRexBlock, ""},
		{"session:x", fakeRexBlock, ""},
		{fakeRexSession, fakeRexBlock + `"; rm -rf ~`, ""},
	} {
		if got := RexPane(tt.session, tt.block); got != tt.want {
			t.Errorf("RexPane(%q, %q) = %q, want %q", tt.session, tt.block, got, tt.want)
		}
	}
	if session, block, ok := ParseRexPane(fakeRexPane); !ok || session != fakeRexSession || block != fakeRexBlock {
		t.Errorf("ParseRexPane(%q) = %q, %q, %v", fakeRexPane, session, block, ok)
	}
	for _, pane := range []string{"", fakeRexSession, fakeRexPane + "/x", "0D5F2A6E-1111-4222-8333-944455556666"} {
		if _, _, ok := ParseRexPane(pane); ok {
			t.Errorf("ParseRexPane(%q) took it", pane)
		}
	}
	if !ValidRexWindow("window:01a19caf-0000-7000-8000-00000000000c") || ValidRexWindow(fakeRexBlock) {
		t.Error("ValidRexWindow takes a block, or refuses a window")
	}
}

// Rex's pane wins over ITERM_SESSION_ID, else iTerm2's session is used;
// and each terminal accepts only its own id shape (NamesTab).
func TestTerminalIDIn(t *testing.T) {
	const iTerm = "0D5F2A6E-1111-4222-8333-944455556666"
	for _, tt := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"Rex", map[string]string{"REX_SESSION": fakeRexSession, "REX_BLOCK": fakeRexBlock}, fakeRexPane},
		{"iTerm2", map[string]string{"ITERM_SESSION_ID": "w0t1p0:" + iTerm}, iTerm},
		{"Rex, from a server iTerm2 started", map[string]string{"REX_SESSION": fakeRexSession, "REX_BLOCK": fakeRexBlock, "ITERM_SESSION_ID": "w0t1p0:" + iTerm}, fakeRexPane},
		{"Rex's session alone", map[string]string{"REX_SESSION": fakeRexSession, "ITERM_SESSION_ID": "w0t1p0:" + iTerm}, iTerm},
		{"kitty", map[string]string{"TERM": "xterm-kitty", "KITTY_PID": "23", "KITTY_WINDOW_ID": "4"}, "kitty:23/4"},
		{"kitty, from iTerm2's shell", map[string]string{"TERM": "xterm-kitty", "KITTY_PID": "23", "KITTY_WINDOW_ID": "4", "ITERM_SESSION_ID": "w0t1p0:" + iTerm}, "kitty:23/4"},
		{"kitty, with a TERM of yours", map[string]string{"TERM": "xterm-256color", "KITTY_PID": "23", "KITTY_WINDOW_ID": "4"}, "kitty:23/4"},
		{"WezTerm, from kitty's shell", map[string]string{"TERM": "xterm-256color", "TERM_PROGRAM": "WezTerm", "WEZTERM_PANE": "0", "WEZTERM_UNIX_SOCKET": "/run/user/1000/wezterm/gui-sock-24", "KITTY_PID": "23", "KITTY_WINDOW_ID": "4"}, "wezterm:24/0"},
		{"WezTerm's mux server", map[string]string{"TERM_PROGRAM": "WezTerm", "WEZTERM_PANE": "0", "WEZTERM_UNIX_SOCKET": "/run/user/1000/wezterm/sock"}, ""},
		{"a number that isn't one", map[string]string{"TERM": "xterm-kitty", "KITTY_PID": "23", "KITTY_WINDOW_ID": "4 or state:focused"}, ""},
		{"neither", map[string]string{"TERM_PROGRAM": "ghostty"}, ""},
	} {
		if got := TerminalIDIn(func(name string) string { return tt.env[name] }); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
	for _, tt := range []struct {
		t    Terminal
		id   string
		want bool
	}{
		{TerminalITerm2, iTerm, true},
		{TerminalITerm2, fakeRexPane, false},
		{TerminalRex, fakeRexPane, true},
		{TerminalRex, iTerm, false},
		{TerminalGhostty, iTerm, false},
		{TerminalKitty, "kitty:23/4", true},
		{TerminalKitty, "wezterm:24/0", false},
		{TerminalWezTerm, "wezterm:24/0", true},
		{TerminalWezTerm, iTerm, false},
		{TerminalTmux, fakeRexPane, false},
		{"", iTerm, false},
		{TerminalRex, "", false},
	} {
		if got := tt.t.NamesTab(tt.id); got != tt.want {
			t.Errorf("%q names its tabs %q: %v, want %v", tt.t, tt.id, got, tt.want)
		}
	}
}
