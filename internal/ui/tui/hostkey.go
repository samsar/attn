package tui

import (
	"cmp"
	"regexp"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// Replacing a host's key that changed (docs/ui.md, Hosts): N in Hosts on a
// host ssh refuses for one, as a palette row does, has attn host key fetch
// the key it has now, and A on an add that failed for one has it from what
// attn host add said. Both keys then show, whole, and you type the host as
// you reach it to trust the new one: attn host key replaces it, or the add
// runs again, naming that key alone.

// replaceKeyRow is the palette's row that replaces the key of the host
// selected.
const replaceKeyRow = "replace_host_key"

// changedMeans is what a changed key can mean, said with it.
const changedMeans = "A rebuilt machine has a new key; so does someone in between. Check the new one against the host's own before you trust it."

// The commands about a host's key, run as pausing a host is (hostacts.go):
// one looks at it, without a terminal to ask in, and one replaces it.
var (
	checkKeyVerb   = hostVerb{command: "key", label: "Check", doing: "checking", done: "checked", of: "'s key"}
	replaceKeyVerb = hostVerb{command: "key", label: "Replace", doing: "replacing", done: "replaced", of: "'s key"}
)

// keyChange is a host key that changed, as attn host key and attn host add
// say it: the keys you trust that the host no longer has, and the one it has
// now, each its type and fingerprint.
type keyChange struct {
	old []string
	now string
}

// fingerprint is the new key's, which is what a command is told to trust.
func (k keyChange) fingerprint() string {
	_, fp, _ := strings.Cut(k.now, " ")
	return fp
}

// bothKeys is the old keys, then the new one, as changedNeedsYou (cmd) says
// them, and replacesIt what it says last, of --replace-host-key.
var bothKeys = regexp.MustCompile(`^(` + aKey + `(?:, ` + aKey + `)*), now (` + aKey + `)[,.]`)

const (
	aKey       = `[A-Z0-9-]+ SHA256:[A-Za-z0-9+/]{43}`
	replacesIt = "; if it is the host's, --replace-host-key "
)

// keyChangeOf reads why, how a command about the host at dest failed, for a
// host key that changed (needs you: dev@vm's host key changed: ED25519
// SHA256:…, now ED25519 SHA256:…. …), and is why less the command's word on
// --replace-host-key, which here is the form's. A why that shows none is as
// it was, and none (false) is returned.
func keyChangeOf(why, dest string) (change keyChange, shown string, ok bool) {
	rest, ok := strings.CutPrefix(why, "needs you: "+dest+"'s host key changed: ")
	both := bothKeys.FindStringSubmatch(rest)
	if !ok || dest == "" || both == nil {
		return keyChange{}, why, false
	}
	shown, _, _ = strings.Cut(why, replacesIt)
	return keyChange{old: strings.Split(both[1], ", "), now: both[2]}, shown, true
}

// keyForm asks whether to trust the key a host has now in the place of the
// one it had: the host as attn names it, or is to, and as you reach it; both
// keys; the add that failed for it, nil for a host the daemon holds; and what
// you typed so far.
type keyForm struct {
	host, dest string
	keyChange
	add   *hostToAdd
	typed field
}

func newKeyForm(host, dest string, change keyChange, add *hostToAdd) *keyForm {
	return &keyForm{host: host, dest: dest, keyChange: change, add: add, typed: newField("", maxDestRunes)}
}

// says reports whether what you typed is the host, as you reach it.
func (f keyForm) says() bool {
	return strings.TrimSpace(f.typed.value()) == config.DestinationHost(f.dest)
}

// keyChanged is the host selected in Hosts whose key changed, which N
// replaces, as the palette's row does; "" where it didn't.
func (m Model) keyChanged() string {
	if r := m.hostRowSelected(); m.onHosts() && r.notHeld() == "" && r.KeyChanged {
		return r.Name
	}
	return ""
}

// checkKey has attn host key fetch the key host has now, for the form that
// asks whether to replace the old one with it; a toast says why where it
// can't.
func (m Model) checkKey(host string) (tea.Model, tea.Cmd) {
	r, ok := m.hostNamed(host)
	if !ok {
		return m, nil
	}
	if why := m.cantChangeHosts("replace a host's key", cmp.Or(m.keys.cap(keys.New), "replacing its key")); why != "" {
		m.addToast(toastErr, why)
		return m, nil
	}
	return m.startAct(hostAct{verb: checkKeyVerb, host: r.Name})
}

// onKeyAct ends run, which looked at a host's key or replaced it, the hosts
// read since taken in. One replaced has the board see whether the host
// connects, which the daemon dials at once; one that changed is asked about.
// A replacement that found nothing to replace says so itself.
func (m Model) onKeyAct(run *actRun) (tea.Model, tea.Cmd) {
	a, said := run.act, run.said.read()
	switch {
	case run.err != nil:
		return m.onKeyRefused(a, cmp.Or(said.why, "attn host key ended: "+cleanErr(run.err)))
	case a.verb == replaceKeyVerb && said.replacedKey() && m.opening == nil:
		return m.begin("Seeing whether "+a.host+" connects", m.readUntil(
			func(read hostsRead) bool { return read.err == nil && !read.named(a.host).KeyChanged },
			func(read hostsRead) tea.Msg { return settledMsg{a.host, false, read} }))
	}
	m.addToast(toastOK, a.host+": "+cmp.Or(said.last, "its key is "+a.verb.done))
	return m, m.requestFetch()
}

// replacedKey reports whether attn host key said last that it replaced a
// key, rather than that there was nothing to replace.
func (h heard) replacedKey() bool { return strings.Contains(h.last, "'s host key replaced in ") }

// onKeyRefused ends a look at a's host's key, or its replacing, that why
// refused: for one that changed, a look asks about it, where you still are on
// that host; anything else is said.
func (m Model) onKeyRefused(a hostAct, why string) (tea.Model, tea.Cmd) {
	r, _ := m.hostNamed(a.host)
	change, why, changed := keyChangeOf(why, r.SSH)
	switch {
	case a.verb == replaceKeyVerb || !changed:
		m.addToast(toastErr, "Couldn't "+strings.ToLower(a.verb.label)+" "+a.what()+": "+why)
	case m.overlaid() || !m.onHosts() || m.hostRowSelected().Name != a.host:
		m.addToast(toastInfo, a.what()+" changed: "+cmp.Or(m.keys.says(keys.New, "on it in Hosts shows both"), "attn host key "+a.host+" shows both"))
	default:
		m.keyForm = newKeyForm(a.host, r.SSH, change, nil)
	}
	return m, m.requestFetch()
}

// onKeyFormKey handles a key in the form: Esc closes it, and Enter, once you
// typed the host, replaces its key, but not on a screen too small to show
// both whole. Every other key edits what you typed.
func (m Model) onKeyFormKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	f := *m.keyForm
	switch msg.String() {
	case keys.Esc:
		m.keyForm = nil
		return m, nil
	case "enter":
		if !f.says() || !m.keyFormFits(f) {
			return m, nil
		}
		return m.replaceKey(f)
	}
	f.typed.key(msg)
	m.keyForm = &f
	return m, nil
}

// onKeyFormPaste pastes into what you typed. It replaces nothing: Enter does.
func (m Model) onKeyFormPaste(text string) (tea.Model, tea.Cmd) {
	f := *m.keyForm
	f.typed.paste(text)
	m.keyForm = &f
	return m, nil
}

// replaceKey does what f asked: the add that failed runs again, or attn host
// key does, naming the new key; a toast says why where neither can now.
func (m Model) replaceKey(f keyForm) (tea.Model, tea.Cmd) {
	m.keyForm = nil
	if why := m.cantChangeHosts("replace a host's key", "replacing it"); why != "" {
		m.addToast(toastErr, why)
		return m, nil
	}
	if f.add != nil {
		h := *f.add
		h.replaceKey = f.fingerprint()
		return m.addAgain(h)
	}
	return m.startAct(hostAct{verb: replaceKeyVerb, host: f.host, key: f.fingerprint()})
}

// closeStaleKeyForm closes the form for a host that has left the hosts, is
// reached elsewhere, or isn't refused for its key now, a toast saying so.
func (m *Model) closeStaleKeyForm() {
	f := m.keyForm
	if f == nil || f.add != nil {
		return
	}
	switch r, ok := m.hostNamed(f.host); {
	case !ok:
		m.addToast(toastErr, "attn holds no "+f.host+" any more")
	case r.SSH != f.dest:
		m.addToast(toastInfo, f.host+" is reached elsewhere now: nothing is replaced")
	case r.KeyChanged:
		return
	case keyAccepted(r.Host):
		m.addToast(toastInfo, "ssh no longer refuses "+f.host+"'s key: nothing is replaced")
	default:
		m.addToast(toastErr, m.cantStartOn(r.Host)+": nothing is replaced")
	}
	m.keyForm = nil
}

// keyAccepted reports whether ssh took h's key when attn last dialed it: it
// got past it, to a login or to attn there. A host merely out of reach says
// nothing of its key.
func keyAccepted(h model.Host) bool {
	return h.NeedsLogin || h.State == model.HostConnected || h.State == model.HostUpgrading || h.State == model.HostRefused
}

// ── Drawing ─────────────────────────────────────────────────────────────

// keyFormFits reports whether the whole form is on the screen, both keys and
// the field with it.
func (m Model) keyFormFits(f keyForm) bool {
	return !m.tooSmall() && lipgloss.Height(m.wholeKeyForm(f)) <= m.h
}

// keyFormBox draws the form, or, where the screen can't hold it whole, that
// it needs a larger one.
func (m Model) keyFormBox(f keyForm) string {
	if m.keyFormFits(f) {
		return m.wholeKeyForm(f)
	}
	w := m.keyFormWidth()
	lines := []string{m.keyFormTitle(f), ""}
	lines = append(lines, wrapped(lipgloss.NewStyle().Foreground(m.pal.text), "Both keys don't fit in this window: make it larger.", w-3)...)
	return m.panel(append(lines, "", m.pal.keyHints("esc", "cancel")), w, m.pal.needs)
}

func (m Model) keyFormWidth() int { return min(maxPickerWidth, m.w-4) }

func (m Model) keyFormTitle(f keyForm) string {
	return lipgloss.NewStyle().Foreground(m.pal.needs).Bold(true).Render("Replace " + f.host + "'s host key")
}

// wholeKeyForm draws the form: both keys, whole and one under the other, so
// they can be read against the host's own, what a change can mean, and the
// field. Enter is offered once the host is typed.
func (m Model) wholeKeyForm(f keyForm) string {
	w := m.keyFormWidth()
	text, subtle, faint := lipgloss.NewStyle().Foreground(m.pal.text), lipgloss.NewStyle().Foreground(m.pal.subtle), lipgloss.NewStyle().Foreground(m.pal.faint)
	lines := []string{m.keyFormTitle(f), ""}
	lines = append(lines, wrapped(subtle, f.dest+"'s host key changed since ssh last saw it.", w-3)...)
	lines = append(lines, "")
	for _, key := range f.old {
		lines = append(lines, keyLines(faint.Render("was  "), key, subtle, w-3)...)
	}
	lines = append(append(lines, keyLines(faint.Render("now  "), f.now, text.Bold(true), w-3)...), "")
	lines = append(append(lines, wrapped(subtle, changedMeans, w-3)...), "")
	lines = append(lines, wrapped(text, "Type "+config.DestinationHost(f.dest)+" to trust the new key:", w-3)...)
	hints := []string{"esc", "cancel"}
	if f.says() {
		hints = append([]string{"enter", "replace it"}, hints...)
	}
	lines = append(lines, f.typed.line(w-3, m.pal.fieldStyle(m.pal.text)), "", m.pal.keyHints(hints...))
	return m.panel(lines, w, m.pal.needs)
}

// keyLines is key, its type and fingerprint, whole after label: on one line
// of w cells, else its type on the first and its fingerprint under it.
func keyLines(label, key string, style lipgloss.Style, w int) []string {
	indent := lipgloss.Width(label)
	parts := []string{key}
	if indent+len(key) > w {
		typ, fp, _ := strings.Cut(key, " ")
		parts = append([]string{typ}, strings.Split(ansi.Hardwrap(fp, w-indent, false), "\n")...)
	}
	for i, part := range parts {
		parts[i] = label + style.Render(part)
		label = strings.Repeat(" ", indent)
	}
	return parts
}

// ── The palette ─────────────────────────────────────────────────────────

// replaceKeyItems is the palette's row that replaces the key of the host
// whose key had changed as the palette opened, as logInItems is a login's.
func (m Model) replaceKeyItems() []paletteItem {
	name := m.command.keyChanged
	if name == "" {
		return nil
	}
	it := newItem(kindAction, replaceKeyRow, "Replace "+name+"'s host key", "", []string{"ssh", "known hosts", "fingerprint", "trust", "changed", "rebuilt", "host"})
	it.detail = "once you have seen both, as attn host key " + name
	switch {
	case !m.onHosts() || m.hostRowSelected().Name != name:
		it.why = "it is no longer selected"
	case m.keyChanged() == name:
	case keyAccepted(m.hostRowSelected().Host):
		it.why = "ssh no longer refuses it"
	default:
		it.why = "it isn't connected, and not for its key"
	}
	return []paletteItem{it}
}
