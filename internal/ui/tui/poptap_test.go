package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// narrowPopup is a popup, how it opens, and the keys that go through its rows.
type narrowPopup struct {
	name string
	open func(t *testing.T, w, h int) Model
	by   []string
}

func narrowPopups() []narrowPopup {
	form := func(k string) func(t *testing.T, w, h int) Model {
		return func(t *testing.T, w, h int) Model { return press(t, boardModel(t, loadFixture(t, "mixed"), w, h), k) }
	}
	return []narrowPopup{
		{"new agent", hostsPicker, []string{"down", "tab"}},
		{"palette", form(":"), []string{"down"}},
		{"keys", form("?"), []string{"down"}},
		{"add host", func(t *testing.T, w, h int) Model { m, _, _ := addModel(t, w, h); return switchBy(t, m, "A") }, []string{"tab"}},
		{"edit card", func(t *testing.T, w, h int) Model {
			m, _ := openModel(t, cardFixture(t), w, h, 0, 1)
			return press(t, m, "e")
		}, []string{"tab"}},
		{"waiting on", form("w"), []string{"down"}},
		{"drop", form("X"), nil},
		{"end or leave", func(t *testing.T, w, h int) Model {
			m, _ := endingModel(t, w, h, "is working")
			return press(t, m, "D")
		}, nil},
		{"setup", func(t *testing.T, w, h int) Model {
			m, api := setupModel(t, &fakeSetup{glance: model.SetupGlance{Ask: true}, found: found()}, w, h)
			return fetched(t, m, api)
		}, []string{"down"}},
		{"destroy", func(t *testing.T, w, h int) Model {
			m, _, _ := actModel(t, w, h)
			return press(t, onHost(t, m, "sb7"), "X")
		}, nil},
		{"move", func(t *testing.T, w, h int) Model {
			m, api := apiModel(t, cardFixture(t), w, h)
			api.preview = model.MovePreview{Variables: []string{"AWS_PROFILE", "VIRTUAL_ENV"}}
			return runPalette(t, m, "move into attn")
		}, nil},
		{"host key", func(t *testing.T, w, h int) Model { m, _, attn := keyModel(t, w, h); return asksKey(t, m, attn, "N") }, nil},
		{"new item", func(t *testing.T, w, h int) Model { m, _ := libraryModel(t, libraryFiles(t), w, h, "n"); return m }, []string{"tab"}},
		{"remove item", func(t *testing.T, w, h int) Model {
			m, _ := libraryModel(t, libraryFiles(t), w, h)
			return runPalette(t, m, "remove comments")
		}, nil},
		{"news", func(t *testing.T, w, h int) Model {
			m := boardModel(t, loadFixture(t, "mixed"), w, h)
			m.renews.news = &newsPanel{}
			return m
		}, nil},
		{"pick up", func(t *testing.T, w, h int) Model {
			m, _ := archivedModelOf(t, archivedAgents(), w, h)
			return press(t, m, "G", "u")
		}, nil},
	}
}

// Golden popups on a phone, the keyboard down and up.
func TestNarrowPopups(t *testing.T) {
	for _, p := range narrowPopups() {
		for _, h := range []int{phoneH, 18} {
			name := fmt.Sprintf("narrow_popup_%s_%dx%d", strings.ReplaceAll(p.name, " ", "_"), phoneW, h)
			t.Run(name, func(t *testing.T) { golden(t, name, p.open(t, phoneW, h)) })
		}
	}
}

// Under 60 columns a popup has the whole width, whatever the height, its title, the row
// in use and the way out in view; from 60 on it keeps its moat.
func TestNarrowPopupsFit(t *testing.T) {
	for _, p := range narrowPopups() {
		t.Run(p.name, func(t *testing.T) {
			t.Parallel()
			opened := p.open(t, phoneW, phoneH)
			for w := minWidth; w <= narrowWidth+1; w++ {
				for _, h := range []int{minHeight, 12, 18, roomyHeight, phoneH} {
					m := resized(t, opened, w, h)
					fitsTheWindow(t, m)
					box, _ := popupOn(stripped(m))
					if len(box) == 0 {
						t.Fatalf("%dx%d: no popup:\n%s", w, h, stripped(m))
					}
					want := w
					if w >= narrowWidth {
						want = min(w-2*popMoat, popMid)
					}
					for _, l := range box {
						if n := lipgloss.Width(l); n != want {
							t.Fatalf("%dx%d: %d cells of %d: %q", w, h, n, want, l)
						}
					}
					if !strings.Contains(box[len(box)-2], " esc ") {
						t.Errorf("%dx%d: no way out in %q", w, h, box[len(box)-2])
					}
					if p.by != nil && !slices.ContainsFunc(popLines(m.popupOpen()), inUse) {
						t.Errorf("%dx%d: no row in use:\n%s", w, h, strings.Join(box, "\n"))
					}
				}
			}
			if back := resized(t, resized(t, opened, 120, 40), phoneW, phoneH); stripped(back) != stripped(opened) {
				t.Errorf("60 columns crossed and back:\n%s", stripped(back))
			}
		})
	}
}

// tapPop is a tap on the popup's line y, at its cell x.
func tapPop(t *testing.T, m Model, x, y int) Model {
	t.Helper()
	_, top := m.popupCell(m.popupOpen())
	next, cmd := m.Update(tea.MouseClickMsg{X: x + popEdges/2, Y: top + y, Button: tea.MouseLeft})
	return settle(t, next.(Model), cmd)
}

// onceEntered is m once Enter is pressed and what it asked for has answered.
func onceEntered(t *testing.T, m Model) Model {
	t.Helper()
	m, cmd := pressCmd(t, m, "enter")
	return settle(t, m, cmd)
}

// A tap on a row or a field goes where the keys would, in every popup that has rows,
// however much of it the screen shows; one on anything else changes nothing.
func TestTapsGoWhereTheKeysDo(t *testing.T) {
	for _, p := range narrowPopups() {
		for _, h := range []int{12, 18, phoneH} {
			t.Run(fmt.Sprintf("%s_%d", p.name, h), func(t *testing.T) {
				t.Parallel()
				first := p.open(t, phoneW, h)
				if p.name == "pick up" {
					if first.View().MouseMode != tea.MouseModeNone || stripped(tapPop(t, first, 5, 1)) != stripped(first) {
						t.Error("the commands can't be selected")
					}
					return
				}
				if first.View().MouseMode != tea.MouseModeCellMotion {
					t.Fatal("it doesn't take the mouse")
				}
				lines := popLines(first.popupOpen())
				// The rows the keys reach, by the line each is on.
				reach := map[int]string{}
				for _, by := range p.by {
					m := first
					for range 80 {
						m = m.stepPopup(by)
						for y, l := range popLines(m.popupOpen()) {
							same := func(at string) bool { return !inUse(at) && lineName(at) == lineName(l) }
							if !inUse(l) || lineName(l) == "" {
								continue
							}
							if y >= len(lines) || !same(lines[y]) {
								y = slices.IndexFunc(lines, same) // the rows moved as the one in use gave up its lines
							}
							if y >= 0 {
								reach[y] = lineName(l)
							}
						}
					}
				}
				if p.by != nil && len(reach) == 0 && h > 12 {
					t.Fatal("the keys reach no row")
				}
				for y := 1; y < len(lines)-2; y++ {
					got := tapPop(t, first, 9, y)
					now := popLines(got.popupOpen())
					name, there := reach[y]
					if there {
						if !slices.ContainsFunc(now, func(l string) bool { return inUse(l) && lineName(l) == name }) {
							t.Errorf("a tap on %q:\n%s", lines[y], strings.Join(now, "\n"))
						}
						continue
					}
					if strings.HasPrefix(lines[y], spaces(4)) || inUse(lines[y]) || p.name == "end or leave" {
						continue // a row's own words, below
					}
					if stripped(got) != stripped(first) {
						t.Errorf("a tap on %q acts:\n%s", lines[y], stripped(got))
					}
				}
			})
		}
	}
}

// The last line's keys take a tap: the first, and the way out; not what a machine's end
// or a host's new key asks for, nor the space between them or beside the popup.
func TestTapsOnAPopupsKeys(t *testing.T) {
	for _, p := range narrowPopups() {
		if p.name == "pick up" {
			continue
		}
		t.Run(p.name, func(t *testing.T) {
			m := p.open(t, phoneW, phoneH)
			lines := popLines(m.popupOpen())
			last := len(lines) - 2
			esc := strings.LastIndex(lines[last], " esc ")
			for _, x := range []int{lipgloss.Width(lines[last][:esc]) + 1, lipgloss.Width(lines[last]) - 1} {
				if got := tapPop(t, m, x, last); got.popupOpen() != "" {
					t.Errorf("a tap on cell %d of %q leaves it open", x, lines[last])
				}
			}
			same := func(x, y int, what string) {
				if got := tapPop(t, m, x, y); stripped(got) != stripped(m) {
					t.Errorf("a tap %s acts:\n%s", what, stripped(got))
				}
			}
			same(5, -1, "over it")
			same(5, last+2, "under it")
			same(lipgloss.Width(lines[last][:esc])-2, last, "between the keys")
			if p.name == "destroy" || p.name == "host key" {
				same(2, last, "on its first key")
			}
		})
	}
	m := press(t, boardModel(t, loadFixture(t, "mixed"), phoneW, phoneH), "w")
	last := len(popLines(m.popupOpen())) - 2
	if got := tapPop(t, m, 2, last); stripped(got) != stripped(onceEntered(t, m)) || got.form != nil {
		t.Errorf("a tap on enter:\n%s", stripped(got))
	}
	if off := withMouse(m, model.MouseOff); off.View().MouseMode != tea.MouseModeNone || stripped(tapPop(t, off, 2, last)) != stripped(off) {
		t.Error("mouse: off, and a tap acts")
	}
	wide := resized(t, m, narrowWidth, phoneH)
	if wide.View().MouseMode != tea.MouseModeNone || stripped(tapPop(t, wide, 2, last)) != stripped(wide) {
		t.Error("at 60 columns, and a tap acts")
	}
	m.toasts = []toast{{kind: toastErr, text: "Couldn't do that"}}
	m = resized(t, m, phoneW, 14) // the toast is over the popup's esc
	_, y := cellOf(t, m, "Couldn't do that")
	if next, _ := m.Update(tea.MouseClickMsg{X: phoneW - popEdges, Y: y, Button: tea.MouseLeft}); stripped(next.(Model)) != stripped(m) {
		t.Error("a tap on a toast is for the popup behind it")
	}
}

// A second tap on a list's row chooses it, as Enter does; on a field it does nothing.
func TestSecondTapOnAPopup(t *testing.T) {
	row := func(m Model, text string) int {
		return slices.IndexFunc(popLines(m.popupOpen()), func(l string) bool { return strings.Contains(l, text) })
	}
	m := press(t, boardModel(t, loadFixture(t, "mixed"), phoneW, phoneH), "w")
	m = tapPop(t, m, 9, row(m, "a time"))
	if m.form == nil || m.form.cursor != 4 {
		t.Fatalf("a tap on a time:\n%s", stripped(m))
	}
	if got := tapPop(t, m, 9, row(m, "a time")); stripped(got) != stripped(onceEntered(t, m)) || stripped(got) == stripped(m) {
		t.Errorf("a second tap:\n%s", stripped(got))
	}

	c := press(t, boardModel(t, cardFixture(t), phoneW, phoneH), ":")
	c = tapPop(t, c, 9, row(c, "Drop"))
	if c = tapPop(t, c, 9, row(c, "Drop")); c.command.open || c.form == nil {
		t.Errorf("a second tap on a command:\n%s", stripped(c))
	}

	p, api := hostsPickerAPI(t, phoneW, phoneH)
	p = tapPop(t, p, 9, row(p, "~/projects/curio"))
	if got := tapPop(t, p, 9, row(p, "folder ")); stripped(got) != stripped(p) || len(api.starts) != 0 {
		t.Errorf("a tap on the text in use:\n%s", stripped(got))
	}
	if got := tapPop(t, p, 9, row(p, "~/projects/curio")); stripped(got) != stripped(onceEntered(t, p)) || stripped(got) == stripped(p) {
		t.Errorf("a second tap on a folder:\n%s", stripped(got))
	}

	k := press(t, boardModel(t, cardFixture(t), phoneW, phoneH), "?")
	if got := tapPop(t, k, 9, row(k, "› ")); stripped(got) != stripped(k) {
		t.Errorf("a tap on the key in use:\n%s", stripped(got))
	}
}

// A tap on one of a field's options chooses it, and on ‹ or › the one past those shown.
func TestTapsOnOptions(t *testing.T) {
	at := func(m Model, text string) (x, y int) {
		for y, l := range popLines(m.popupOpen()) {
			if before, _, ok := strings.Cut(l, text); ok {
				return lipgloss.Width(before), y
			}
		}
		t.Fatalf("no %q in\n%s", text, stripped(m))
		return 0, 0
	}
	tap := func(m Model, text string) Model { x, y := at(m, text); return tapPop(t, m, x, y) }

	p := hostsPicker(t, phoneW, phoneH)
	if p = tap(p, "gpu"); p.picker.host != "gpu" || p.picker.at != atHost {
		t.Errorf("gpu: %q", p.picker.host)
	}
	if p = tap(p, "this machine"); p.picker.host != model.HostLocal {
		t.Errorf("this machine: %q", p.picker.host)
	}
	if p = tap(p, "OpenCode"); p.picker.harness != model.HarnessOpenCode || p.picker.at != atHarness {
		t.Errorf("OpenCode: %q", p.picker.harness)
	}
	if p = tap(p, "where"); p.picker.at != atHost || p.picker.host != model.HostLocal || p.picker.harness != model.HarnessOpenCode {
		t.Errorf("its label: %+v", p.picker.at)
	}
	small := hostsPicker(t, minWidth, 18)
	if small = tap(small, " › "); small.picker.host != "box" {
		t.Errorf("›: %q", small.picker.host)
	}
	if small = tap(small, "‹"); small.picker.host != model.HostLocal {
		t.Errorf("‹: %q", small.picker.host)
	}

	n, _ := libraryModel(t, libraryFiles(t), phoneW, phoneH, "n")
	if n = tap(tap(n, "name"), "note"); model.LibraryKinds[n.newItem.kind] != "note" || n.newItem.onName {
		t.Errorf("note: %+v", n.newItem)
	}

	h, _, _ := addModel(t, phoneW, phoneH)
	h = switchBy(t, h, "A")
	if h = tap(h, " › "); chosen(h) != "ssh" {
		t.Errorf("machine ›: %q", chosen(h))
	}
}

// A tap on a box ticks it, whichever row was in use; one on its words goes there.
func TestTapsOnBoxes(t *testing.T) {
	m, _, _ := addModel(t, phoneW, phoneH)
	m = switchBy(t, m, "A")
	lines := popLines(m.popupOpen())
	y := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "hooks ") })
	before, _, _ := strings.Cut(lines[y], "[x]")
	box := lipgloss.Width(before)
	if got := tapPop(t, m, box+9, y); !got.hostForm.hooks || got.hostForm.at.kind != hooksField {
		t.Errorf("its words: %+v", got.hostForm)
	}
	if m = tapPop(t, m, box, y); m.hostForm.hooks || m.hostForm.at.kind != hooksField {
		t.Errorf("its box: %+v", m.hostForm)
	}
	if m = tapPop(t, m, box+9, y); !m.hostForm.hooks {
		t.Error("its words once in use")
	}
}

// End it and Leave it running take a tap, on what they do too.
func TestTapToEndOrLeave(t *testing.T) {
	for text, want := range map[string]model.ProcessChoice{
		"End it": model.ProcessEnd, "resumes it later": model.ProcessEnd,
		"Leave it running": model.ProcessKeep, "ends it later": model.ProcessKeep,
	} {
		m, api := endingModel(t, phoneW, phoneH, "is working")
		m = press(t, m, "D")
		y := slices.IndexFunc(popLines(m.popupOpen()), func(l string) bool { return strings.Contains(l, text) })
		if tapPop(t, m, 10, y); len(api.acts) != 1 || api.acts[0].req.Process != want {
			t.Errorf("%s: %+v", text, api.acts)
		}
	}
	m, api := endingModel(t, phoneW, phoneH, "is working")
	if m = tapPop(t, press(t, m, "D"), 5, 2); m.form == nil || len(api.acts) != 0 {
		t.Error("a tap on what it says answers it")
	}
}

// The wheel goes through a popup's rows and stops at its ends.
func TestWheelInNarrowPopups(t *testing.T) {
	for _, p := range narrowPopups() {
		if p.by == nil {
			continue
		}
		m := p.open(t, phoneW, 18)
		if up := wheel(t, m, 9, 9, tea.MouseWheelUp); p.name != "palette" && stripped(up) != stripped(m) {
			t.Errorf("%s: up from the first row:\n%s", p.name, stripped(up))
		}
		down := wheel(t, m, 9, 9, tea.MouseWheelDown)
		if stripped(down) == stripped(m) {
			t.Errorf("%s: down does nothing", p.name)
		}
		for range 200 {
			down = wheel(t, down, 9, 9, tea.MouseWheelDown)
		}
		if again := wheel(t, down, 9, 9, tea.MouseWheelDown); stripped(again) != stripped(down) {
			t.Errorf("%s: down from its last row", p.name)
		}
	}
	m := press(t, boardModel(t, loadFixture(t, "mixed"), phoneW, phoneH), "X")
	if got := wheel(t, m, 9, 9, tea.MouseWheelDown); ansi.Strip(got.popupOpen()) != ansi.Strip(m.popupOpen()) {
		t.Error("the wheel answers a question")
	}
}
