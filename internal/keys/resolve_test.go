package keys

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// actions are the registry's actions as the daemon serves them; their
// names, labels and default keys make up the keys.
var actions = []model.Action{
	{Name: model.ActionPark, Label: "Park", Key: "p"},
	{Name: model.ActionWait, Label: "Waiting on…", Key: "w"},
	{Name: model.ActionResume, Label: "Resume", Key: "u"},
	{Name: model.ActionDone, Label: "Done", Key: "D"},
	{Name: model.ActionDrop, Label: "Drop", Key: "X"},
	{Name: model.ActionSeen, Label: "Mark read"},
	{Name: model.ActionUnread, Label: "Mark unread"},
	{Name: model.ActionEdit, Label: "Edit card", Key: "e"},
}

// entry is config.yaml's entry for name on line, its keys from column 10,
// one column apart.
func entry(line int, name string, ks ...string) Entry {
	e := Entry{Name: name, At: Pos{line, 3}, Keys: []Key{}}
	for i, k := range ks {
		e.Keys = append(e.Keys, Key{Name: k, At: Pos{line, 10 + i}})
	}
	return e
}

// One binding per name (an action's only when it has a key), each acting
// somewhere, and no key twice in a view.
func TestDefaults(t *testing.T) {
	d := Defaults(actions)
	names := map[string]bool{}
	for _, b := range d {
		if names[b.Name] || len(b.Views) == 0 || b.Label == "" || len(b.Defaults) == 0 || !slices.Equal(b.Keys, b.Defaults) || b.Yours {
			t.Errorf("binding %+v", b)
		}
		names[b.Name] = true
	}
	if names[model.ActionSeen] || names[model.ActionUnread] || !names[model.ActionEdit] || !names[MoveDown] {
		t.Errorf("names %v", slices.Sorted(maps.Keys(names)))
	}
	if c := Conflicts(d); len(c) > 0 {
		t.Errorf("the defaults conflict: %v", c)
	}
	d[0].Defaults[0] = "z"
	if Defaults(actions)[0].Defaults[0] == "z" {
		t.Error("Defaults shares its slices")
	}
}

// 1 to 7 switch views on the board, in Archived and in every view beside the
// board; in an agent's view the numbers are its tabs,
// and nowhere does a view's key act in the keys. In Hosts, Enter and d go
// one level in; in Agents a row takes the board's keys, with search, paging
// and q back, and its capitals and 0 sort it, nowhere else.
func TestViewKeys(t *testing.T) {
	d := Defaults(actions)
	bound := func(v model.KeyView, key string) string {
		for _, b := range In(d, v) {
			if slices.Contains(b.Keys, key) {
				return b.Name
			}
		}
		return ""
	}
	views := map[string]string{"1": ViewBoard, "2": ViewAgents, "3": ViewHosts, "4": ViewChief, "5": ViewMemory, "6": ViewSearch, "7": ViewLibrary}
	for _, v := range []model.KeyView{model.KeyViewBoard, model.KeyViewAgents, model.KeyViewArchived, model.KeyViewChief, model.KeyViewMemory, model.KeyViewHosts, model.KeyViewSearch, model.KeyViewLibrary} {
		for key, want := range views {
			if got := bound(v, key); got != want {
				t.Errorf("%s %s: %q, want %q", key, ViewWords(v), got, want)
			}
		}
	}
	for _, c := range []struct {
		view      model.KeyView
		key, want string
	}{
		{model.KeyViewHosts, "enter", HostAgents}, {model.KeyViewHosts, "d", Details}, {model.KeyViewHosts, "N", New}, {model.KeyViewHosts, "A", AddHost},
		{model.KeyViewHosts, "p", PauseHost}, {model.KeyViewHosts, "u", ResumeHost}, {model.KeyViewHosts, "X", DestroyHost},
		{model.KeyViewSearch, "enter", OpenConversation}, {model.KeyViewSearch, "/", Search}, {model.KeyViewSearch, "q", Back}, {model.KeyViewSearch, "j", MoveDown},
		{model.KeyViewLibrary, "enter", OpenItem}, {model.KeyViewLibrary, "e", EditItem}, {model.KeyViewLibrary, "n", NewItem}, {model.KeyViewLibrary, "X", RemoveItem},
		{model.KeyViewLibrary, "/", Search}, {model.KeyViewLibrary, "q", Back}, {model.KeyViewLibrary, "ctrl+f", PageDown}, {model.KeyViewLibrary, "G", Last},
		{model.KeyViewAgents, "enter", GoToTab}, {model.KeyViewAgents, "d", Details}, {model.KeyViewAgents, "t", Transcript},
		{model.KeyViewAgents, "/", Search}, {model.KeyViewAgents, "N", New}, {model.KeyViewAgents, "q", Back},
		{model.KeyViewAgents, "ctrl+f", PageDown}, {model.KeyViewAgents, "p", model.ActionPark},
		{model.KeyViewTranscript, "/", Search}, {model.KeyViewTranscript, "n", NextMatch}, {model.KeyViewTranscript, "N", PreviousMatch},
		{model.KeyViewChief, "enter", OpenChiefItem}, {model.KeyViewChief, "r", AnswerChief}, {model.KeyViewChief, "g", OpenTask}, {model.KeyViewChief, "X", CallOffTask},
		{model.KeyViewChief, "home", FirstInChief}, {model.KeyViewChief, "G", Last}, {model.KeyViewChief, "d", Details}, {model.KeyViewMemory, "g", First}, {model.KeyViewMemory, "d", ""},
		{model.KeyViewChief, "n", NewChief}, {model.KeyViewEvents, "n", ""}, {model.KeyViewEvents, "/", ""},
	} {
		if got := bound(c.view, c.key); got != c.want {
			t.Errorf("%s %s: %q, want %q", c.key, ViewWords(c.view), got, c.want)
		}
	}
	sorts := map[string]string{"T": SortTitle, "W": SortFolder, "H": SortHost, "S": SortSince, "A": SortAge, "C": SortContext, "0": SortOff}
	for key, want := range sorts {
		for _, v := range Views {
			got := bound(v, key)
			if v == model.KeyViewHosts && got == AddHost {
				continue // A adds a host there, where no agents are sorted
			}
			if v == model.KeyViewBoard && got == Setup {
				continue // S sets attn up there, where none are sorted either
			}
			if v == model.KeyViewAgents && got != want || v != model.KeyViewAgents && got != "" {
				t.Errorf("%s %s: %q", key, ViewWords(v), got)
			}
		}
	}
	tabs := map[string]string{"1": OverviewTab, "2": TranscriptTab, "3": ConversationsTab, "4": EventsTab, "5": BackgroundTab}
	for _, v := range slices.Concat(InAgent, []model.KeyView{model.KeyViewKeys}) {
		for key, tab := range tabs {
			if got := bound(v, key); v == model.KeyViewKeys && got != "" || v != model.KeyViewKeys && got != tab {
				t.Errorf("%s %s: %q", key, ViewWords(v), got)
			}
		}
	}
}

// Resolve applies config.yaml's keys over the defaults, or reports every
// problem with its position.
func TestResolve(t *testing.T) {
	tests := []struct {
		name    string
		entries []Entry
		want    map[string]string // binding → its keys, when fine
		yours   []string
		errs    []string // "line:column: message"
	}{
		{name: "nothing", want: map[string]string{Archived: "a", MoveDown: "j down", Chief: "~ `"}},
		{name: "the chief's key, yours, in place of both", entries: []Entry{entry(2, Chief, "c")}, want: map[string]string{Chief: "c"}, yours: []string{Chief}},
		{name: "yours", entries: []Entry{entry(2, Archived, "A"), entry(3, model.ActionDone, "ctrl+D"), entry(4, MoveDown, "j", "Y")},
			want: map[string]string{Archived: "A", model.ActionDone: "ctrl+d", MoveDown: "j Y"}, yours: []string{Archived, model.ActionDone, MoveDown}},
		{name: "none", entries: []Entry{entry(2, model.ActionDrop)}, want: map[string]string{model.ActionDrop: ""}, yours: []string{model.ActionDrop}},
		{name: "the defaults again", entries: []Entry{entry(2, Archived, "a")}, want: map[string]string{Archived: "a"}},
		{name: "a reserved key its binding always has", entries: []Entry{entry(2, Back, "esc", "Y"), entry(3, Quit, "Q", "ctrl+c")},
			want: map[string]string{Back: "Y", Quit: "Q"}, yours: []string{Back, Quit}},
		{name: "a swap", entries: []Entry{entry(2, model.ActionPark, "s"), entry(3, Shell, "p")},
			want: map[string]string{model.ActionPark: "s", Shell: "p"}, yours: []string{model.ActionPark, Shell}},
		{name: "a key that means one thing in each view", entries: []Entry{entry(2, Previous, "d")}, want: map[string]string{Previous: "d", Details: "d"}, yours: []string{Previous}},
		{name: "a page's key on the board, where no page moves", entries: []Entry{entry(2, Archived, "ctrl+f")},
			want: map[string]string{Archived: "ctrl+f", PageDown: "ctrl+f pgdown"}, yours: []string{Archived}},
		{name: "a page, by keys of yours", entries: []Entry{entry(2, PageDown, "J", "pgdown"), entry(3, PageUp, "K")},
			want: map[string]string{PageDown: "J pgdown", PageUp: "K"}, yours: []string{PageDown, PageUp}},
		{name: "a view's key, yours", entries: []Entry{entry(2, ViewChief, "K")},
			want: map[string]string{ViewChief: "K", EventsTab: "4"}, yours: []string{ViewChief}},
		{name: "a view's number where no view's key acts", entries: []Entry{entry(2, Rebind, "1")},
			want: map[string]string{Rebind: "1", ViewBoard: "1"}, yours: []string{Rebind}},

		{name: "an unknown name", entries: []Entry{entry(2, "archive", "A")},
			errs: []string{`2:3: there is no "archive" to give keys to; did you mean archived? (attn keys lists them all)`}},
		{name: "a name written another way", entries: []Entry{entry(2, "Move-Down", "x")},
			errs: []string{`2:3: there is no "Move-Down" to give keys to; did you mean move_down? (attn keys lists them all)`}},
		{name: "a name like none", entries: []Entry{entry(2, "launch", "x")},
			errs: []string{`2:3: there is no "launch" to give keys to (attn keys lists them all)`}},
		{name: "marking read", entries: []Entry{entry(2, model.ActionSeen, "m")},
			errs: []string{"2:3: seen takes no key: going to an agent, or opening it, marks it read"}},
		// Removed bindings are refused like unknown names, failing the whole
		// file, and the error says what replaces them.
		{name: "park until, gone", entries: []Entry{entry(2, Archived, "A"), entry(3, "park_until", "P")},
			errs: []string{"3:3: park_until is gone: wait (Waiting on…), on a time, brings an agent back at it; take this line out"}},
		{name: "a reply, gone", entries: []Entry{entry(2, "reply", "c"), entry(3, model.ActionWait, "P")},
			errs: []string{"2:3: reply is gone: go_to_tab (Enter) goes to the agent, to answer it there; take this line out"}},
		{name: "an errand's agent, gone", entries: []Entry{entry(2, "open_errand_agent", "o"), entry(3, model.ActionWait, "P")},
			errs: []string{"2:3: open_errand_agent is gone: open_chief_item opens what is selected in the chief's view; take this line out"}},
		{name: "the key to a task's agent, gone", entries: []Entry{entry(2, "go_to_task", "o"), entry(3, model.ActionWait, "P")},
			errs: []string{"2:3: go_to_task is gone: open_chief_item (Enter) goes to the task's agent, and open_task opens its page; take this line out"}},
		{name: "a name given twice", entries: []Entry{entry(2, Archived, "A"), entry(5, Archived, "b")},
			errs: []string{"5:3: archived is given keys twice: on line 2, and here"}},
		{name: "keys attn doesn't take", entries: []Entry{entry(2, Details, "alt+d", "Y"), entry(3, Archived, "g g")},
			errs: []string{`2:10: details: "alt+d" isn't a key attn takes: macOS terminals type a character for Option+x (≈) unless set to send Esc+, so attn takes no alt`,
				`3:10: archived: "g g" isn't a key attn takes: attn takes one key at a time, never a sequence of them`}},
		{name: "a reserved key", entries: []Entry{entry(2, Details, "Y", "esc"), entry(3, Archived, "ctrl+c")},
			errs: []string{"2:11: details: esc always goes back, so nothing else takes it", "3:10: archived: ctrl+c always quits, so nothing else takes it"}},
		{name: "the key that answers it", entries: []Entry{entry(2, DestroyHost, "X", "y")},
			errs: []string{"2:11: destroy_host: y says yes to what it asks, so it can't ask it too"}},
		{name: "a key given twice", entries: []Entry{entry(2, MoveDown, "Y", "Y")}, errs: []string{"2:11: move_down: Y is given twice"}},
		{name: "a key bound twice in a view", entries: []Entry{entry(2, model.ActionPark, "Z"), entry(4, model.ActionDrop, "Z")},
			errs: []string{"4:10: Z is both Park and Drop on the board, in Agents, in Archived and in an agent's view"}},
		{name: "a key a default has", entries: []Entry{entry(3, Archived, "d")},
			errs: []string{"3:10: d is both Details and Archived on the board"}},
		{name: "a default's key taken elsewhere", entries: []Entry{entry(2, Rebind, "j")},
			errs: []string{"2:10: j is both Move down and Rebind in the keys"}},
		{name: "a page's key taken where a page moves", entries: []Entry{entry(2, Details, "ctrl+b")},
			errs: []string{"2:10: ctrl+b is both Page up and Details in Agents, in Archived, in the chief's view and in Hosts"}},
		{name: "a view's number taken where it switches", entries: []Entry{entry(2, model.ActionPark, "3")},
			errs: []string{"2:10: 3 is both Hosts and Park on the board, in Agents and in Archived", "2:10: 3 is both Conversations tab and Park in an agent's view"}},
		{name: "every problem, in order", entries: []Entry{entry(4, "nope", "x"), entry(2, Archived, "alt+a")},
			errs: []string{`2:10: archived: "alt+a" isn't a key attn takes: macOS terminals type a character for Option+x (≈) unless set to send Esc+, so attn takes no alt`,
				`4:3: there is no "nope" to give keys to (attn keys lists them all)`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, problems := Resolve(Defaults(actions), tt.entries)
			var errs []string
			for _, p := range problems {
				errs = append(errs, strings.TrimPrefix(p.String(), "line "))
			}
			if want := located(tt.errs); !slices.Equal(errs, want) {
				t.Fatalf("problems:\n %q\nwant\n %q", errs, want)
			}
			if len(tt.errs) > 0 {
				return
			}
			var yours []string
			for _, b := range got {
				if want, ok := tt.want[b.Name]; ok && strings.Join(b.Keys, " ") != want {
					t.Errorf("%s takes %q, want %q", b.Name, b.Keys, want)
				}
				if b.Yours {
					yours = append(yours, b.Name)
				}
			}
			slices.Sort(yours)
			slices.Sort(tt.yours)
			if !slices.Equal(yours, tt.yours) {
				t.Errorf("yours %v, want %v", yours, tt.yours)
			}
		})
	}
}

// located formats each "line:column: message" as ConfigProblem.String
// does.
func located(errs []string) []string {
	out := make([]string, 0, len(errs))
	for _, e := range errs {
		at, msg, _ := strings.Cut(e, ": ")
		line, col, _ := strings.Cut(at, ":")
		out = append(out, line+", column "+col+": "+msg)
	}
	return out
}

// Rebinding to a free key applies at once, to another binding's key swaps
// the two, and is refused with a reason for a reserved key, the binding's
// own, a key two others have, or a swap that would bind another key
// twice.
func TestRebinding(t *testing.T) {
	d := Defaults(actions)
	tests := []struct {
		name, binding, key string
		bindings           []model.Binding
		set                map[string]string
		other              string
		err                string
	}{
		{name: "free", binding: Archived, key: "A", set: map[string]string{Archived: "A"}},
		{name: "keeps the rest", binding: MoveDown, key: "Y", set: map[string]string{MoveDown: "Y down"}},
		{name: "a key it has after its first", binding: MoveDown, key: "down", set: map[string]string{MoveDown: "down"}},
		{name: "a swap", binding: model.ActionPark, key: "s", set: map[string]string{model.ActionPark: "s", Shell: "p"}, other: Shell},
		{name: "a swap whose other acts where the key is taken", binding: model.ActionPark, key: "d",
			err: "that would leave p bound to both Details and Pause the host in Hosts"},
		{name: "a swap keeps the other's rest", binding: Archived, key: "j", set: map[string]string{Archived: "j", MoveDown: "a down"}, other: MoveDown},
		{name: "from a binding with no key", binding: model.ActionDrop, key: "d",
			bindings: With(d, map[string][]string{model.ActionDrop: {}}, nil), set: map[string]string{model.ActionDrop: "d", Details: ""}, other: Details},
		{name: "a key free in its views", binding: Previous, key: "d", set: map[string]string{Previous: "d"}},
		{name: "the chief's, in place of both", binding: Chief, key: "c", set: map[string]string{Chief: "c"}},
		{name: "the chief's ` alone", binding: Chief, key: "`", set: map[string]string{Chief: "`"}},
		{name: "the chief's, a swap", binding: Chief, key: "a", set: map[string]string{Chief: "a", Archived: "~"}, other: Archived},
		{name: "the chief's own", binding: Chief, key: "~", err: "~ is already Chief of staff's key"},
		{name: "its own", binding: Archived, key: "a", err: "a is already Archived's key"},
		{name: "reserved", binding: Archived, key: "esc", err: "esc always goes back, so nothing else takes it"},
		{name: "the key that answers it", binding: DestroyHost, key: "y", err: "y says yes to what it asks, so it can't ask it too"},
		{name: "the key that answers it, of a task", binding: CallOffTask, key: "y", err: "y says yes to what it asks, so it can't ask it too"},
		{name: "two others'", binding: Details, key: "q", err: "q is already Back in Agents, in Archived, in the chief's view and in Hosts and Quit on the board: pick another key"},
		{name: "a swap that binds another twice", binding: Search, key: "d",
			bindings: With(d, map[string][]string{Details: {"d"}, Search: {"a"}}, nil),
			err:      "that would leave a bound to both Details and Archived on the board"},
		{name: "unknown", binding: "nope", key: "x", err: `there is no "nope"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bindings := tt.bindings
			if bindings == nil {
				bindings = d
			}
			set, other, err := Rebinding(bindings, tt.binding, tt.key)
			if tt.err != "" {
				if !errors.Is(err, ErrRebind) || err.Error() != ErrRebind.Error()+": "+tt.err {
					t.Fatalf("err %v, want %q", err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for name, ks := range set {
				got[name] = strings.Join(ks, " ")
			}
			if !maps.Equal(got, tt.set) {
				t.Errorf("set %v, want %v", got, tt.set)
			}
			if (other == nil) != (tt.other == "") || other != nil && other.Binding.Name != tt.other {
				t.Errorf("other %+v, want %q", other, tt.other)
			}
			if c := Conflicts(With(bindings, set, nil)); len(c) > 0 {
				t.Errorf("the rebinding conflicts: %v", c)
			}
		})
	}
}

// Resetting restores a binding's defaults alone when that binds no key
// twice; together with the one binding holding its default when restoring
// both binds none (undoing a swap); and otherwise refuses, saying what
// the default would conflict with.
func TestResetting(t *testing.T) {
	d := Defaults(actions)
	tests := []struct {
		name, binding string
		set           map[string][]string
		reset         []string
		key, err      string
	}{
		{name: "alone", binding: Archived, set: map[string][]string{Archived: {"A"}}, reset: []string{Archived}},
		{name: "at its defaults", binding: Archived, reset: []string{Archived}},
		{name: "the chief's two", binding: Chief, set: map[string][]string{Chief: {"c"}}, reset: []string{Chief}},
		{name: "a swap, undone", binding: model.ActionPark, set: map[string][]string{model.ActionPark: {"s"}, Shell: {"p"}},
			reset: []string{model.ActionPark, Shell}, key: "p"},
		{name: "the other way", binding: Shell, set: map[string][]string{model.ActionPark: {"s"}, Shell: {"p"}},
			reset: []string{Shell, model.ActionPark}, key: "s"},
		{name: "a default of several", binding: MoveLeft, set: map[string][]string{MoveLeft: {"x"}, MoveRight: {"h", "left"}},
			reset: []string{MoveLeft, MoveRight}, key: "h"},
		{name: "the other's default taken in turn", binding: model.ActionPark,
			set: map[string][]string{model.ActionPark: {"d"}, Details: {"a"}, Archived: {"p"}},
			err: "default would leave p bound to both Archived and Park on the board: rebind the other first"},
		{name: "the other's free default", binding: Details, set: map[string][]string{Details: {"x"}, Archived: {"d"}},
			reset: []string{Details, Archived}, key: "d"},
		{name: "two others", binding: model.ActionPark, set: map[string][]string{model.ActionPark: {"x"}, Details: {"p"}, Previous: {"p"}},
			err: "default would leave p bound to both Details and Park on the board, in Agents and in Archived: rebind the other first"},
		{name: "unknown", binding: "nope", err: `there is no "nope"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bindings := With(d, tt.set, nil)
			reset, key, err := Resetting(bindings, tt.binding)
			if tt.err != "" {
				if !errors.Is(err, ErrReset) || err.Error() != ErrReset.Error()+": "+tt.err || reset != nil {
					t.Fatalf("reset %v, err %v, want %q", reset, err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(reset, tt.reset) || key != tt.key {
				t.Errorf("reset %v, key %q; want %v, %q", reset, key, tt.reset, tt.key)
			}
			if c := Conflicts(With(bindings, nil, reset)); len(c) > 0 {
				t.Errorf("the reset conflicts: %v", c)
			}
		})
	}
}

// Taken names other bindings with a key, in the views the asked binding
// acts in.
func TestTaken(t *testing.T) {
	d := Defaults(actions)
	uses := Taken(d, model.ActionPark, "d")
	if len(uses) != 1 || uses[0].String() != "Details on the board, in Agents and in Archived" {
		t.Errorf("d for park: %v", uses)
	}
	if uses := Taken(d, Previous, "d"); len(uses) != 0 {
		t.Errorf("d in an agent's view: %v", uses)
	}
}

// Free lists every key no binding has in a view, reserved ones excluded.
func TestFree(t *testing.T) {
	d := Defaults(actions)
	board := Free(d, model.KeyViewBoard)
	for _, k := range []string{"a", "b", "d", "j", "p", "s", "!", "/", "enter", "esc", "ctrl+c"} {
		if slices.Contains(board, k) {
			t.Errorf("%q free on the board", k)
		}
	}
	for _, k := range []string{"f", "[", "ctrl+d", "tab", "c", "P"} {
		if !slices.Contains(board, k) {
			t.Errorf("%q isn't free on the board", k)
		}
	}
	if agent := Free(d, model.KeyViewAgent); !slices.Contains(agent, "d") || slices.Contains(agent, "[") {
		t.Error("d and [ in an agent's view")
	}
	// c (compose a reply) and P (park until a time) were removed, so they are
	// free wherever keys act on an agent.
	for _, v := range onAgents {
		if free := Free(d, v); !slices.Contains(free, "c") || !slices.Contains(free, "P") {
			t.Errorf("c free %v, P free %v %s", slices.Contains(free, "c"), slices.Contains(free, "P"), ViewWords(v))
		}
	}
}

// A conflict between the same bindings in several views is one conflict
// naming them all; other bindings sharing the key elsewhere are another.
func TestConflictsAcrossViews(t *testing.T) {
	c := Conflicts(With(Defaults(actions), map[string][]string{Details: {"x"}, Search: {"x"}, model.ActionDrop: {"x"}, Next: {"x"}}, nil))
	said := make([]string, 0, len(c))
	for _, x := range c {
		said = append(said, x.String())
	}
	want := []string{"x is Details, Search and Drop on the board, in Agents and in Archived",
		"x is Next agent, Decline the chief's proposal and Drop on an agent's Overview",
		"x is Search, Next agent and Drop on a transcript",
		"x is both Next agent and Drop on an agent's Conversations, on an agent's Events and on an agent's Background",
		"x is both Details and Decline the chief's proposal in the chief's view",
		"x is both Search and Forget the note in the chief's memory"}
	if !slices.Equal(said, want) {
		t.Errorf("conflicts %q, want %q", said, want)
	}
}
