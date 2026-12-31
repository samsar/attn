package model

import (
	"fmt"
	"time"
)

// KeyView is where a key binding acts. A key means at most one thing in
// each.
type KeyView string

const (
	KeyViewBoard KeyView = "board"
	// KeyViewAgents is every agent on every host in one table, a top-level
	// view beside the board; a host's agents, in Hosts, take its keys too.
	KeyViewAgents   KeyView = "agents"
	KeyViewArchived KeyView = "archived"
	// KeyViewAgent is an agent view's Overview tab; each other tab has
	// its own keys. A conversation or piece of work opened from a tab is a
	// transcript too.
	KeyViewAgent         KeyView = "agent"
	KeyViewTranscript    KeyView = "transcript"
	KeyViewConversations KeyView = "conversations"
	KeyViewEvents        KeyView = "events"
	KeyViewBackground    KeyView = "background"
	// KeyViewKeys is the keys screen (?), where you also rebind them.
	KeyViewKeys KeyView = "keys"
	// KeyViewChief is the chief of staff's view, a top-level view beside
	// the board.
	KeyViewChief KeyView = "chief"
	// KeyViewMemory is the chief's memory, every note, a top-level view
	// beside the board.
	KeyViewMemory KeyView = "memory"
	// KeyViewHosts is every host attn holds, a top-level view beside the
	// board.
	KeyViewHosts KeyView = "hosts"
	// KeyViewSearch is the search of what was said in every conversation, a
	// top-level view beside the board.
	KeyViewSearch KeyView = "search"
	// KeyViewLibrary is your library, every rule, workflow and note, a
	// top-level view beside the board.
	KeyViewLibrary KeyView = "library"
)

// Binding is one thing a key does: a registry action or one of the board's
// own (moving, going in and back, quitting).
type Binding struct {
	// Name is its name in config.yaml's keys: (move_down, archived…).
	Name string `json:"name"`
	// Label names it in hints and conflicts: Drop, Details, Move down.
	Label string `json:"label"`
	// Keys are its keys now, from config.yaml or the defaults.
	Keys     []string  `json:"keys"`
	Defaults []string  `json:"defaults"`
	Views    []KeyView `json:"views"`
	// Yours means config.yaml overrides its defaults.
	Yours bool `json:"yours"`
}

// ReservedKey is a key no binding can take: ctrl+c always quits and Esc
// always goes back.
type ReservedKey struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

// KeyMap is GET /v1/keys: every binding, the reserved keys, the board's
// settings, and the config file they come from.
type KeyMap struct {
	Bindings []Binding     `json:"bindings"`
	Reserved []ReservedKey `json:"reserved"`
	// Mouse defaults to MouseWheel. An older daemon serves none.
	Mouse Mouse `json:"mouse"`
	// Theme defaults to ThemeAuto. An older daemon serves none and takes
	// no settings in a KeyChange.
	Theme Theme `json:"theme"`
	// StatusLine defaults to StatusLineOn. An older daemon serves none and
	// takes none in a KeyChange.
	StatusLine StatusLine `json:"status_line"`
	// View defaults to ViewZen. An older daemon serves none and takes none
	// in a KeyChange.
	View   View       `json:"view"`
	Config ConfigFile `json:"config"`
}

// Binding returns the binding called name, if any.
func (m KeyMap) Binding(name string) (Binding, bool) {
	for _, b := range m.Bindings {
		if b.Name == name {
			return b, true
		}
	}
	return Binding{}, false
}

// Mouse is how the board uses the mouse: config.yaml's mouse:.
type Mouse string

const (
	// MouseWheel, the default: the terminal keeps the mouse, so a drag
	// selects text, but the wheel arrives as ↑ and ↓ through alternate
	// scroll mode (DECSET 1007).
	MouseWheel Mouse = "wheel"
	// MouseOn: the board takes the mouse; selecting text then needs ⌥
	// (iTerm2) or shift (Ghostty).
	MouseOn Mouse = "on"
	// MouseOff: the board asks for nothing and the terminal behaves as set.
	MouseOff Mouse = "off"
)

// Known reports whether m is a known setting.
func (m Mouse) Known() bool {
	switch m {
	case MouseWheel, MouseOn, MouseOff:
		return true
	}
	return false
}

// MouseChoices are the mouse settings, in the order clients offer them.
var MouseChoices = []Mouse{MouseWheel, MouseOn, MouseOff}

// Theme is the board's color scheme: config.yaml's theme:.
type Theme string

const (
	// ThemeAuto, the default: the board derives its surfaces from the
	// terminal's background and never repaints the terminal.
	ThemeAuto Theme = "auto"
	// ThemeDark and ThemeLight: the board sets the terminal's background
	// and text colors while it runs and restores them on quit.
	ThemeDark  Theme = "dark"
	ThemeLight Theme = "light"
)

// Known reports whether t is a known theme.
func (t Theme) Known() bool {
	switch t {
	case ThemeAuto, ThemeDark, ThemeLight:
		return true
	}
	return false
}

// ThemeChoices are the themes, in the order clients offer them.
var ThemeChoices = []Theme{ThemeAuto, ThemeDark, ThemeLight}

// StatusLine is where tmux's status line shows for a hosted agent:
// config.yaml's status_line:.
type StatusLine string

const (
	// StatusLineOn, the default: in every Place.
	StatusLineOn StatusLine = "on"
	// StatusLineBoard: only in a board's own tab, where the board is out
	// of sight.
	StatusLineBoard StatusLine = "board"
	// StatusLineOff: nowhere.
	StatusLineOff StatusLine = "off"
)

// Known reports whether l is a known setting.
func (l StatusLine) Known() bool {
	switch l {
	case StatusLineOn, StatusLineBoard, StatusLineOff:
		return true
	}
	return false
}

// Shows reports whether a terminal in place p shows the line. Anything
// unknown is on, since an older daemon serves none.
func (l StatusLine) Shows(p Place) bool {
	switch l {
	case StatusLineOff:
		return false
	case StatusLineBoard:
		return p == PlaceBoard
	case StatusLineOn:
	}
	return true
}

// StatusLineChoices are the status line settings, in the order clients
// offer them.
var StatusLineChoices = []StatusLine{StatusLineOn, StatusLineBoard, StatusLineOff}

// View is how much the board's screens show: config.yaml's view:.
type View string

const (
	// ViewZen, the default: hints, a card's folder and age, and usage
	// under 80% are hidden behind a key.
	ViewZen View = "zen"
	// ViewFull: every hint, three-line cards, and the usage always.
	ViewFull View = "full"
)

// Known reports whether v is a known view.
func (v View) Known() bool {
	switch v {
	case ViewZen, ViewFull:
		return true
	}
	return false
}

// ViewChoices are the views, in the order clients offer them.
var ViewChoices = []View{ViewZen, ViewFull}

// ConfigFile is config.yaml as the daemon last read it. When it has
// problems, the keys and settings in use are the last good ones read, or
// the defaults.
type ConfigFile struct {
	Path   string    `json:"path"`
	Exists bool      `json:"exists"`
	ReadAt time.Time `json:"read_at,omitzero"`
	// Yours counts the bindings it overrides.
	Yours int `json:"yours"`
	// Problems are the first few problems and MoreProblems counts the rest,
	// which attn keys check lists.
	Problems     []ConfigProblem `json:"problems,omitempty"`
	MoreProblems int             `json:"more_problems,omitempty"`
}

// ProblemCount counts all the file's problems, listed or not.
func (c ConfigFile) ProblemCount() int { return len(c.Problems) + c.MoreProblems }

// ConfigProblem is one thing wrong with config.yaml. Line and Column are
// 1-based, absent when it isn't about one place.
type ConfigProblem struct {
	Line    int    `json:"line,omitempty"`
	Column  int    `json:"column,omitempty"`
	Message string `json:"message"`
}

// String is p with its position: "line 4, column 3: …".
func (p ConfigProblem) String() string {
	switch {
	case p.Line > 0 && p.Column > 0:
		return fmt.Sprintf("line %d, column %d: %s", p.Line, p.Column, p.Message)
	case p.Line > 0:
		return fmt.Sprintf("line %d: %s", p.Line, p.Message)
	}
	return p.Message
}

// KeyChange is the body of PATCH /v1/keys, which the daemon writes to
// config.yaml. Empty fields are left as they are.
type KeyChange struct {
	Set        map[string][]string `json:"set,omitempty"`
	Reset      []string            `json:"reset,omitempty"`
	Mouse      Mouse               `json:"mouse,omitempty"`
	Theme      Theme               `json:"theme,omitempty"`
	StatusLine StatusLine          `json:"status_line,omitempty"`
	View       View                `json:"view,omitempty"`
}
