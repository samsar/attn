package tui

import (
	"context"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/texteditor"
)

// What the library's keys do: e opens an item's file in your editor, in the
// board's own terminal; n asks a new item's kind and name, writes it with its
// title and opens it; X asks, then moves the file aside. The daemon is on the
// board's machine, so the path it gives is one the editor can open.

type (
	// editedMsg: the board has its terminal back from the editor that had it.
	editedMsg struct {
		item   model.LibraryItem
		editor string
		err    error
	}
	itemMadeMsg struct {
		item model.LibraryItem
		err  error
	}
	itemRemovedMsg struct {
		item model.LibraryItem
		to   string
		err  error
	}
)

// itemForm asks for a new item: its kind, an index in model.LibraryKinds, and
// its name, which the keys are on where onName. busy: it is being written; why
// is what is wrong with it, as the daemon says it.
type itemForm struct {
	kind   int
	name   field
	onName bool
	busy   bool
	why    string
}

// kindWords is what each kind is for, in the kinds' order.
var kindWords = [...]string{
	"what holds for every agent, on every task",
	"how one kind of task is done, start to end",
	"what you believe, and why: for you",
}

// libraryItems is the palette's rows for what the library's keys do, while it
// shows.
func (m Model) libraryItems() []paletteItem {
	if !m.library.open || m.open.id != "" {
		return nil
	}
	var items []paletteItem
	if it, ok := m.itemSelected(); ok {
		items = append(items,
			newItem(kindAction, keys.EditItem, "Edit "+quote(it.Title), keys.EditItem, actionSynonyms[keys.EditItem]),
			newItem(kindAction, keys.RemoveItem, "Remove "+quote(it.Title), keys.RemoveItem, actionSynonyms[keys.RemoveItem]))
	}
	return append(items, newItem(kindAction, keys.NewItem, "New in the library", keys.NewItem, actionSynonyms[keys.NewItem]))
}

// ── Your editor ─────────────────────────────────────────────────────────

// editSelected opens the item the keys act on in your editor.
func (m Model) editSelected() (tea.Model, tea.Cmd) {
	it, ok := m.itemSelected()
	if !ok {
		return m, nil
	}
	return m.editItem(it)
}

// editItem hands the board's terminal to your editor on it's file, until it
// ends.
func (m Model) editItem(it model.LibraryItem) (tea.Model, tea.Cmd) {
	if m.opening != nil {
		return m.stillOpening()
	}
	if it.Path == "" {
		m.addToast(toastErr, quote(it.Title)+" "+it.Problem)
		return m, nil
	}
	argv, err := texteditor.Command(m.getenv, it.Path)
	if err != nil {
		m.addToast(toastErr, "Couldn't open your editor: "+cleanErr(err))
		return m, nil
	}
	return m.lend(m.edits(m.ctx, argv), "Editing "+quote(it.Title), false, func(err error) tea.Msg {
		return editedMsg{item: it, editor: argv[0], err: err}
	})
}

// getenv is name in the board's environment.
func (m Model) getenv(name string) string {
	for _, kv := range m.environ() {
		if k, v, _ := strings.Cut(kv, "="); k == name {
			return v
		}
	}
	return ""
}

// onEdited takes the terminal back, and reads what the editor left. One that
// failed says so.
func (m Model) onEdited(msg editedMsg) (tea.Model, tea.Cmd) {
	fetch := m.takeBack(false)
	if msg.err != nil {
		m.addToast(toastErr, "Couldn't edit "+quote(msg.item.Title)+": "+cleanErr(texteditor.Failure(msg.editor, msg.err)))
	}
	read := m.readLibrary()
	return m, tea.Batch(fetch, read)
}

// ── A new one ───────────────────────────────────────────────────────────

// askNewItem asks for a new item, of the kind of the one selected.
func (m Model) askNewItem() (tea.Model, tea.Cmd) {
	f := itemForm{name: newField("", model.MaxLibraryName)}
	if it, ok := m.itemSelected(); ok {
		for i, kind := range model.LibraryKinds {
			if kind == it.Kind {
				f.kind = i
			}
		}
	}
	m.newItem = &f
	return m, nil
}

// onNewItemKey handles a key in the form: tab, ↑ and ↓ go between its two rows,
// ← and → choose the kind, and Enter writes the item once it has a name. What you
// type goes to the name from either row.
func (m Model) onNewItemKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	f := *m.newItem
	k := msg.String()
	switch {
	case k == keys.Esc:
		m.newItem = nil
		return m, nil
	case f.busy:
		return m, nil
	case k == "enter" && model.IsLibraryName(f.name.value()):
		f.busy, f.why = true, ""
		m.newItem = &f
		return m, m.makeItem(model.LibraryKinds[f.kind], f.name.value())
	case k == "enter":
		f.onName = true
	case k == "tab", k == "shift+tab", k == "up", k == "down":
		f.onName = !f.onName
	case !f.onName && (k == "left" || k == "right"):
		n := len(model.LibraryKinds)
		f.kind, f.why = (f.kind+map[string]int{"left": n - 1, "right": 1}[k])%n, ""
	case f.onName || msg.Text != "":
		f.onName = true
		if msg.Text == " " {
			msg.Text = "-"
		}
		if f.name.key(msg) {
			f.why = ""
		}
	}
	m.newItem = &f
	return m, nil
}

// onNewItemPaste pastes into the name, its spaces dashes as typed ones are.
func (m Model) onNewItemPaste(text string) (tea.Model, tea.Cmd) {
	f := *m.newItem
	if !f.busy {
		f.onName, f.why = true, ""
		f.name.paste(strings.Join(strings.Fields(text), "-"))
	}
	m.newItem = &f
	return m, nil
}

// makeItem writes a new item with its title alone.
func (m Model) makeItem(kind, name string) tea.Cmd {
	ctx, api := m.ctx, m.api
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		title := capitalized(strings.NewReplacer("-", " ", "_", " ").Replace(name))
		it, err := api.WriteLibraryItem(ctx, kind, name, "# "+title+"\n\n", "")
		return itemMadeMsg{item: it, err: err}
	}
}

// onItemMade opens the new item in your editor, selected in the whole list, or
// has the form say why there is none. Where you left the form meanwhile, the
// item is only listed.
func (m Model) onItemMade(msg itemMadeMsg) (tea.Model, tea.Cmd) {
	switch {
	case msg.err != nil && m.newItem != nil:
		f := *m.newItem
		f.busy, f.why = false, cleanErr(msg.err)
		m.newItem = &f
		return m, nil
	case msg.err != nil:
		m.addToast(toastErr, "Nothing was added: "+cleanErr(msg.err))
		return m, nil
	case m.newItem == nil:
		return m, m.readLibrary()
	}
	m.newItem = nil
	m.library.read = itemView{}
	m.library.search.clear()
	m.library.wants = itemID(cleanItem(msg.item))
	read := m.readLibrary()
	next, edit := m.editItem(cleanItem(msg.item))
	return next, tea.Batch(read, edit)
}

func (m Model) newItemBox(f itemForm) string {
	k := m.kit(popSmall, 6)
	out := pop{width: popSmall, title: "New in the library", leave: "cancel"}
	out.body = append([]string{k.choice("kind", model.LibraryKinds, f.kind, !f.onName)}, k.field("name", f.name, "its file's name", f.onName, 1)...)
	name := f.name.value()
	rule := "A name is " + model.LibraryNameRule + "."
	switch {
	case f.busy:
		out.note = k.busy("adding it…")
	case f.why != "":
		out.note = k.wrong(f.why)
	case name != "" && !model.IsLibraryName(name):
		out.note = k.wrong(rule)
	case f.onName:
		out.note = k.help(rule)
	default:
		out.note = k.help(capitalized(kindWords[f.kind]) + ".")
	}
	out.noteRows = k.tallest(2, k.wrong(rule))
	for _, words := range kindWords {
		out.noteRows = k.tallest(out.noteRows, k.help(words+"."))
	}
	out.primary = popKey{cap: "enter", label: "add it", off: f.busy || !model.IsLibraryName(name)}
	if !f.onName {
		out.keys = []string{"←→", "change"}
	}
	out.keys = append(out.keys, "tab", "next field")
	return m.popup(out)
}

// ── Removing one ────────────────────────────────────────────────────────

// askRemoveItem asks whether to remove the item the keys act on. One whose name
// doesn't lead to it is yours to remove.
func (m Model) askRemoveItem() (tea.Model, tea.Cmd) {
	it, ok := m.itemSelected()
	switch {
	case !ok:
	case !it.Named():
		m.addToast(toastErr, quote(it.Title)+" "+it.Problem+": remove it by hand, in "+m.homely(filepath.Join(m.library.lib.Dir, model.LibraryFolder(it.Kind))))
	default:
		m.removing = &it
	}
	return m, nil
}

func (m Model) onRemovingKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "y", "enter":
		if m.tooSmall() {
			return m, nil
		}
		it := *m.removing
		m.removing = nil
		return m, m.removeItem(it)
	case "n", "q", keys.Esc:
		m.removing = nil
	}
	return m, nil
}

// removeItem removes it, unless its file has changed since you saw it.
func (m Model) removeItem(it model.LibraryItem) tea.Cmd {
	ctx, api := m.ctx, m.api
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		r, err := api.RemoveLibraryItem(ctx, it.Kind, it.Name, it.Version)
		return itemRemovedMsg{item: it, to: r.Path, err: err}
	}
}

// onItemRemoved says where the file is now, or why it is where it was.
func (m Model) onItemRemoved(msg itemRemovedMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.addToast(toastErr, "Couldn't remove "+quote(msg.item.Title)+": "+cleanErr(msg.err))
		return m, m.readLibrary()
	}
	if itemID(m.library.read.item) == itemID(msg.item) {
		m.library.read = itemView{}
	}
	m.addToast(toastOK, quote(msg.item.Title)+" removed: its file is in "+m.homely(filepath.Dir(msg.to)))
	return m, m.readLibrary()
}

func (m Model) removeItemBox(it model.LibraryItem) string {
	k := m.kit(popSmall, 0)
	return m.popup(pop{width: popSmall, title: "Remove " + quote(it.Title) + "?", leave: "keep it",
		body:    k.para("The " + it.Kind + "'s file moves to " + m.homely(filepath.Join(m.library.lib.Dir, ".removed")) + ", where it stays until you delete it."),
		primary: popKey{cap: "enter", label: "remove it"}})
}
