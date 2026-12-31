package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// Starting an agent from the board (docs/ui.md): N opens a picker over the
// folders your agents ran in, most recent first. Words narrow the list; a
// path (from / or ~) becomes its own first row, a folder made as the agent
// starts where nothing is there. Enter starts Claude in the
// selected folder in attn's tmux, through the same daemon request as attn
// new, then shows it as Enter does, one at a time with Enter, o, b and s.
// Where the daemon holds hosts, or one of them may have more than one harness,
// each is a field too: tab goes between them and ←/→ change the one in use, the
// folders those agents ran in on that host, ~ its home. The picker opens on the
// host and harness you last started from it, this Mac and config.yaml's default
// before that; a harness the host lacks is named, and Enter says how it gets
// there. One there without attn's hooks has them put in as its agent starts,
// which the picker says before you press Enter. N in Hosts opens the picker
// on the host selected, or says why no agent can start there now. Where the
// harness isn't signed in there, Enter signs it in first, in the board's own
// terminal (signin.go); so does N where none there is.

const (
	// maxPickerRows is the most folders listed at once (fewer on a short
	// screen); the list keeps its height as you type so the box doesn't move.
	maxPickerRows = 8
	// maxPathRunes caps the field: a path, or a few words.
	maxPathRunes = 1024
	// lookTimeout bounds the stat of the picked folder, which takes no context
	// and can hang forever on a dead network mount.
	lookTimeout = 2 * time.Second
)

// folder is a folder the picker offers: one an agent ran in, or the one you
// typed.
type folder struct {
	// path is absolute and clean.
	path string
	// at is when an agent last worked there, the newest of its agents';
	// onBoard says one of them is on the board.
	at      time.Time
	onBoard bool
	typed   bool
}

// pickField is one of the picker's fields.
type pickField int

const (
	atFolder pickField = iota
	atHost
	atHarness
)

type folderPicker struct {
	text field
	// at is the field ←/→ act on; what you type goes to the text whichever it is,
	// and ↑/↓ move in its folders.
	at pickField
	// harness is the id of the harness the agent starts on, harnesses those of
	// host (startHarnesses), in the daemon's order.
	harness   string
	harnesses []string
	// host is where the agent starts, hosts every host it may (this Mac
	// first), and home that host's home, "" where unknown. archived is the
	// agents off the board, read for their folders.
	host     string
	hosts    []model.Host
	home     string
	archived []model.Agent
	// recent is the folders agents ran in on host, most recent first, one each;
	// rows is what the list offers for the text, row the selected one, start
	// the first shown.
	recent     []folder
	rows       []folder
	row, start int
	// note says why the last Enter started nothing; looking: the picked folder
	// is being checked and only Esc acts meanwhile; look is that check's number
	// (Model.looks), which its answer carries. signing: the harness is being
	// signed in on host, and only Esc acts meanwhile too.
	note    string
	looking bool
	look    int
	signing bool
}

// newFolderPicker is the picker on this Mac, whose home is home, over the
// board's folders, with hosts to switch to (this Mac's first), nothing
// typed.
func newFolderPicker(board model.Board, hosts []model.Host, home string) *folderPicker {
	p := &folderPicker{text: newField("", maxPathRunes), host: model.HostLocal, hosts: hosts, home: home}
	p.recent = recentFolders(board, nil, p.host)
	p.narrow()
	return p
}

// stops are the picker's fields with something to choose, in the order tab goes
// through them.
func (p folderPicker) stops() []pickField {
	var out []pickField
	if len(p.hosts) > 1 {
		out = append(out, atHost)
	}
	if len(p.harnesses) > 1 {
		out = append(out, atHarness)
	}
	return append(out, atFolder)
}

// step moves d fields on, wrapping around.
func (p *folderPicker) step(d int) {
	stops := p.stops()
	p.at = stops[(max(slices.Index(stops, p.at), 0)+d+len(stops))%len(stops)]
}

// switchHarness moves the picker d harnesses on, wrapping around.
func (p *folderPicker) switchHarness(d int) {
	i, n := slices.Index(p.harnesses, p.harness), len(p.harnesses)
	p.harness, p.note = p.harnesses[(i+d+n)%n], ""
}

// switchHost moves the picker d hosts on, wrapping around, as atHost does;
// homeDir is this Mac's home.
func (p *folderPicker) switchHost(d int, board model.Board, homeDir string) {
	i, n := slices.IndexFunc(p.hosts, func(h model.Host) bool { return h.Name == p.host }), len(p.hosts)
	p.pickHost(p.hosts[(i+d+n)%n].Name, board, homeDir)
}

// pickHost moves the picker to host, one of its hosts (this Mac where it
// isn't), with that host's folders from board and the archived agents it
// has, nothing typed changed; homeDir is this Mac's home.
func (p *folderPicker) pickHost(host string, board model.Board, homeDir string) {
	next := p.hosts[max(slices.IndexFunc(p.hosts, func(h model.Host) bool { return h.Name == host }), 0)]
	p.host, p.home = next.Name, next.Home
	if next.Name == model.HostLocal {
		p.home = homeDir
	}
	p.recent = recentFolders(board, p.archived, p.host)
	p.narrow()
}

// recentFolders are the folders agents ran in on host, on the board and
// archived, most recent first, one each. A board agent was last at work when
// it entered its state or its hooks last reported; an archived one when it
// left the board.
func recentFolders(board model.Board, archived []model.Agent, host string) []folder {
	newest := map[string]folder{}
	add := func(a model.Agent, at time.Time, onBoard bool) {
		dir := a.Cwd
		if !filepath.IsAbs(dir) || cmp.Or(a.Host, model.HostLocal) != host {
			return
		}
		dir = filepath.Clean(dir)
		f := newest[dir]
		if at.After(f.at) {
			f.at = at
		}
		f.path, f.onBoard = dir, f.onBoard || onBoard
		newest[dir] = f
	}
	for _, c := range board.Columns {
		for _, a := range c.Rows {
			add(a, latest(a.Since, a.HeardAt, a.CreatedAt), true)
		}
	}
	for _, a := range archived {
		if a.Left != nil {
			add(a, a.Left.At, false)
		}
	}
	out := make([]folder, 0, len(newest))
	for _, f := range newest {
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b folder) int {
		if c := b.at.Compare(a.at); c != 0 {
			return c
		}
		return strings.Compare(a.path, b.path)
	})
	return out
}

func latest(times ...time.Time) time.Time {
	var out time.Time
	for _, t := range times {
		if t.After(out) {
			out = t
		}
	}
	return out
}

// narrow sets the rows for what is typed: a path (from / or ~, the host's
// home) first, then the folders under it; otherwise the folders whose shown
// path contains every word, case-insensitively; with nothing typed, all of
// them. The first row is selected.
func (p *folderPicker) narrow() {
	home := p.home
	p.row, p.start, p.note = 0, 0, ""
	text := strings.TrimSpace(p.text.value())
	// A new slice: a copy of the picker shares the old one.
	var rows []folder
	if dir, ok := expandPath(text, home); ok {
		typed := folder{path: dir, typed: true}
		if i := slices.IndexFunc(p.recent, func(f folder) bool { return f.path == dir }); i >= 0 {
			typed = p.recent[i]
		}
		rows = append(rows, typed)
		for _, f := range p.recent {
			if f.path != dir && strings.HasPrefix(f.path, strings.TrimSuffix(dir, "/")+"/") {
				rows = append(rows, f)
			}
		}
		p.rows = rows
		return
	}
	words := strings.Fields(strings.ToLower(text))
	for _, f := range p.recent {
		shown := strings.ToLower(textutil.Tilde(f.path, home))
		if !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(shown, w) }) {
			rows = append(rows, f)
		}
	}
	p.rows = rows
}

// expandPath is text as a cleaned absolute folder path, when it starts with
// / or with ~ (home) alone or before a /.
func expandPath(text, home string) (string, bool) {
	switch {
	case strings.HasPrefix(text, "/"):
		return filepath.Clean(text), true
	case home != "" && (text == "~" || strings.HasPrefix(text, "~/")):
		return filepath.Join(home, text[1:]), true
	}
	return "", false
}

// named reports whether dir is the path typed, rather than a folder listed
// for it: one that isn't there is then made, where a listed one that is gone
// is only said to be.
func (p *folderPicker) named(dir string) bool {
	typed, ok := expandPath(strings.TrimSpace(p.text.value()), p.home)
	return ok && typed == dir
}

// move moves the selection d rows, wrapping around, scrolling the list to
// show it in rows lines.
func (p *folderPicker) move(d, rows int) {
	if len(p.rows) == 0 {
		return
	}
	p.row = (p.row + d + len(p.rows)) % len(p.rows)
	p.track(rows)
}

// track scrolls the list to show the selected row in rows lines.
func (p *folderPicker) track(rows int) {
	switch {
	case p.row < p.start:
		p.start = p.row
	case p.row >= p.start+rows:
		p.start = p.row - rows + 1
	}
}

// pickerFoldersMsg carries the archived agents, read for their folders.
type pickerFoldersMsg struct {
	agents []model.Agent
	err    error
}

// lookedMsg is the result of check number look at dir, the picked folder:
// err says why no agent can start there.
type lookedMsg struct {
	look int
	dir  string
	err  error
}

// startedMsg is the result of starting an agent on host in dir: what the
// daemon started (res), or why not (err).
type startedMsg struct {
	host, dir string
	res       model.RunResult
	err       error
}

// onNew opens the folder picker over the screen with the board's folders and
// reads the archived agents' folders: on this Mac, or, in Hosts (at any
// level), on the host selected, as tab would pick it, once a harness is signed
// in there where none is; on one that needs a login of ssh, or whose key
// changed, it does that instead; a host no agent can start on now opens nothing, a
// toast saying why. While an Enter, b or s is in flight it opens nothing and
// says so, since the new agent opens one at a time with them.
func (m Model) onNew() (tea.Model, tea.Cmd) {
	if m.opening != nil {
		return m.stillOpening()
	}
	if !m.onHosts() {
		return m.newAgentOn(m.lastHost())
	}
	r := m.hostRowSelected()
	if l, needs := m.hostToLogIn(); needs {
		return m.logInTo(l)
	}
	if host := m.keyChanged(); host != "" {
		return m.checkKey(host)
	}
	if why := cmp.Or(r.notHeld(), m.cantStartOn(r.Host)); why != "" {
		m.addToast(toastErr, "No agent can start on "+r.Name+": "+why)
		return m, nil
	}
	harness := m.toSignIn(r.Host)
	if harness == "" {
		return m.newAgentOn(r.Name)
	}
	next, cmd, why := m.signInFirst(signIn{host: r.Name, harness: harness, then: signInToPick, level: m.hostView.level})
	if why != "" {
		next.addToast(toastErr, why)
	}
	return next, cmd
}

// Start is where an agent started from the board's picker, and on which
// harness: this Mac, and the daemon's default, where "". The next picker opens
// on them.
type Start struct{ Host, Harness string }

// startKeptMsg is how keeping the last start went.
type startKeptMsg struct{ err error }

// lastHost is the host an agent last started on from the picker, or this Mac
// where none can start there now.
func (m Model) lastHost() string {
	r, ok := m.hostNamed(m.started.Host)
	if m.started.Host == "" || !ok || m.cantStartOn(r.Host) != "" {
		return model.HostLocal
	}
	return m.started.Host
}

// firstHarness is the harness the picker opens on, of ids on host: the one an
// agent last started on where host has it, else the default.
func (m Model) firstHarness(host string, ids []string) string {
	if there, _ := m.harnessThere(host, m.started.Harness); slices.Contains(ids, m.started.Harness) && !there.Missing {
		return m.started.Harness
	}
	return m.defaultHarness(host, ids)
}

// keepStart keeps that an agent starts on host and harness. The default
// harness is kept as none, so that a default you change later is taken.
func (m *Model) keepStart(host, harness string) tea.Cmd {
	now := Start{Host: host, Harness: harness}
	if host == model.HostLocal {
		now.Host = ""
	}
	if harness == m.defaultHarness(host, m.startHarnesses(host)) {
		now.Harness = ""
	}
	if now == m.started {
		return nil
	}
	m.started = now
	if m.keepsStart == nil {
		return nil
	}
	keeps := m.keepsStart
	return func() tea.Msg { return startKeptMsg{keeps(now)} }
}

// startPicked starts an agent as p has it, in dir.
func (m Model) startPicked(p folderPicker, dir string, create bool) (tea.Model, tea.Cmd) {
	started := m
	started.picker = nil
	keep := started.keepStart(p.host, p.harness)
	words := "Starting an agent in " + textutil.Tilde(dir, p.home)
	if p.host != model.HostLocal {
		words += " on " + p.host
	}
	next, cmd := started.begin(words, m.startCmd(p.host, p.harness, dir, create))
	return next, tea.Batch(cmd, keep)
}

// newAgentOn opens the folder picker on host, on the harness last started, or
// the default.
func (m Model) newAgentOn(host string) (tea.Model, tea.Cmd) {
	m.picker = newFolderPicker(m.board, m.startHosts(), m.homeDir)
	if host != model.HostLocal {
		m.picker.pickHost(host, m.board, m.homeDir)
	}
	m.picker.harnesses = m.startHarnesses(m.picker.host)
	m.picker.harness = m.firstHarness(m.picker.host, m.picker.harnesses)
	ctx, api := m.ctx, m.api
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		list, err := api.Archived(ctx, "")
		return pickerFoldersMsg{agents: list.Agents, err: err}
	}
}

// startHarnesses are the ids of the harnesses the picker offers on host, those
// attn only watches (model.HarnessFacts.Watched) not among them: this Mac's from
// the daemon's status, those installed, a host's from its node's handshake, one it lacks among
// them (harnessThere); Claude alone where neither says.
func (m Model) startHarnesses(host string) []string {
	var ids []string
	if host == model.HostLocal {
		for _, h := range m.status.Harnesses {
			if !h.Missing && !model.HarnessFactsOf(h.ID).Watched {
				ids = append(ids, h.ID)
			}
		}
	} else if r, ok := m.hostNamed(host); ok {
		for _, h := range r.Harnesses {
			if model.HarnessFactsOf(h.ID).OnHosts() {
				ids = append(ids, h.ID)
			}
		}
	}
	if len(ids) == 0 {
		return []string{model.HarnessClaude}
	}
	return ids
}

// harnessThere is harness id on host as its node says; false on this Mac,
// whose harnesses the daemon's status says, or where the node hasn't.
func (m Model) harnessThere(host, id string) (model.HostHarness, bool) {
	r, ok := m.hostNamed(host)
	if !ok || host == model.HostLocal {
		return model.HostHarness{}, false
	}
	return r.Harness(id)
}

// hooksWaiting is what you do before harness id on host runs attn's hooks,
// which are in it; "" where it waits for nothing.
func (m Model) hooksWaiting(host, id string) string {
	if host != model.HostLocal {
		there, _ := m.harnessThere(host, id)
		return there.HooksWaiting
	}
	i := slices.IndexFunc(m.status.Harnesses, func(hs model.HarnessStatus) bool { return hs.ID == id })
	if i < 0 {
		return ""
	}
	return clean(m.status.Harnesses[i].Hooks.Waiting)
}

// defaultHarness is the daemon's default harness where ids has it and host
// does, else the first of ids that is there, or the first.
func (m Model) defaultHarness(host string, ids []string) string {
	there := slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
		hh, _ := m.harnessThere(host, id)
		return hh.Missing
	})
	if len(there) == 0 {
		return ids[0]
	}
	for _, h := range m.status.Harnesses {
		if h.Default && slices.Contains(there, h.ID) {
			return h.ID
		}
	}
	return there[0]
}

// startHosts is where N may start an agent: this Mac, then each host the
// daemon holds, by name.
func (m Model) startHosts() []model.Host {
	hosts := []model.Host{{Name: model.HostLocal, Kind: model.HostKindLocal}}
	for _, h := range m.hosts {
		if h.Kind != model.HostKindLocal {
			hosts = append(hosts, h)
		}
	}
	return hosts
}

// onPickerFolders adds the archived agents' folders to the picker, keeping
// the selection. Without them, only the board's are offered.
func (m Model) onPickerFolders(msg pickerFoldersMsg) (tea.Model, tea.Cmd) {
	if m.picker == nil || msg.err != nil {
		return m, nil
	}
	p := *m.picker
	var selected string
	if p.row < len(p.rows) {
		selected = p.rows[p.row].path
	}
	agents := make([]model.Agent, len(msg.agents))
	for i, a := range msg.agents {
		agents[i] = cleanAgent(a)
	}
	p.archived = agents
	p.recent = recentFolders(m.board, agents, p.host)
	p.narrow()
	if i := slices.IndexFunc(p.rows, func(f folder) bool { return f.path == selected }); i >= 0 {
		p.row = i
		p.track(m.pickerRows())
	}
	m.picker = &p
	return m, nil
}

// onPickerKey handles a key in the picker: Esc closes it; Enter starts an
// agent in the selected folder once it is checked; ↑/↓ (and ctrl+p/ctrl+n)
// move; every other key edits the text. While a folder is being checked, or
// the harness signed in, only Esc acts.
func (m Model) onPickerKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	p := *m.picker
	turn := map[string]int{"left": -1, "right": 1}
	switch k := msg.String(); {
	case k == keys.Esc:
		m.picker = nil
		return m, nil
	case p.looking, p.signing:
		return m, nil
	case k == "enter":
		return m.pickFolder(p)
	case k == "tab":
		p.step(1)
	case k == "shift+tab":
		p.step(-1)
	case p.at == atHost && turn[k] != 0:
		p.switchHost(turn[k], m.board, m.homeDir)
		p.harnesses = m.startHarnesses(p.host)
		if there, _ := m.harnessThere(p.host, p.harness); there.Missing || !slices.Contains(p.harnesses, p.harness) {
			p.harness = m.defaultHarness(p.host, p.harnesses)
		}
	case p.at == atHarness && turn[k] != 0:
		p.switchHarness(turn[k])
	case k == "up", k == "ctrl+p":
		p.move(-1, m.pickerRows())
	case k == "down", k == "ctrl+n":
		p.move(1, m.pickerRows())
	default:
		if p.text.key(msg) {
			p.at = atFolder
			p.narrow()
		}
	}
	m.picker = &p
	return m, nil
}

// onPickerPaste pastes into the text, on one line.
func (m Model) onPickerPaste(text string) (tea.Model, tea.Cmd) {
	p := *m.picker
	if !p.looking && !p.signing && p.text.paste(text) {
		p.at = atFolder
		p.narrow()
	}
	m.picker = &p
	return m, nil
}

// pickFolder checks the selected folder (a stat, off the Update loop) before
// an agent starts there; a host's folder is its node's to check, as it
// starts, once the harness is there and signed in. With none selected, the
// picker says what it takes.
func (m Model) pickFolder(p folderPicker) (tea.Model, tea.Cmd) {
	r, _ := m.hostNamed(p.host)
	there, _ := m.harnessThere(p.host, p.harness)
	switch typed := strings.TrimSpace(p.text.value()); {
	case p.row < len(p.rows) && there.Missing:
		p.note = there.MissingWords(p.host)
		m.picker = &p
		return m, nil
	case p.row < len(p.rows) && there.NoModel() && r.State == model.HostConnected:
		return m.signInThenStart(p)
	case p.row < len(p.rows) && p.host != model.HostLocal:
		dir := p.rows[p.row].path
		return m.startPicked(p, dir, p.named(dir))
	case p.row < len(p.rows):
	case strings.HasPrefix(typed, "~") && p.home == "":
		p.note = "attn doesn't know " + p.host + "'s home yet: type the whole path"
		m.picker = &p
		return m, nil
	case strings.HasPrefix(typed, "~") && p.host == model.HostLocal:
		p.note = "~ stands for your home alone: type ~/… or the whole path"
		m.picker = &p
		return m, nil
	case strings.HasPrefix(typed, "~"):
		p.note = "~ stands for " + p.host + "'s home alone: type ~/… or the whole path"
		m.picker = &p
		return m, nil
	default:
		p.note = "Type a folder's path, from / or ~, or words that narrow the folders above"
		m.picker = &p
		return m, nil
	}
	m.looks++
	dir, stat, look := p.rows[p.row].path, m.stat, m.looks
	p.looking, p.look, p.note = true, look, ""
	m.picker = &p
	return m, func() tea.Msg { return lookedMsg{look: look, dir: dir, err: lookAt(stat, dir)} }
}

// signInThenStart signs p's harness in on its host before an agent starts
// there (onSignInRead), the picker kept as it is; where that can't be, or no
// agent could start there all the same, the picker says why.
func (m Model) signInThenStart(p folderPicker) (tea.Model, tea.Cmd) {
	r, _ := m.hostNamed(p.host)
	next, cmd, why := m, tea.Cmd(nil), cantStart(r.Host, p.harness)
	if why != "" {
		why = "No agent can start on " + p.host + ": " + why
	} else {
		next, cmd, why = m.signInFirst(signIn{host: p.host, harness: p.harness, then: signInToStart})
	}
	p.note, p.signing = why, why == ""
	next.picker = &p
	return next, cmd
}

// errNoFolder says nothing is where a folder was looked for.
var errNoFolder = errors.New("there is no folder there")

// lookAt says why dir can't hold a new agent: gone (errNoFolder), not a folder, or
// unreadable, by stat (os.Stat outside tests), within lookTimeout.
func lookAt(stat func(string) (fs.FileInfo, error), dir string) error {
	looked := make(chan error, 1) // buffered, so a stat that ends unheard ends
	go func() {
		info, err := stat(dir)
		if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
			err = pathErr.Err // the path is the picker's to say
		}
		switch {
		case errors.Is(err, fs.ErrNotExist):
			looked <- errNoFolder
		case err != nil:
			looked <- fmt.Errorf("attn can't look at it: %w", err)
		case !info.IsDir():
			looked <- errors.New("it isn't a folder")
		default:
			looked <- nil
		}
	}()
	select {
	case err := <-looked:
		return err
	case <-time.After(lookTimeout):
		return fmt.Errorf("it didn't answer in %s", lookTimeout)
	}
}

// onLooked starts an agent in the picked folder once it checks out, or, the
// path typed naming none, in one the daemon makes: the
// picker closes and the start is under way, toasting after a moment. A bad
// folder keeps the picker open, saying why. An answer for a closed picker
// (Esc during a hung stat) is dropped; the open picker waits on its own check.
func (m Model) onLooked(msg lookedMsg) (tea.Model, tea.Cmd) {
	if m.picker == nil || !m.picker.looking || msg.look != m.picker.look {
		return m, nil
	}
	p := *m.picker
	p.looking = false
	create := errors.Is(msg.err, errNoFolder) && p.named(msg.dir)
	if msg.err != nil && !create {
		p.note = textutil.Tilde(msg.dir, m.homeDir) + ": " + cleanErr(msg.err)
		m.picker = &p
		return m, nil
	}
	return m.startPicked(p, msg.dir, create)
}

// startCmd has the daemon start harness (the daemon's default where "") on
// host in dir, made first where it isn't there if create says so, as attn
// new does: on this Mac with the board's environment, on a host in its own,
// attn's hooks first put in the harness there where they aren't. The client
// bounds the request, since the daemon waits for the harness to show the run.
func (m Model) startCmd(host, harness, dir string, create bool) tea.Cmd {
	ctx, api, req := m.ctx, m.api, model.RunRequest{Dir: dir, Harness: harness, Create: create}
	if host == model.HostLocal {
		req.Env = m.environ()
	} else {
		there, known := m.harnessThere(host, harness)
		req.Host, req.Hooks = host, known && there.LacksHooks()
	}
	return func() tea.Msg {
		res, err := api.StartRun(ctx, req, client.NewIdempotencyKey())
		return startedMsg{host: host, dir: dir, res: res, err: err}
	}
}

// startedID is the id that opens what res started: its agent's, or its run's
// until Claude lists it.
func startedID(res model.RunResult) string {
	if res.Agent != nil {
		return res.Agent.ID
	}
	return res.Run.ID
}

// onStarted shows the new agent in the board's own terminal, as Enter does
// (showHere), by agent id or run id until Claude lists it. Where the board
// shows nothing in place (a pane of attn's tmux), it says how to open it; if
// the daemon started nothing, it says why in its words.
func (m Model) onStarted(msg startedMsg) (tea.Model, tea.Cmd) {
	m.endOpening()
	where := textutil.Tilde(msg.dir, m.homeDir)
	if msg.host != model.HostLocal {
		where = msg.dir + " on " + msg.host
	}
	a := model.Agent{ID: startedID(msg.res), Title: filepath.Base(msg.dir)}
	if msg.res.Agent != nil {
		a = cleanAgent(*msg.res.Agent)
	}
	switch {
	case msg.err != nil:
		m.addToast(toastErr, "No agent started in "+where+": "+startRefused(msg.err))
	case m.here.InPlace():
		return m.showHere(a, a.ID, false)
	default:
		m.addToast(toastInfo, "Started an agent in "+where+": attn attach "+a.ID+" opens it in a terminal")
	}
	return m, nil
}

// startRefused says why the daemon started no agent: its own words for a
// refusal (no tmux, Claude exiting, a folder it rejects), or the error.
func startRefused(err error) string {
	if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.Problem.Detail != "" {
		return clean(apiErr.Problem.Detail)
	}
	return cleanErr(err)
}

// pickerRows is how many folders the list shows, whatever the picker's fields:
// what a screen this tall leaves beside them and a note of two lines.
func (m Model) pickerRows() int {
	return max(min(maxPickerRows, m.h-16), 1)
}

// ── Drawing ─────────────────────────────────────────────────────────────

// pickerBox draws the picker: where the agent starts and on which harness,
// where there is a choice, the text, the folders, and a note. The harness has
// its row on every host once one of them has a choice of it.
func (m Model) pickerBox(p folderPicker) string {
	k := m.kit(popMid, 9)
	out := pop{width: popMid, title: "New agent", leave: "cancel", note: m.pickerNote(k, p), noteRows: m.pickerNoteRows(k, p)}
	if len(p.hosts) > 1 {
		names, at := m.whereOptions(p)
		out.body = append(out.body, k.choice("where", names, at, p.at == atHost))
	}
	if slices.ContainsFunc(p.hosts, func(h model.Host) bool { return len(m.startHarnesses(h.Name)) > 1 }) {
		names, at := agentOptions(p)
		out.body = append(out.body, k.choice("agent", names, at, p.at == atHarness))
	}
	if len(out.body) > 0 {
		out.body = append(out.body, "")
	} else {
		out.meta = model.HarnessWord(p.harness)
	}
	out.body = append(out.body, k.field("folder", p.text, "a path, or words to narrow the list", p.at == atFolder, 1)...)
	out.body = append(append(out.body, ""), m.folderLines(k, p)...)
	there, _ := m.harnessThere(p.host, p.harness)
	out.primary = popKey{cap: "enter", label: "start", off: len(p.rows) == 0 || p.looking || p.signing || there.Missing}
	out.keys = []string{"↑↓", "folder"}
	if p.at != atFolder {
		out.keys = []string{"←→", "change"}
	}
	if len(p.stops()) > 1 {
		out.keys = append(out.keys, "tab", "next field")
	}
	return m.popup(out)
}

// whereOptions are the machines p offers, in words, and the one it is on.
func (m Model) whereOptions(p folderPicker) (names []string, chosen int) {
	names = make([]string, len(p.hosts))
	for i, h := range p.hosts {
		names[i] = m.hostWords(h.Name)
	}
	return names, max(slices.IndexFunc(p.hosts, func(h model.Host) bool { return h.Name == p.host }), 0)
}

// agentOptions are the harnesses p offers there, in words, and the one it is on.
func agentOptions(p folderPicker) (names []string, chosen int) {
	names = make([]string, len(p.harnesses))
	for i, id := range p.harnesses {
		names[i] = model.HarnessWord(id)
	}
	return names, max(slices.Index(p.harnesses, p.harness), 0)
}

// pickerNote is what the picker says under its folders: what it is doing, why
// the last Enter started nothing, or what to know of the start it would make.
func (m Model) pickerNote(k kit, p folderPicker) []string {
	switch {
	case p.looking:
		return k.busy("Looking at the folder…")
	case p.signing:
		return k.busy(signIn{host: p.host, harness: p.harness}.doing() + "…")
	case p.note != "":
		return k.wrong(p.note)
	}
	if know := m.startNote(k, p.host, p.harness); know != nil {
		return know
	}
	typed := p.row < len(p.rows) && p.rows[p.row].typed
	starts := "Starts " + model.HarnessWord(p.harness) + " on " + m.hostWords(p.host)
	switch {
	case len(p.stops()) > 1 && typed:
		return k.help(starts + ", in the folder typed, made if it isn't there.")
	case len(p.stops()) > 1 && len(p.rows) == 0:
		return k.help(starts + ", in the folder you type.")
	case len(p.stops()) > 1:
		return k.help(starts + ".")
	case typed:
		return k.help("A folder that isn't there yet is made.")
	}
	return nil
}

// startNote is all there is to know before harness starts on host, nil for
// nothing.
func (m Model) startNote(k kit, host, harness string) []string {
	name := model.HarnessWord(harness)
	there, known := m.harnessThere(host, harness)
	if there.Missing {
		return k.wrong(there.MissingWords(host))
	}
	var out []string
	if known && there.LacksHooks() {
		out = append(out, k.help("Puts attn's "+model.HarnessFactsOf(harness).HooksWord()+" in "+name+" on "+host+", which attn host remove takes out.")...)
	}
	if waiting := m.hooksWaiting(host, harness); waiting != "" {
		out = append(out, k.warn(model.HooksWaitingWords(harness, waiting))...)
	}
	if r, ok := m.replacing(host, harness); ok {
		out = append(out, k.warn(name+" "+r.To+" replaces its running server, "+r.From+", for every session.")...)
	}
	return out
}

// pickerNoteRows is the rows the note takes on whichever host and harness has
// the most to say, two at least for why a folder won't do.
func (m Model) pickerNoteRows(k kit, p folderPicker) int {
	n := 2
	for _, h := range p.hosts {
		for _, id := range m.startHarnesses(h.Name) {
			n = k.tallest(n, m.startNote(k, h.Name, id))
		}
	}
	return n
}

// replacing says whether a start of harness on host replaces its running
// server, as the daemon's status says of this Mac's, or a host's node of its.
func (m Model) replacing(host, harness string) (model.ServerReplaced, bool) {
	if host != model.HostLocal {
		there, _ := m.harnessThere(host, harness)
		return there.Replacing()
	}
	for _, h := range m.status.Harnesses {
		if h.ID == harness {
			return h.Replacing()
		}
	}
	return model.ServerReplaced{}, false
}

// hostWords names host as the picker does: this Mac, or the host's name.
func (Model) hostWords(host string) string {
	if host == model.HostLocal {
		return "this machine"
	}
	return host
}

// folderLines are the picker's listed folders: each as you'd type it, home as
// ~, cut from the start, and at the right whether an agent there is on the
// board or when one last was; then how many are out of sight, or why none are
// listed. They are as many lines whatever is listed.
func (m Model) folderLines(k kit, p folderPicker) []string {
	rows := m.pickerRows()
	out := make([]string, 0, rows+1)
	for i := p.start; i < min(p.start+rows, len(p.rows)); i++ {
		note := m.folderNote(p.rows[i])
		path := cutStart(textutil.Tilde(p.rows[i].path, p.home), max(k.w-4-lipgloss.Width(note), 8))
		out = append(out, k.row(popRow{label: path, right: k.subtle(note)}, i == p.row))
	}
	if len(p.rows) == 0 {
		why := "No folders yet. Type a path, from / or ~."
		if !p.text.empty() {
			why = "No folder an agent ran in matches. A path begins with / or ~."
		}
		out = append(out, "  "+k.subtle(ansi.Truncate(why, k.w-2, "…")))
	}
	out = padded(out, rows)
	var more []string
	if p.start > 0 {
		more = append(more, fmt.Sprintf("▲ %d more", p.start))
	}
	if below := len(p.rows) - p.start - rows; below > 0 {
		more = append(more, fmt.Sprintf("▼ %d more", below))
	}
	return append(out, "  "+k.faint(strings.Join(more, " · ")))
}

// folderNote is the faint note at the right of f: typed, on the board, or how
// long ago an agent left it.
func (m Model) folderNote(f folder) string {
	switch {
	case f.typed:
		return "as typed"
	case f.onBoard:
		return "on the board"
	}
	return "left " + model.FormatSince(m.now.Sub(f.at)) + " ago"
}

// cutStart is s in at most w cells, cut from the start with …: a path's end
// says the most about it.
func cutStart(s string, w int) string {
	if lipgloss.Width(s) <= w {
		return s
	}
	return "…" + ansi.TruncateLeft(s, lipgloss.Width(s)-w+1, "")
}
