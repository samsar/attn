package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// hostsPicker is the picker with this Mac and two hosts to choose from, this Mac
// and one of them with two harnesses.
func hostsPicker(t *testing.T, w, h int) Model {
	t.Helper()
	m, _ := hostsPickerAPI(t, w, h)
	return m
}

// hostsPickerAPI is hostsPicker with the daemon it reads.
func hostsPickerAPI(t *testing.T, w, h int) (Model, *fakeAPI) {
	t.Helper()
	f := withOpenCode(cardFixture(t), "2.5.1", "")
	f.Board.Columns[0].Rows[0].Host, f.Board.Columns[0].Rows[0].Cwd = "box", "/home/dev/projects/keep"
	f.Board.Columns[0].Rows[1].Host, f.Board.Columns[0].Rows[1].Cwd = "box", "/home/dev/projects/atlas"
	m, api := apiModel(t, f, w, h)
	api.archived = leftFolders()
	api.mu.Lock()
	api.hosts = []model.Host{
		{Name: "box", Kind: model.HostKindSSH, State: model.HostConnected, SSH: "dev@box.example", Home: "/home/dev",
			Harnesses: []model.HostHarness{{ID: model.HarnessClaude, Hooks: true}, openCodeThere()}},
		{Name: "gpu", Kind: model.HostKindSSH, State: model.HostConnected, SSH: "ml@gpu.example", Home: "/home/ml"},
	}
	api.mu.Unlock()
	m = run(t, m, m.fetchCmd())
	m.homeDir = pickerHome
	m, cmd := pressCmd(t, m, "N")
	return settle(t, m, cmd), api
}

// A popup is as tall, as wide and in the same place whatever is typed, chosen
// or in use, on a screen of any size it fits.
func TestPopupsKeepOneSize(t *testing.T) {
	keys := func(k ...string) [][]string {
		out := make([][]string, len(k))
		for i, one := range k {
			out[i] = strings.Fields(one)
		}
		return out
	}
	long := strings.Join(strings.Split(strings.Repeat("words", 60), ""), " ")
	for _, tc := range []struct {
		name  string
		open  func(t *testing.T, w, h int) Model
		steps [][]string
	}{
		{"new agent", hostsPicker, keys("down", "down", "tab", "right", "right", "right", "tab", "right", "right", "tab", "/ n o w h e r e", "ctrl+u", "z z z", "enter", "ctrl+u ~ /", "shift+tab", "left")},
		{"new agent, one machine", func(t *testing.T, w, h int) Model { m, _ := pickerModel(t, w, h); return m }, keys("down", "up up", "tab", "z z z", "enter", "ctrl+u ~ x", "enter")},
		{"new agent, a host with no folders", func(t *testing.T, w, h int) Model { return nextHost(t, nextHost(t, hostsPicker(t, w, h))) },
			keys("z z z", "ctrl+u ~ / x", "tab", "left", "left")},
		{"add a host, several providers", func(t *testing.T, w, h int) Model {
			m, api, _ := addModel(t, w, h)
			m.providersRead = false
			m = serve(t, m, api, func() { api.providers = severalProviders() })
			return press(t, m, "A")
		}, keys("tab", "right", "right", "right", "right", "left", "left", "tab", "space", "tab", "space", "tab", "tab", "s b", "- !")},
		{"add a host", func(t *testing.T, w, h int) Model { m, _, _ := addModel(t, w, h); return switchBy(t, m, "A") },
			keys("tab", "right", "tab", "- x", "tab", "tab", "s b 3", "tab", "left", "tab", "space", "tab", "space", "tab", "B O X", "ctrl+u - x")},
		{"edit card", func(t *testing.T, w, h int) Model {
			m, _ := openModel(t, cardFixture(t), w, h, 0, 1)
			return press(t, m, "e")
		}, keys("tab", "tab", "tab", "tab", "tab", "tab", "tab", "tab", "tab", long, "tab", "a", "tab", "b", "tab", "c", "tab", "d", "tab", "e", "tab", "tab", "tab")},
		{"waiting on", func(t *testing.T, w, h int) Model {
			return press(t, boardModel(t, loadFixture(t, "mixed"), w, h), "j", "w")
		}, keys("down", "down", "down", "down", "6", "d o c s")},
		{"the palette", func(t *testing.T, w, h int) Model { return press(t, boardModel(t, cardFixture(t), w, h), ":") },
			keys("down", "pgdown", "end", "t h e m e", "down", "ctrl+u z z z z", "ctrl+u a")},
		{"the keys", func(t *testing.T, w, h int) Model { return press(t, boardModel(t, cardFixture(t), w, h), "?") },
			keys("j", "j", "ctrl+f", "r", "q", "esc", "/", "p a g e", "enter", "esc")},
		{"setup", func(t *testing.T, w, h int) Model {
			s := &fakeSetup{glance: model.SetupGlance{Ask: true}, found: found()}
			m, api := setupModel(t, s, w, h)
			m = fetched(t, m, api)
			m.clock = func() time.Time { return testNow.Add(readFirst) }
			return m
		}, keys("down", "down", "space", "v", "up", "up", "up", "space", "down", "down", "down", "v", "enter")},
		{"setup, one step failing", func(t *testing.T, w, h int) Model {
			s := &fakeSetup{glance: model.SetupGlance{Ask: true}, found: found(), failing: map[string]string{"claudehooks": "/Users/test/.claude/settings.json isn't JSON"}}
			m, api := setupModel(t, s, w, h)
			m = fetched(t, m, api)
			m.clock = func() time.Time { return testNow.Add(readFirst) }
			return m
		}, keys("down", "enter")},
		{"end one at work", func(t *testing.T, w, h int) Model {
			m, _ := endingModel(t, w, h, "is working")
			return press(t, m, "D")
		}, keys("x", "j")},
		{"a host's key", func(t *testing.T, w, h int) Model {
			m, _, attn := keyModel(t, w, h)
			return asksKey(t, m, attn, "N")
		}, keys("l a b", ". e x a m p l e", "ctrl+u", long)},
		{"new in the library", func(t *testing.T, w, h int) Model { m, _ := libraryModel(t, libraryFiles(t), w, h, "n"); return m },
			keys("right", "right", "tab", "a / b", "enter", "ctrl+u", long, "ctrl+u s c o p e")},
	} {
		for _, size := range [][2]int{{200, 50}, {120, 32}, {80, 24}, {60, 20}, {phoneW, phoneH}, {phoneW, 26}} {
			t.Run(fmt.Sprintf("%s/%dx%d", tc.name, size[0], size[1]), func(t *testing.T) {
				m := tc.open(t, size[0], size[1])
				top, height, width := popupAt(t, m)
				for _, step := range tc.steps {
					for _, k := range step {
						next, cmd := pressCmd(t, m, k)
						m = next
						switch {
						case k == "enter" && cmd != nil && m.picker != nil:
							m = run(t, m, cmd)
						case k == "enter" && m.setup.panel != nil && m.setup.panel.doing:
							if a, h, w := popupAt(t, m); a != top || h != height || w != width {
								t.Fatalf("setting up: row %d, %d by %d, not row %d, %d by %d", a, w, h, top, width, height)
							}
							m = settle(t, m, cmd)
						}
					}
					if a, h, w := popupAt(t, m); a != top || h != height || w != width {
						t.Fatalf("after %q: row %d, %d by %d, not row %d, %d by %d:\n%s", step, a, w, h, top, width, height, ansi.Strip(m.View().Content))
					}
				}
			})
		}
	}
}

// severalProviders are three that make machines, with different flags.
func severalProviders() []model.Provider {
	two := model.Provider{Name: "orbital", Capabilities: []string{"create", "destroy"}, MaxCreated: 12, Options: []model.ProviderOption{
		{Name: "gpu", Kind: model.OptionFlag, Words: "with a graphics card, billed by the hour"},
		{Name: "persistent", Kind: model.OptionFlag, Words: "its disk stays when it stops, and is billed by the gigabyte until you destroy it, whether it runs or not"},
	}}
	return []model.Provider{exeProvider, fakeProvider, two}
}

// With several providers the form offers each, by name, and what it makes and
// its own flags follow the one chosen, which Enter asks for. On the narrowest
// screen the names may be cut, and the note has the whole one.
func TestAddHostOfSeveralProviders(t *testing.T) {
	for _, size := range [][2]int{{120, 32}, {80, 24}, {60, 20}, {40, 20}} {
		m, api, attn := addModel(t, size[0], size[1])
		m.providersRead = false
		m = serve(t, m, api, func() { api.providers = severalProviders() })
		m = press(t, typedIn(t, press(t, m, "A"), "sb3"), "tab")
		for _, p := range severalProviders() {
			box := m.hostFormBox(*m.hostForm)
			if says := wordsIn(box); chosen(m) != p.Name || size[0] > 40 && !strings.Contains(says, "new at "+p.Name) || !strings.Contains(says, p.Name+" makes sb3-<6 hex>") {
				t.Errorf("%v: on %q, want %s:\n%s", size, chosen(m), p.Name, ansi.Strip(box))
			}
			for _, o := range p.Options {
				if !strings.Contains(wordsIn(box), o.Name+" [ ] ") {
					t.Errorf("%v: %s lacks %s:\n%s", size, p.Name, o.Name, ansi.Strip(box))
				}
			}
			m = press(t, m, "right")
		}
		if chosen(m) != "ssh" || !strings.Contains(formWords(m), " destination ") {
			t.Errorf("%v: past the last provider: on %q", size, chosen(m))
		}
		m = press(t, m, "left", "tab", "tab", "space")
		if _, cmd := pressCmd(t, m, "enter"); cmd == nil || strings.Join(attn.last().args, " ") != "host new sb3 orbital --option persistent=true --hooks" {
			t.Errorf("%v: ran %q", size, attn.last().args)
		}
	}
}

// A choice whose options don't fit shows the page the chosen one is on, whole,
// with ‹ and › where there are more: every option comes round, none is cut, and
// those on a page keep their place while you go through it.
func TestChoicePages(t *testing.T) {
	const hosts = 14
	options := append(make([]string, 0, 1+hosts), "this machine")
	for i := range hosts {
		options = append(options, fmt.Sprintf("host-%0*d", 2+i%5, i))
	}
	for _, w := range []int{200, 80, 60, 40} {
		m := boardModel(t, cardFixture(t), w, 24)
		k := m.kit(popMid, 9)
		places := map[string]string{}
		for at, name := range options {
			line := ansi.Strip(k.choice("where", options, at, true))
			if n := lipgloss.Width(line); n > k.w {
				t.Fatalf("%d wide, on %s: %d cells of %d: %q", w, name, n, k.w, line)
			}
			if !strings.Contains(line+" ", " "+name+" ") || strings.Contains(line, "…") {
				t.Errorf("%d wide: %s isn't whole in %q", w, name, line)
			}
			shows := strings.Fields(strings.NewReplacer("this machine", "this_machine", "›", " ", "‹", " ").Replace(line))[1:]
			first, last := strings.ReplaceAll(shows[0], "_", " "), strings.ReplaceAll(shows[len(shows)-1], "_", " ")
			if before := strings.Contains(line, "‹"); before != (first != options[0]) {
				t.Errorf("%d wide, on %s: ‹ %v in %q", w, name, before, line)
			}
			if after := strings.HasSuffix(line, " ›"); after != (last != options[len(options)-1]) {
				t.Errorf("%d wide, on %s: › %v in %q", w, name, after, line)
			}
			if was, ok := places[first]; ok && was != line {
				t.Errorf("%d wide: on %s the page moved:\n%q\n%q", w, name, was, line)
			}
			places[first] = line
		}
	}
	// One too long for its field alone is cut.
	k := boardModel(t, cardFixture(t), 40, 24).kit(popMid, 9)
	if line := ansi.Strip(k.choice("where", []string{"local", strings.Repeat("x", 60)}, 1, true)); lipgloss.Width(line) > k.w || !strings.Contains(line, "…") {
		t.Errorf("a long name: %q", line)
	}
}

// On a short screen a popup gives up its blank lines, then its note, then the
// end of its body, never its title, its keys or the screen's edge; it is whole
// from the size it fits.
func TestSqueezed(t *testing.T) {
	full := boardModel(t, cardFixture(t), 80, 24)
	k := full.kit(popMid, 0)
	p := pop{width: popMid, title: "A title", leave: "close", note: k.help("the note"), noteRows: 3, primary: popKey{cap: "enter", label: "go"}}
	for i := range 6 {
		p.body = append(p.body, fmt.Sprintf("row %d", i))
	}
	p.body = slices.Insert(p.body, 3, "")
	was := 0
	for h := minHeight; h <= 24; h++ {
		for _, w := range []int{minWidth, 60, 80} {
			m := full
			m.w, m.h = w, h
			box := m.popup(p)
			lines := strings.Split(ansi.Strip(box), "\n")
			if len(lines) > h || lipgloss.Width(box) > w-2*m.moat() {
				t.Errorf("%dx%d: the popup is %dx%d", w, h, lipgloss.Width(box), len(lines))
			}
			for _, l := range lines {
				if lipgloss.Width(l) != lipgloss.Width(lines[0]) {
					t.Errorf("%dx%d: a ragged edge: %q", w, h, l)
				}
			}
			says := wordsIn(box)
			if !strings.HasPrefix(says, "A title row 0 ") || !strings.HasSuffix(says, " enter go esc close") {
				t.Errorf("%dx%d: it says %q", w, h, says)
			}
			_, _, whole := m.squeezed(p)
			if all := strings.Contains(says, "row 5") && strings.Contains(says, "the note"); all != whole {
				t.Errorf("%dx%d: whole %v, and it says %q", w, h, whole, says)
			}
			if n := strings.Count(says, "row "); w == 80 {
				if n < was {
					t.Errorf("%dx%d: %d rows, fewer than on a shorter screen", w, h, n)
				}
				was = n
			}
		}
	}
	m := full
	m.h = 16
	if _, spacing, whole := m.squeezed(p); !whole || spacing == popRoomy {
		t.Errorf("16 rows: spacing %d, whole %v", spacing, whole)
	}
}

// Cut, a popup still shows the row the keys act on, and a row its label.
func TestSqueezedShowsTheRowInUse(t *testing.T) {
	m := press(t, boardModel(t, loadFixture(t, "mixed"), minWidth, minHeight), "w")
	for i, o := range m.form.options {
		if box, _ := popupOn(stripped(m)); !strings.Contains(strings.Join(box, "\n"), "› "+fmt.Sprintf(" %d  %s", i+1, o.label)) {
			t.Errorf("on %s:\n%s", o.label, strings.Join(box, "\n"))
		}
		m = press(t, m, "down")
	}
	s, api := setupModel(t, &fakeSetup{found: found()}, 60, 12)
	s = pressAll(t, fetched(t, s, api), "S")
	for range s.setup.panel.rows() {
		if box, _ := popupOn(stripped(s)); !strings.Contains(strings.Join(box, "\n"), "› [") {
			t.Errorf("setup, on row %d:\n%s", s.setup.panel.row, strings.Join(box, "\n"))
		}
		s = press(t, s, "down")
	}
	e, _ := endingModel(t, minWidth, 24, "is working")
	if says := wordsIn(e.formBox(*press(t, e, "D").form)); !strings.Contains(says, " e End it ") || !strings.Contains(says, " l Leave it") {
		t.Errorf("one at work: %s", says)
	}
}

// Every popup opens on the smallest screen and up, its title and the way out in
// view, and nothing drawn past the screen.
func TestPopupsOnSmallScreens(t *testing.T) {
	for name, open := range map[string]func(t *testing.T, w, h int) Model{
		"new agent":   hostsPicker,
		"add a host":  func(t *testing.T, w, h int) Model { m, _, _ := addModel(t, w, h); return switchBy(t, m, "A") },
		"the palette": func(t *testing.T, w, h int) Model { return press(t, boardModel(t, cardFixture(t), w, h), ":") },
		"the keys":    func(t *testing.T, w, h int) Model { return press(t, boardModel(t, cardFixture(t), w, h), "?") },
		"edit card": func(t *testing.T, w, h int) Model {
			m, _ := openModel(t, cardFixture(t), w, h, 0, 1)
			return press(t, m, "e")
		},
		"waiting on": func(t *testing.T, w, h int) Model { return press(t, boardModel(t, loadFixture(t, "mixed"), w, h), "w") },
		"drop":       func(t *testing.T, w, h int) Model { return press(t, boardModel(t, loadFixture(t, "mixed"), w, h), "X") },
		"setup": func(t *testing.T, w, h int) Model {
			m, api := setupModel(t, &fakeSetup{glance: model.SetupGlance{Ask: true}, found: found()}, w, h)
			return fetched(t, m, api)
		},
		"destroy": func(t *testing.T, w, h int) Model {
			m, _, _ := actModel(t, w, h)
			return press(t, onHost(t, m, "sb7"), "X")
		},
		"move": func(t *testing.T, w, h int) Model {
			m, api := apiModel(t, cardFixture(t), w, h)
			api.preview = model.MovePreview{Variables: []string{"AWS_PROFILE", "VIRTUAL_ENV"}}
			return runPalette(t, m, "move into attn")
		},
	} {
		for _, size := range [][2]int{{minWidth, minHeight}, {40, 12}, {60, 10}, {60, 16}, {80, 12}, {80, 16}, {80, 24}} {
			t.Run(fmt.Sprintf("%s/%dx%d", name, size[0], size[1]), func(t *testing.T) {
				m := open(t, size[0], size[1])
				fitsTheWindow(t, m)
				box, _ := popupOn(stripped(m))
				if len(box) == 0 {
					t.Fatalf("no popup:\n%s", stripped(m))
				}
				if keys := box[len(box)-2]; !strings.Contains(keys, "esc") {
					t.Errorf("no way out in %q:\n%s", keys, strings.Join(box, "\n"))
				}
			})
		}
	}
}

// popupAt is the row the popup on m's screen begins on, and its size.
func popupAt(t *testing.T, m Model) (top, height, width int) {
	t.Helper()
	box, top := popupOn(ansi.Strip(m.View().Content))
	if len(box) == 0 {
		t.Fatalf("no popup on the screen:\n%s", ansi.Strip(m.View().Content))
	}
	return top, len(box), lipgloss.Width(box[0])
}

// popupOn is the popup's own lines on screen, whole, and the row they begin
// on; none where there is no popup.
func popupOn(screen string) (box []string, top int) {
	left, right := 0, 0
	for y, l := range strings.Split(screen, "\n") {
		// The popup's corners are the only ones its moat keeps apart, or, on a narrow
		// screen, at the screen's edges.
		if strings.HasPrefix(l, "╭─ ") && strings.HasSuffix(l, "─╮") && box == nil {
			left, right, top = 0, lipgloss.Width(l), y
		}
		if i := strings.Index(l, "  ╭─ "); i >= 0 && box == nil {
			left, right, top = lipgloss.Width(l[:i+2]), lipgloss.Width(l[:strings.LastIndex(l, "╮")])+1, y
		}
		if right == 0 {
			continue
		}
		box = append(box, ansi.Cut(l, left, right))
		if strings.HasPrefix(box[len(box)-1], "╰") {
			return box, top
		}
	}
	return nil, 0
}

// wordsIn is box's words, single-spaced, without its edges.
func wordsIn(box string) string {
	edges := strings.NewReplacer("│", " ", "─", " ", "╭", " ", "╮", " ", "╰", " ", "╯", " ", "├", " ", "┤", " ", "▌", " ")
	return strings.Join(strings.Fields(edges.Replace(ansi.Strip(box))), " ")
}
