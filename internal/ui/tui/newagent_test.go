package tui

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// pickerHome is the home the picker tests show as ~; the fixtures' folders
// are under it.
const pickerHome = "/Users/test"

// leftFolders are archived agents, each in a folder, left a while ago; one
// shares a folder with a board agent that was there more recently.
func leftFolders() []model.Agent {
	left := func(id, dir string, ago time.Duration) model.Agent {
		return model.Agent{ID: id, Title: id, Cwd: dir, Folder: filepath.Base(dir), State: model.StateDone, Activity: model.ActivityEnded,
			Left: &model.Left{How: model.LeftMarkedDone, At: testNow.Add(-ago)}}
	}
	return []model.Agent{
		left("a-0000000000f1", "/Users/test/projects/protos", 3*time.Hour),
		left("a-0000000000f2", "/Users/test/projects/curio", 72*time.Hour),
		left("a-0000000000f3", "/Users/test/work/a-folder-with-a-name-long-enough-to-be-cut-in-a-narrow-picker", 6*24*time.Hour),
		left("a-0000000000f4", "relative/never", time.Hour),
	}
}

// pickerModel is the mixed board at w×h with N pressed: the picker open and
// the archived agents' folders read into it.
func pickerModel(t *testing.T, w, h int) (Model, *fakeAPI) {
	t.Helper()
	m, api := apiModel(t, cardFixture(t), w, h)
	m.homeDir = pickerHome
	m.environ = func() []string { return []string{"HOME=" + pickerHome, "PATH=/usr/bin:/bin"} }
	api.archived = leftFolders()
	m, cmd := pressCmd(t, m, "N")
	return settle(t, m, cmd), api
}

// shownFolders is the picker's list, each folder as shown.
func shownFolders(m Model) []string {
	out := make([]string, len(m.picker.rows))
	for i, f := range m.picker.rows {
		out[i] = textutil.Tilde(f.path, m.homeDir) + " (" + m.folderNote(f) + ")"
	}
	return out
}

// inField is m with the picker's keys on field at, tab pressed to get there.
func inField(t *testing.T, m Model, at pickField) Model {
	t.Helper()
	for range 3 {
		if m.picker.at == at {
			return m
		}
		m = press(t, m, "tab")
	}
	t.Fatalf("tab never came to field %d of %v", at, m.picker.stops())
	return m
}

// nextHost and nextHarness are m with the picker's next one chosen, by → on
// its field.
func nextHost(t *testing.T, m Model) Model {
	t.Helper()
	return press(t, inField(t, m, atHost), "right")
}

func nextHarness(t *testing.T, m Model) Model {
	t.Helper()
	return press(t, inField(t, m, atHarness), "right")
}

// pickerWords is what the picker says, one space apart.
func pickerWords(m Model) string { return wordsIn(m.pickerBox(*m.picker)) }

func typePicker(t *testing.T, m Model, text string) Model {
	t.Helper()
	for _, r := range text {
		m = press(t, m, string(r))
	}
	return m
}

// N opens a picker of the folders agents ran in, on and off the board, most
// recent first, one each, home as ~, noting which have an agent on the board
// and when one last left the others; relative folders aren't offered. ↑/↓
// move, wrapping; words narrow to folders whose path contains each; a path
// (from / or ~) is its own first row, followed by folders under it; Esc
// closes it.
func TestNewAgentPicker(t *testing.T) {
	m, api := pickerModel(t, 120, 32)
	if m.picker == nil || !slices.Equal(api.searches, []string{""}) {
		t.Fatalf("N: picker %v, Archived read for %q", m.picker != nil, api.searches)
	}
	want := []string{
		"~/projects/~ (on the board)", "~/projects/attn (on the board)", "~/projects/atlas (on the board)", "~/projects/curio (on the board)",
		"~/projects/git-repos (on the board)", "~/projects/protos (left 3h ago)", "~/work/a-folder-with-a-name-long-enough-to-be-cut-in-a-narrow-picker (left 6d ago)",
	}
	if got := shownFolders(m); !slices.Equal(got, want) {
		t.Errorf("folders\n%q\nwant\n%q", got, want)
	}
	for _, step := range []struct {
		keys []string
		row  int
	}{{[]string{"down"}, 1}, {[]string{"up", "up"}, 6}, {[]string{"ctrl+n"}, 0}, {[]string{"ctrl+p"}, 6}} {
		m = press(t, m, step.keys...)
		if m.picker.row != step.row {
			t.Errorf("%q: row %d, want %d", step.keys, m.picker.row, step.row)
		}
	}

	for _, tt := range []struct {
		typed string
		want  []string
	}{
		{"atl", []string{"~/projects/atlas (on the board)"}},
		{"PRO cur", []string{"~/projects/curio (on the board)"}},
		{"~/projects/c", []string{"~/projects/c (as typed)"}},
		{"~/projects", []string{"~/projects (as typed)", "~/projects/~ (on the board)", "~/projects/attn (on the board)", "~/projects/atlas (on the board)",
			"~/projects/curio (on the board)", "~/projects/git-repos (on the board)", "~/projects/protos (left 3h ago)"}},
		{"~/projects/attn/", []string{"~/projects/attn (on the board)"}},
		{"/tmp/new place", []string{"/tmp/new place (as typed)"}},
		{"~", []string{"~ (as typed)", "~/projects/~ (on the board)", "~/projects/attn (on the board)", "~/projects/atlas (on the board)",
			"~/projects/curio (on the board)", "~/projects/git-repos (on the board)", "~/projects/protos (left 3h ago)",
			"~/work/a-folder-with-a-name-long-enough-to-be-cut-in-a-narrow-picker (left 6d ago)"}},
		{"nothing like it", nil},
	} {
		typed := typePicker(t, press(t, m, "ctrl+u"), tt.typed)
		if got := shownFolders(typed); !slices.Equal(got, tt.want) || typed.picker.row != 0 {
			t.Errorf("typed %q: %q, row %d; want %q, the first", tt.typed, got, typed.picker.row, tt.want)
		}
	}
	if m = press(t, m, "esc"); m.picker != nil || m.overlaid() {
		t.Error("Esc left the picker open")
	}
}

// The archived agents' folders arrive after the picker opens, keeping the
// selection; without them (no daemon answer), the board's are offered. A
// paste goes into the text, on one line.
func TestNewAgentPickerTakesArchivedAsTheyCome(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m.homeDir = pickerHome
	api.archived = leftFolders()
	m, cmd := pressCmd(t, m, "N")
	m = press(t, m, "down", "down", "down")
	if f := m.picker.rows[m.picker.row]; textutil.Tilde(f.path, pickerHome) != "~/projects/curio" {
		t.Fatalf("selected %q", f.path)
	}
	m = run(t, m, cmd)
	if f := m.picker.rows[m.picker.row]; textutil.Tilde(f.path, pickerHome) != "~/projects/curio" || len(m.picker.rows) != 7 {
		t.Errorf("selected %q of %d once Archived's came; want curio still, of 7", f.path, len(m.picker.rows))
	}
	m = send(t, m, pickerFoldersMsg{err: errors.New("connection refused")})
	if len(m.picker.rows) != 7 {
		t.Errorf("a failed read changed the folders: %d", len(m.picker.rows))
	}
	m = send(t, m, tea.PasteMsg{Content: "~/projects/\nattn"})
	if got := m.picker.text.value(); got != "~/projects/ attn" {
		t.Errorf("pasted %q", got)
	}
}

// Enter checks the selected folder, then has the daemon start Claude there
// with the board's environment, as attn new does (one request, one
// idempotency key), and shows it in the board's own terminal as Enter does,
// by agent id or run id until Claude lists it; once shown, nothing more is
// said. During the check Enter does nothing more; during the start N does
// nothing, saying so: one at a time with Enter, o, b and s.
func TestNewAgentStarts(t *testing.T) {
	dir := t.TempDir()
	for _, tt := range []struct {
		name    string
		started model.RunResult
		opens   string
	}{
		{"listed", model.RunResult{Run: model.HostedRun{ID: "r-0000000000aa"}, Agent: &model.Agent{ID: "a-0000000000aa", Title: "new"}}, "here a-0000000000aa"},
		{"not listed yet", model.RunResult{Run: model.HostedRun{ID: "r-0000000000ab"}}, "here r-0000000000ab"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, api := pickerModel(t, 120, 32)
			api.started = tt.started
			m, look := pressCmd(t, typePicker(t, m, dir), "enter")
			if !m.picker.looking || look == nil {
				t.Fatalf("Enter: looking %v, cmd %v", m.picker.looking, look != nil)
			}
			if again, cmd := pressCmd(t, m, "enter"); cmd != nil || !again.picker.looking {
				t.Error("Enter again while looking went ahead")
			}
			next, start := m.Update(look())
			m = next.(Model)
			if m.picker != nil || m.opening == nil || start == nil || len(api.starts) != 0 {
				t.Fatalf("looked: picker %v, opening %v, cmd %v, started %d; want it starting", m.picker != nil, m.opening, start != nil, len(api.starts))
			}
			if meanwhile := press(t, m, "N"); meanwhile.picker != nil || len(meanwhile.toasts) != 1 || !strings.Contains(meanwhile.toasts[0].text, "one at a time") {
				t.Errorf("N while it starts: picker %v, toasts %+v", meanwhile.picker != nil, meanwhile.toasts)
			}
			m = settle(t, m, start)
			if len(api.starts) != 1 || api.starts[0].Dir != dir || api.starts[0].Args != nil || !slices.Equal(api.starts[0].Env, []string{"HOME=" + pickerHome, "PATH=/usr/bin:/bin"}) {
				t.Errorf("started %+v, want one in %s with the board's environment", api.starts, dir)
			}
			if here := openerOf(m); !slices.Equal(here.opened, []string{tt.opens}) || len(here.handovers) != 1 {
				t.Errorf("opened %q, handed over %d times; want %q, once", here.opened, len(here.handovers), tt.opens)
			}
			if m.opening == nil || !strings.HasSuffix(m.opening.what, " here") || len(m.toasts) != 0 {
				t.Errorf("after: opening %v, toasts %+v; want it shown here, nothing said", m.opening, m.toasts)
			}
		})
	}
}

// A path typed where nothing is there starts an agent all the same, the
// daemon told to make the folder; a folder listed that is gone since starts
// none, whatever words narrowed to it.
func TestNewAgentMakesTheFolder(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "new", "app")
	for typed, create := range map[string]bool{gone: true, gone + "/": true, filepath.Dir(gone): false, "app": false} {
		m, api := pickerModel(t, 120, 32)
		p := *m.picker
		p.recent = []folder{{path: gone, onBoard: true}}
		p.narrow()
		m.picker = &p
		m = typePicker(t, m, typed)
		if typed == filepath.Dir(gone) {
			m = press(t, m, "down") // the listed folder under the path typed
		}
		m, look := pressCmd(t, m, "enter")
		next, start := m.Update(look())
		m = next.(Model)
		if !create {
			if m.picker == nil || !strings.HasSuffix(m.picker.note, "there is no folder there") || len(api.starts) != 0 {
				t.Errorf("%s: picker %+v, started %+v; want it open saying so", typed, m.picker, api.starts)
			}
			continue
		}
		m = settle(t, m, start)
		if m.picker != nil || len(api.starts) != 1 || api.starts[0].Dir != gone || !api.starts[0].Create {
			t.Errorf("%s: picker %v, started %+v; want one in %s, made", typed, m.picker != nil, api.starts, gone)
		}
	}
}

// What starts no agent says why: a file, or nothing picked,
// in the picker, which stays open with the text; a daemon refusal, in its
// words, in a toast. Started where the board shows nothing in place (a pane
// of attn's tmux), a toast says how to open it.
func TestNewAgentRefused(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a-file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, typed, note string
	}{
		{"a file", file, file + ": it isn't a folder"},
		{"nothing matching", "nothing like it", "Type a folder's path, from / or ~, or words that narrow the folders above"},
		{"another's home", "~someone/x", "~ stands for your home alone: type ~/… or the whole path"},
	} {
		m, api := pickerModel(t, 120, 32)
		m = typePicker(t, m, tt.typed)
		m, cmd := pressCmd(t, m, "enter")
		if cmd != nil {
			m = run(t, m, cmd)
		}
		if m.picker == nil || m.picker.note != tt.note || m.picker.text.value() != tt.typed || len(api.starts) != 0 {
			t.Errorf("%s: picker %+v, started %d; want it open saying %q", tt.name, m.picker, len(api.starts), tt.note)
		}
	}

	refused := &client.APIError{Status: 503, Problem: model.Problem{Detail: "tmux isn't installed: attn runs agents in tmux 3.5 or later; install it with brew install tmux"}}
	for _, tt := range []struct {
		name       string
		inAttnTmux bool
		startErr   error
		says       string
	}{
		{"the daemon refusing", false, refused, "No agent started in " + dir + ": tmux isn't installed: attn runs agents in tmux 3.5 or later; install it with brew install tmux"},
		{"the daemon unreachable", false, errors.New("dial unix attn.sock: connection refused"), "No agent started in " + dir + ": dial unix attn.sock: connection refused"},
		{"a board in attn's tmux", true, nil, "Started an agent in " + dir + ": attn attach a-0000000000aa opens it in a terminal"},
	} {
		m, api := pickerModel(t, 120, 32)
		here := openerOf(m)
		here.app, here.inAttnTmux = model.TerminalTmux, tt.inAttnTmux
		api.started, api.startErr = model.RunResult{Run: model.HostedRun{ID: "r-0000000000aa"}, Agent: &model.Agent{ID: "a-0000000000aa", Title: "new"}}, tt.startErr
		m = settle(t, press(t, m, "esc"), m.startCmd(model.HostLocal, "", dir, false))
		if len(m.toasts) != 1 || m.toasts[0].text != tt.says || len(here.opened) != 0 {
			t.Errorf("%s: toasts %+v, opened %q; want %q, nothing opened", tt.name, m.toasts, here.opened, tt.says)
		}
	}
}

// The folder check, a stat that takes no context, ends at lookTimeout
// whatever the stat does (one on a hung network mount waits forever): the
// picker says so, and nothing starts, then or when the stat returns. The
// picker keeps the text, and Enter checks again. Time is synctest's.
func TestNewAgentWhenItsFolderHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, api := pickerModel(t, 120, 32)
		hung := make(chan struct{})
		m.stat = func(string) (fs.FileInfo, error) {
			<-hung
			return nil, fs.ErrNotExist
		}
		m, look := pressCmd(t, typePicker(t, m, "/Volumes/gone"), "enter")
		start := time.Now()
		m = send(t, m, look())
		if took := time.Since(start); took != lookTimeout || m.picker == nil || m.picker.looking || m.picker.note != "/Volumes/gone: it didn't answer in 2s" {
			t.Errorf("after %s: picker %+v; want it open after %s, saying the folder didn't answer", took, m.picker, lookTimeout)
		}
		close(hung)
		synctest.Wait()
		if len(api.starts) != 0 || m.opening != nil {
			t.Errorf("started %d, opening %v; want nothing", len(api.starts), m.opening)
		}
	})
}

// An answer to a check from a since-closed picker (Esc during a hung stat,
// then N and Enter on another folder) is dropped whatever it says: the open
// picker waits on its own check and starts the agent in its own folder.
func TestNewAgentDropsALateLook(t *testing.T) {
	picked := t.TempDir()
	for name, abandoned := range map[string]string{"a folder": t.TempDir(), "no folder": filepath.Join(picked, "gone")} {
		t.Run(name, func(t *testing.T) {
			m, api := pickerModel(t, 120, 32)
			api.started = model.RunResult{Run: model.HostedRun{ID: "r-0000000000ac"}, Agent: &model.Agent{ID: "a-0000000000ac", Title: "new"}}
			m, late := pressCmd(t, typePicker(t, m, abandoned), "enter")
			m, folders := pressCmd(t, press(t, m, "esc"), "N")
			m, look := pressCmd(t, typePicker(t, settle(t, m, folders), picked), "enter")
			next, cmd := m.Update(late())
			if m = next.(Model); cmd != nil || m.picker == nil || !m.picker.looking || m.picker.note != "" || m.opening != nil {
				t.Fatalf("the late answer: cmd %v, picker %+v, opening %v; want it dropped, the picker still looking", cmd != nil, m.picker, m.opening)
			}
			next, start := m.Update(look())
			m = settle(t, next.(Model), start)
			if len(api.starts) != 1 || api.starts[0].Dir != picked {
				t.Errorf("started %+v, want one agent, in %s", api.starts, picked)
			}
		})
	}
}

// The picker's folders, recent and typed, from the board's: their order,
// their notes, and what isn't a folder.
func TestRecentFolders(t *testing.T) {
	board := model.Board{Columns: []model.Column{{Rows: []model.Agent{
		{Cwd: "/a/b", Since: testNow.Add(-time.Hour), HeardAt: testNow.Add(-time.Minute)},
		{Cwd: "/a/b/", Since: testNow.Add(-2 * time.Hour)},
		{Cwd: ""},
		{Cwd: "/c", CreatedAt: testNow.Add(-3 * time.Hour)},
	}}}}
	archived := []model.Agent{
		{Cwd: "/c", Left: &model.Left{At: testNow.Add(-time.Minute)}},
		{Cwd: "/d", Left: &model.Left{At: testNow.Add(-time.Minute)}},
		{Cwd: "/e"},
	}
	got := recentFolders(board, archived, model.HostLocal)
	want := []folder{
		{path: "/a/b", at: testNow.Add(-time.Minute), onBoard: true},
		{path: "/c", at: testNow.Add(-time.Minute), onBoard: true},
		{path: "/d", at: testNow.Add(-time.Minute)},
	}
	if !slices.Equal(got, want) {
		t.Errorf("folders %+v\nwant %+v", got, want)
	}
	for _, tt := range []struct {
		text, home, want string
		ok               bool
	}{
		{"~", "/Users/test", "/Users/test", true},
		{"~/", "/Users/test", "/Users/test", true},
		{"~/x/../y", "/Users/test", "/Users/test/y", true},
		{"/tmp//x/", "/Users/test", "/tmp/x", true},
		{"~someone", "/Users/test", "", false},
		{"~/x", "", "", false},
		{"x/y", "/Users/test", "", false},
	} {
		if got, ok := expandPath(tt.text, tt.home); got != tt.want || ok != tt.ok {
			t.Errorf("expandPath(%q, %q) = %q, %v; want %q, %v", tt.text, tt.home, got, ok, tt.want, tt.ok)
		}
	}
	for path, want := range map[string]string{"/Users/test": "~", "/Users/test/x": "~/x", "/Users/tester": "/Users/tester", "/tmp": "/tmp"} {
		if got := textutil.Tilde(path, "/Users/test"); got != want {
			t.Errorf("textutil.Tilde(%q) = %q, want %q", path, got, want)
		}
	}
	if got := cutStart("~/work/a-very-long-folder", 12); got != "…long-folder" {
		t.Errorf("cutStart = %q", got)
	}
}

// The palette offers a new agent everywhere, showing its key on the board,
// and runs it as N does; the keys (?) list N on the board, and the status bar
// names it after the agent's keys, first on a board without agents.
func TestNewAgentFromThePaletteAndTheKeys(t *testing.T) {
	m, _ := apiModel(t, cardFixture(t), 120, 32)
	if got := listed(press(t, m, ":"), "ACTIONS"); !slices.Contains(got, "action New agent N") {
		t.Errorf("actions %q", got)
	}
	ran := runPalette(t, m, "new agent")
	if ran.picker == nil {
		t.Error("the palette's row didn't open the picker")
	}
	archived, _ := archivedModel(t, 120, 32)
	if got := listed(press(t, archived, ":"), "ACTIONS"); !slices.Contains(got, "action New agent") {
		t.Errorf("in Archived, actions %q", got)
	}
	if plain := ansi.Strip(press(t, m, "?").View().Content); !strings.Contains(plain, "   N       new agent  ") {
		t.Errorf("the keys lack N:\n%s", plain)
	}
	if bar := ansi.Strip(boardModel(t, empty(t), 120, 32).statusBar()); !strings.HasPrefix(strings.TrimSpace(bar), "/  search   N  new agent   h/l  ←/→") {
		t.Errorf("an empty board's status bar: %q", bar)
	}
	rebound := withKeys(t, m, yourKeys(map[string][]string{keys.New: {"ctrl+n"}}))
	if rebound, cmd := pressCmd(t, rebound, "ctrl+n"); rebound.picker == nil || cmd == nil {
		t.Error("ctrl+n, rebound, didn't open the picker")
	}
}

// The picker at each golden size, plus a typed path and a missing folder at
// 120×32.
func TestNewAgentGolden(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {120, 32}, {160, 40}, {200, 50}} {
		m, _ := pickerModel(t, size[0], size[1])
		golden(t, fmt.Sprintf("new_agent_%dx%d", size[0], size[1]), m)
	}
	m, _ := pickerModel(t, 120, 32)
	golden(t, "new_agent_typed_120x32", typePicker(t, m, "~/projects/"))
	m = typePicker(t, m, "/etc/hosts")
	m, cmd := pressCmd(t, m, "enter")
	golden(t, "new_agent_gone_120x32", run(t, m, cmd))
}

// With hosts, → on where moves the picker from this Mac to each host and
// back, its note saying which; each lists the folders agents ran in there,
// ~ its home. On a host, Enter starts the agent there at once, the folder
// left for its node to check, with no environment of the board's, and the
// board hands its terminal to it without holding the frame.
func TestNewAgentOnAHost(t *testing.T) {
	f := cardFixture(t)
	f.Board.Columns[0].Rows[0].Host, f.Board.Columns[0].Rows[0].Cwd = "box", "/home/dev/projects/keep"
	m, api := apiModel(t, f, 120, 32)
	api.mu.Lock()
	api.hosts = []model.Host{{Name: "box", Kind: model.HostKindSSH, State: model.HostConnected, SSH: "dev@box.example", Home: "/home/dev"}}
	api.mu.Unlock()
	m = run(t, m, m.fetchCmd())
	m.homeDir = pickerHome
	m.environ = func() []string { return []string{"HOME=" + pickerHome} }
	m, cmd := pressCmd(t, m, "N")
	m = settle(t, m, cmd)
	if first := pickerWords(m); !strings.Contains(first, " where this machine box › folder ") || !strings.Contains(first, " Starts Claude on this machine. ") ||
		strings.Contains(first, "~/projects/keep") {
		t.Errorf("on this machine:\n%s", first)
	}
	golden(t, "new_agent_hosts_120x32", m)
	if at := press(t, m, "tab"); at.picker.host != model.HostLocal || at.picker.at != atHost {
		t.Errorf("tab alone: host %q, on field %d", at.picker.host, at.picker.at)
	}
	m = nextHost(t, m)
	if m.picker.host != "box" || len(m.picker.rows) != 1 || m.picker.rows[0].path != "/home/dev/projects/keep" || !strings.Contains(pickerWords(m), " Starts Claude on box. ") {
		t.Fatalf("on the next host: %q, rows %+v", m.picker.host, m.picker.rows)
	}
	golden(t, "new_agent_on_a_host_120x32", m)
	for _, k := range []string{"right", "left"} {
		if again := press(t, m, k); again.picker.host != model.HostLocal {
			t.Errorf("%s from the last of two: host %q, want this machine", k, again.picker.host)
		}
	}
	typed := typePicker(t, m, "~/x")
	if len(typed.picker.rows) == 0 || typed.picker.rows[0].path != "/home/dev/x" {
		t.Errorf("~/x on box: %+v", typed.picker.rows)
	}
	m, cmd = pressCmd(t, m, "enter")
	if m.picker != nil || cmd == nil {
		t.Fatalf("Enter on box: picker %v, cmd %v", m.picker != nil, cmd != nil)
	}
	m = run(t, m, cmd)
	if len(api.starts) != 1 || api.starts[0].Host != "box" || api.starts[0].Dir != "/home/dev/projects/keep" || api.starts[0].Env != nil {
		t.Errorf("started %+v", api.starts)
	}
	// Held as an agent here is, where the terminal draws in updates.
	if here := openerOf(m); len(here.synced) != 1 || here.synced[0] != (m.syncs && m.out != nil) {
		t.Errorf("handed over %v", here.synced)
	}
}

// withOpenCode is f with OpenCode beside Claude in the daemon's status, at
// version, its server at server ("" where none reports).
func withOpenCode(f fixture, version, server string) fixture {
	f.Status.Harnesses = append(slices.Clone(f.Status.Harnesses), model.HarnessStatus{ID: model.HarnessOpenCode, Name: "OpenCode",
		Version: version, ServerVersion: server, Capabilities: []string{"hooks", "transcripts", "end", "arguments", "versions", "served", "begin", "interrupt"}})
	return f
}

// Where OpenCode can start agents too, → on agent picks the harness, from
// the daemon's default, wrapping; the note names it, or says when its start
// replaces OpenCode's running server, of another version. Enter starts that
// harness. With Claude alone there is nothing to pick: its name is in the top
// edge, and tab does nothing. A host whose node runs Claude alone puts the
// picker back on Claude.
func TestNewAgentPicksItsHarness(t *testing.T) {
	m, api := apiModel(t, withOpenCode(cardFixture(t), "2.5.1", "2.5.0"), 160, 40)
	api.mu.Lock()
	api.hosts = []model.Host{{Name: "box", Kind: model.HostKindSSH, State: model.HostConnected, SSH: "dev@box.example", Home: "/home/dev",
		Harnesses: []model.HostHarness{{ID: model.HarnessClaude, Name: "Claude Code"}}}}
	api.mu.Unlock()
	m = run(t, m, m.fetchCmd())
	m.homeDir = pickerHome
	m, cmd := pressCmd(t, m, "N")
	m = settle(t, m, cmd)
	if m.picker.harness != model.HarnessClaude || !slices.Equal(m.picker.harnesses, []string{model.HarnessClaude, model.HarnessOpenCode}) {
		t.Fatalf("opened on %q of %q", m.picker.harness, m.picker.harnesses)
	}
	if says := pickerWords(m); !strings.Contains(says, " agent Claude OpenCode ") || !strings.Contains(says, " tab next field ") {
		t.Errorf("no harness to pick:\n%s", says)
	}
	m = nextHarness(t, m)
	if says := pickerWords(m); m.picker.harness != model.HarnessOpenCode ||
		!strings.Contains(says, "OpenCode 2.5.1 replaces its running server, 2.5.0, for every session") {
		t.Errorf("the next harness: on %q\n%s", m.picker.harness, says)
	}
	golden(t, "new_agent_opencode_160x40", m)
	m80, _ := apiModel(t, withOpenCode(cardFixture(t), "2.5.1", "2.5.0"), 80, 24)
	m80.homeDir = pickerHome
	m80, cmd = pressCmd(t, m80, "N")
	golden(t, "new_agent_opencode_80x24", nextHarness(t, settle(t, m80, cmd)))
	if again := nextHarness(t, m); again.picker.harness != model.HarnessClaude {
		t.Errorf("the next again: %q", again.picker.harness)
	}
	if onBox := nextHost(t, m); onBox.picker.host != "box" || onBox.picker.harness != model.HarnessClaude || len(onBox.picker.harnesses) != 1 ||
		slices.Contains(onBox.picker.stops(), atHarness) {
		t.Errorf("on box: on %q of %q", onBox.picker.harness, onBox.picker.harnesses)
	}

	dir := t.TempDir()
	m, look := pressCmd(t, typePicker(t, m, dir), "enter")
	next, start := m.Update(look())
	m = settle(t, next.(Model), start)
	if len(api.starts) != 1 || api.starts[0].Harness != model.HarnessOpenCode || api.starts[0].Dir != dir {
		t.Errorf("started %+v", api.starts)
	}

	// The same server version replaces nothing; Claude alone offers no
	// harness to pick.
	same, _ := apiModel(t, withOpenCode(cardFixture(t), "2.5.1", "2.5.1"), 160, 40)
	same, cmd = pressCmd(t, same, "N")
	same = nextHarness(t, settle(t, same, cmd))
	if plain := pickerWords(same); !strings.Contains(plain, " Starts OpenCode on this machine. ") || strings.Contains(plain, "replaces") {
		t.Errorf("same version:\n%s", plain)
	}
	alone, _ := pickerModel(t, 160, 40)
	if alone = press(t, alone, "tab", "right"); alone.picker.harness != model.HarnessClaude || alone.picker.at != atFolder ||
		!strings.HasPrefix(pickerWords(alone), "New agent Claude › folder ") || strings.Contains(pickerWords(alone), "next field") {
		t.Errorf("Claude alone: on %q\n%s", alone.picker.harness, pickerWords(alone))
	}
}

// The default harness, as the daemon's status says, is where the picker
// opens.
func TestNewAgentOpensOnTheDefault(t *testing.T) {
	f := withOpenCode(cardFixture(t), "2.5.1", "")
	for i := range f.Status.Harnesses {
		f.Status.Harnesses[i].Default = f.Status.Harnesses[i].ID == model.HarnessOpenCode
	}
	m, _ := apiModel(t, f, 120, 32)
	m, cmd := pressCmd(t, m, "N")
	if m = settle(t, m, cmd); m.picker.harness != model.HarnessOpenCode {
		t.Errorf("opened on %q", m.picker.harness)
	}
}

// A card on a wide board names its host in full before its place.
func TestTheCardsHost(t *testing.T) {
	f := hostedFixture(t)
	race := &f.Board.Columns[0].Rows[1]
	race.Host, race.RunID = "box", "box/r-0123456789ab"
	m := boardModel(t, f, 200, 50)
	if card := ansi.Strip(m.View().Content); !strings.Contains(card, "on box · detached") {
		t.Errorf("no host on the wide card:\n%s", card)
	}
	golden(t, "card_on_a_host_200x50", m)
}

// rememberingPicker is hostsPicker's board, no picker open yet, that keeps
// what a start says in kept, or fails with err.
func rememberingPicker(t *testing.T, started Start, err error) (Model, *fakeAPI, *[]Start) {
	t.Helper()
	m, api := hostsPickerAPI(t, 120, 32)
	m = press(t, m, "esc")
	kept := new([]Start)
	m.started, m.keepsStart = started, func(at Start) error {
		*kept = append(*kept, at)
		return err
	}
	return m, api, kept
}

// pickerBy is m with key's picker open.
func pickerBy(t *testing.T, m Model, key string) Model {
	t.Helper()
	m, cmd := pressCmd(t, m, key)
	if m = settle(t, m, cmd); m.picker == nil {
		t.Fatalf("%s opened no picker: %q", key, toastTexts(m))
	}
	return m
}

// The picker opens on the host and harness an agent last started on, which an
// Enter that starts one keeps for the next board, and nothing else does. This
// Mac and the default harness are kept as none, so a default you change later
// is the one taken.
func TestPickerRemembersWhereYouStarted(t *testing.T) {
	m, api, kept := rememberingPicker(t, Start{}, nil)
	m = pickerBy(t, m, "N")
	if m.picker.host != model.HostLocal || m.picker.harness != model.HarnessClaude {
		t.Fatalf("the first opens on %s, %s", m.picker.host, m.picker.harness)
	}
	// Looking around and leaving keeps nothing.
	if m = pickerBy(t, press(t, nextHarness(t, nextHost(t, m)), "esc"), "N"); m.picker.host != model.HostLocal || m.picker.harness != model.HarnessClaude || len(*kept) != 0 {
		t.Errorf("after esc: on %s, %s, kept %+v", m.picker.host, m.picker.harness, *kept)
	}
	start := func(m Model) Model {
		t.Helper()
		m, cmd := pressCmd(t, m, "enter")
		m = settle(t, m, cmd)
		m.opening = nil // it opened, and you came back
		return m
	}
	m = start(nextHarness(t, nextHost(t, m)))
	want := Start{Host: "box", Harness: model.HarnessOpenCode}
	if len(api.starts) != 1 || !slices.Equal(*kept, []Start{want}) {
		t.Fatalf("started %+v, kept %+v", api.starts, *kept)
	}
	m = pickerBy(t, m, "N")
	if m.picker.host != "box" || m.picker.harness != model.HarnessOpenCode || m.picker.at != atFolder || len(m.picker.rows) == 0 || m.picker.rows[0].path != "/home/dev/projects/keep" {
		t.Errorf("the next opens on %s, %s, field %d, folders %+v", m.picker.host, m.picker.harness, m.picker.at, m.picker.rows)
	}
	if !strings.Contains(pickerWords(m), "OpenCode on box") {
		t.Errorf("and says %s", pickerWords(m))
	}
	// The same again keeps nothing more; the default harness is kept as none.
	m = start(m)
	if len(api.starts) != 2 || len(*kept) != 1 {
		t.Errorf("the same again: started %d, kept %+v", len(api.starts), *kept)
	}
	m = start(nextHarness(t, pickerBy(t, m, "N")))
	if len(*kept) != 2 || (*kept)[1] != (Start{Host: "box"}) {
		t.Errorf("the default harness kept as %+v", *kept)
	}
	// Back on this Mac, none is kept at all.
	m = pickerBy(t, m, "N")
	for m.picker.host != model.HostLocal {
		m = nextHost(t, m)
	}
	m = typePicker(t, m, t.TempDir())
	if start(m); len(*kept) != 3 || (*kept)[2] != (Start{}) {
		t.Errorf("this Mac kept as %+v", *kept)
	}
}

// A host remembered that can't start an agent now, or has gone, leaves the
// picker on this Mac, and a harness it lacks on the default, without
// forgetting either.
func TestPickerFallsBackFromWhatItRemembers(t *testing.T) {
	there := Start{Host: "box", Harness: model.HarnessOpenCode}
	for name, c := range map[string]struct {
		change        func(*fakeAPI)
		host, harness string
	}{
		"as it was":    {func(*fakeAPI) {}, "box", model.HarnessOpenCode},
		"offline":      {func(api *fakeAPI) { api.hosts[0].State = model.HostOffline }, model.HostLocal, model.HarnessOpenCode},
		"gone":         {func(api *fakeAPI) { api.hosts = api.hosts[1:] }, model.HostLocal, model.HarnessOpenCode},
		"without it":   {func(api *fakeAPI) { api.hosts[0].Harnesses = api.hosts[0].Harnesses[:1] }, "box", model.HarnessClaude},
		"with it lost": {func(api *fakeAPI) { missing(&api.hosts[0].Harnesses[1]) }, "box", model.HarnessClaude},
	} {
		t.Run(name, func(t *testing.T) {
			m, api, kept := rememberingPicker(t, there, nil)
			m = pickerBy(t, serve(t, m, api, func() {
				api.hosts = slices.Clone(api.hosts)
				api.hosts[0].Harnesses = slices.Clone(api.hosts[0].Harnesses)
				c.change(api)
			}), "N")
			if m.picker.host != c.host || m.picker.harness != c.harness || m.started != there || len(*kept) != 0 {
				t.Errorf("on %s, %s, remembering %+v, kept %+v", m.picker.host, m.picker.harness, m.started, *kept)
			}
		})
	}
}

// N in Hosts opens on the host selected, whatever was last started on.
func TestHostsNewAgentOverridesTheLast(t *testing.T) {
	m, _, _ := rememberingPicker(t, Start{Host: "box"}, nil)
	m = switchBy(t, m, "3")
	for _, host := range []string{"gpu", "box", model.HostLocal} {
		m = press(t, m, "g")
		if at := pickerBy(t, onHost(t, m, host), "N"); at.picker.host != host {
			t.Errorf("N on %s opened on %s", host, at.picker.host)
		}
	}
}

// Where the last start can't be kept a toast says so; the agent starts all the
// same.
func TestPickerSaysWhatItCantKeep(t *testing.T) {
	m, api, _ := rememberingPicker(t, Start{}, errors.New("setup.json: no space left on device"))
	m, cmd := pressCmd(t, nextHost(t, pickerBy(t, m, "N")), "enter")
	m = settle(t, m, cmd)
	if len(api.starts) != 1 || !slices.Contains(toastTexts(m), "Couldn't keep where that agent started: setup.json: no space left on device") {
		t.Errorf("started %+v, toasts %q", api.starts, toastTexts(m))
	}
}
