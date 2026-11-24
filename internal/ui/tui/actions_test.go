package tui

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// run runs cmd and feeds the model what it returns, as Bubble Tea would,
// expanding batches but skipping timers, which a test sends itself.
func run(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	if cmd == nil {
		t.Fatal("no command")
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			if c != nil {
				m = run(t, m, c)
			}
		}
	case timedMsg:
	default:
		m = send(t, m, msg)
	}
	return m
}

// runAll is run, also running what each Update returns until nothing more
// comes (an Enter, then marking the agent read).
func runAll(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			if c != nil {
				m = runAll(t, m, c)
			}
		}
	case timedMsg:
	default:
		next, more := m.Update(msg)
		if m = next.(Model); more != nil {
			m = runAll(t, m, more)
		}
	}
	return m
}

func pressCmd(t *testing.T, m Model, k string) (Model, tea.Cmd) {
	t.Helper()
	next, cmd := m.Update(key(k))
	return next.(Model), cmd
}

var keyShape = regexp.MustCompile(`^[0-9a-f]{32}$`)

// An action key takes the registry's action on the selected agent, when the
// agent offers it, under a fresh idempotency key, and toasts the result.
func TestActionKey(t *testing.T) {
	m, api := apiModel(t, loadFixture(t, "mixed"), 120, 32)
	digest := m.board.Columns[0].Rows[0]
	api.result = model.ActionResult{Agent: paused(digest), Change: 41}

	m, cmd := pressCmd(t, m, "p")
	m = run(t, m, cmd)
	if len(api.acts) != 1 || api.acts[0].id != digest.ID || api.acts[0].action != model.ActionPark || api.acts[0].req != (model.ActionRequest{}) || !keyShape.MatchString(api.acts[0].key) {
		t.Fatalf("acts %+v", api.acts)
	}
	if len(m.toasts) != 1 || m.toasts[0].text != "“M5 weekly digest” → paused" || m.toasts[0].kind != toastOK {
		t.Errorf("toasts %+v", m.toasts)
	}
	if plain := ansi.Strip(m.View().Content); !strings.Contains(plain, "✓ “M5 weekly digest” → paused") {
		t.Errorf("the frame lacks the toast:\n%s", plain)
	}

	// A key the agent's actions don't hold does nothing.
	api.result = model.ActionResult{Agent: digest}
	if m, cmd = pressCmd(t, m, "u"); cmd != nil || len(m.toasts) != 1 {
		t.Errorf("resume on an active agent: cmd %v, toasts %+v", cmd != nil, m.toasts)
	}
}

func paused(a model.Agent) model.Agent {
	a.State, a.Intent, a.Detail = model.StatePaused, model.IntentPaused, "paused"
	a.Display = model.DisplayFor(model.StatePaused, "")
	return a
}

func cmdOf(t *testing.T, m Model, k string) tea.Cmd {
	t.Helper()
	_, cmd := pressCmd(t, m, k)
	return cmd
}

// w asks what on; a time asks until when, something else asks what.
func TestWaitingOnAsksWhatFollows(t *testing.T) {
	tests := []struct {
		keys []string
		want model.ActionRequest
	}{
		{[]string{"w", "1"}, model.ActionRequest{On: model.WaitingOnCI}},
		{[]string{"w", "5", "1"}, model.ActionRequest{On: model.WaitingOnTime, Until: testNow.Add(time.Hour)}},
		{[]string{"w", "6", "d", "e", "s", "i", "g", "n", "x", "backspace", "space", "r", "e", "v", "enter"}, model.ActionRequest{On: model.WaitingOnOther, Note: "design rev"}},
	}
	for _, tt := range tests {
		m, api := apiModel(t, loadFixture(t, "mixed"), 120, 32)
		var cmd tea.Cmd
		for _, k := range tt.keys {
			if cmd != nil {
				t.Fatalf("%v: a command before %q", tt.keys, k)
			}
			m, cmd = pressCmd(t, m, k)
		}
		run(t, m, cmd)
		if len(api.acts) != 1 || api.acts[0].action != model.ActionWait || !reqEqual(api.acts[0].req, tt.want) {
			t.Errorf("%v: acts %+v, want %+v", tt.keys, api.acts, tt.want)
		}
	}
}

// A waiting-on note is a text field: the cursor moves anywhere, pastes go in
// on one line, and no binding fires while typing (D and q are letters).
// Enter takes it, trimmed.
func TestWaitingOnNoteEdits(t *testing.T) {
	m, api := apiModel(t, loadFixture(t, "mixed"), 120, 32)
	m = press(t, m, "w", "6", "d", "o", "c", "s", "space", "r", "e", "v", "i", "e", "w", "alt+b")
	golden(t, "waiting_on_note_mid_120x32", m)
	steps := []struct {
		keys []string
		want string
	}{
		{[]string{"t", "h", "e", "space"}, "docs the |review"},
		{[]string{"ctrl+a", "D", "q", "space"}, "Dq |docs the review"},
		{[]string{"alt+f", "alt+d"}, "Dq docs| review"},
		{[]string{"home", "delete", "ctrl+d", "ctrl+d"}, "|docs review"},
		{[]string{"end", "backspace", "left", "left"}, "docs rev|ie"},
		{[]string{"ctrl+k", "alt+backspace"}, "docs |"},
	}
	for _, step := range steps {
		if m = press(t, m, step.keys...); at(m.form.text) != step.want {
			t.Fatalf("after %v: %q, want %q", step.keys, at(m.form.text), step.want)
		}
	}
	next, _ := m.Update(tea.PasteMsg{Content: "review\ntoday  "})
	m = next.(Model)
	if at(m.form.text) != "docs review today  |" || len(api.acts) != 0 || m.form == nil {
		t.Fatalf("pasted: %q, acts %+v", at(m.form.text), api.acts)
	}
	m, cmd := pressCmd(t, m, "enter")
	run(t, m, cmd)
	if len(api.acts) != 1 || !reqEqual(api.acts[0].req, model.ActionRequest{On: model.WaitingOnOther, Note: "docs review today"}) {
		t.Errorf("acts %+v", api.acts)
	}
}

func reqEqual(a, b model.ActionRequest) bool {
	return a.On == b.On && a.Note == b.Note && a.Until.Equal(b.Until)
}

// X confirms first; no, or esc, leaves the agent alone.
func TestDropConfirms(t *testing.T) {
	m, api := apiModel(t, loadFixture(t, "mixed"), 120, 32)
	for _, cancel := range []string{"n", "esc"} {
		m = press(t, m, "X", cancel)
		if m.form != nil {
			t.Fatalf("%s left the form open", cancel)
		}
	}
	m = press(t, m, "X")
	if plain := ansi.Strip(m.View().Content); !strings.Contains(plain, "Drop “M5 weekly digest”?") {
		t.Errorf("no confirmation in the frame:\n%s", plain)
	}
	m, cmd := pressCmd(t, m, "y")
	run(t, m, cmd)
	if len(api.acts) != 1 || api.acts[0].action != model.ActionDrop {
		t.Errorf("acts %+v", api.acts)
	}
}

// A failed action says why in a toast; toasts leave after five seconds.
func TestActionFailureAndToastExpiry(t *testing.T) {
	m, api := apiModel(t, loadFixture(t, "mixed"), 120, 32)
	api.err = errors.New("the attn daemon is not reachable")
	m = run(t, m, cmdOf(t, m, "D"))
	if len(m.toasts) != 1 || m.toasts[0].kind != toastErr || m.toasts[0].text != "done “M5 weekly digest”: the attn daemon is not reachable" {
		t.Errorf("toasts %+v", m.toasts)
	}
	m = send(t, m, tickMsg(testNow.Add(4*time.Second)))
	if len(m.toasts) != 1 {
		t.Error("the toast left early")
	}
	m = send(t, m, tickMsg(testNow.Add(5*time.Second)))
	if len(m.toasts) != 0 {
		t.Error("the toast stayed past five seconds")
	}
}

// No key marks an agent read or unread; Enter does. "." sends nothing.
func TestNoReadKey(t *testing.T) {
	m, api := apiModel(t, loadFixture(t, "mixed"), 120, 32)
	for _, k := range []string{".", "j", "."} {
		m, _ = pressCmd(t, m, k)
	}
	if m.form != nil || len(api.acts) != 0 {
		t.Errorf(".: form %v, acts %+v", m.form != nil, api.acts)
	}
}

// Unread cards look like read ones on a card, a line and in Archived: only
// the selected one's title is bold.
func TestUnreadCardsAreNotBold(t *testing.T) {
	m := boardModel(t, loadFixture(t, "mixed"), 120, 32)
	for name, draw := range map[string]func(model.Agent) string{
		"card": func(a model.Agent) string { return m.card(a, 30, framedCards, false) },
		"line": func(a model.Agent) string { return m.lineCard(a, 30, false) },
		"archived row": func(a model.Agent) string {
			mm := m
			mm.archived = archivedView{open: true, have: true, list: model.Archived{Total: 2, Matching: 2, Agents: []model.Agent{{ID: "other"}, a}}}
			return mm.archivedTable().draw(mm.archived.table, 120, 8)
		},
	} {
		a := m.board.Columns[1].Rows[0]
		a.Unread = false
		read := boldRuns(draw(a))
		a.Unread = true
		if unread := boldRuns(draw(a)); unread != read {
			t.Errorf("an unread %s has %d bold runs, a read one %d: want them alike", name, unread, read)
		}
	}
}

// boldRuns counts the SGR sequences in s that turn bold on.
func boldRuns(s string) int {
	return len(regexp.MustCompile(`\x1b\[(?:[0-9;]*;)?1(?:;[0-9;]*)?m`).FindAllString(s, -1))
}

// z is not a registry key: it sends nothing.
func TestNoUndoKey(t *testing.T) {
	m, api := apiModel(t, loadFixture(t, "mixed"), 120, 32)
	for _, k := range []string{"z", "j", "z"} {
		m, _ = pressCmd(t, m, k)
	}
	if m.form != nil || len(api.acts) != 0 {
		t.Errorf("z: form %v, acts %+v", m.form != nil, api.acts)
	}
}

// An action needing a param the board can't ask for is neither offered nor
// sent: without it, it would only be refused or take a default.
func TestActionWithAParamTheBoardCantAsk(t *testing.T) {
	f := loadFixture(t, "mixed")
	f.Board.Columns[0].Rows[0].Actions = append(f.Board.Columns[0].Rows[0].Actions, "undo")
	m, api := apiModel(t, f, 200, 32)
	m.actions = append(m.actions, model.Action{
		Name: "undo", Label: "Undo", Group: model.GroupStatus, Key: "z", Nav: model.NavInPlace, Executes: "server",
		Params: []model.Param{{Name: "change", Kind: "change", Label: "the change to undo", Required: true}},
	})
	if m, cmd := pressCmd(t, m, "z"); cmd != nil || m.form != nil || len(api.acts) != 0 {
		t.Errorf("z: cmd %v, form %v, acts %+v", cmd != nil, m.form != nil, api.acts)
	}
	if bar := ansi.Strip(m.statusBar()); strings.Contains(bar, "undo") {
		t.Errorf("the status bar offers undo: %s", bar)
	}
	// A choice needing a param the board can't ask for makes the action
	// unusable too; one it can, doesn't.
	wait := m.actions[slices.IndexFunc(m.actions, func(a model.Action) bool { return a.Name == model.ActionWait })]
	if !usable(wait) {
		t.Error("wait, as the registry has it, isn't usable")
	}
	wait.Params = slices.Clone(wait.Params)
	wait.Params[2].Kind = "sketch"
	if usable(wait) {
		t.Error("wait, whose something else needs a sketch, is usable")
	}
}

func TestTimeOptions(t *testing.T) {
	saturday := time.Date(2026, 10, 3, 14, 30, 0, 0, time.UTC)
	sunday := time.Date(2026, 10, 4, 21, 0, 0, 0, time.UTC)
	labels := func(opts []option) []string {
		out := make([]string, 0, len(opts))
		for _, o := range opts {
			out = append(out, o.label+"="+o.until.Format("Mon 15:04"))
		}
		return out
	}
	if got := strings.Join(labels(timeOptions(saturday)), ", "); got != "in 1 hour=Sat 15:30, in 4 hours=Sat 18:30, tonight 20:00=Sat 20:00, tomorrow 09:00=Sun 09:00, Monday 09:00=Mon 09:00" {
		t.Errorf("Saturday afternoon: %s", got)
	}
	// Sunday night: no tonight, and tomorrow is Monday.
	if got := strings.Join(labels(timeOptions(sunday)), ", "); got != "in 1 hour=Sun 22:00, in 4 hours=Mon 01:00, tomorrow 09:00=Mon 09:00" {
		t.Errorf("Sunday night: %s", got)
	}
}

// A daemon without the registry still shows its board, without action
// keys, and the registry is asked for again.
func TestBoardWithoutTheRegistry(t *testing.T) {
	api := &fakeAPI{f: loadFixture(t, "mixed"), noRegistry: true}
	m := newModel(t.Context(), api, apps(&fakeTerminal{}), &fakeOpener{app: model.TerminalITerm2}, func() time.Time { return testNow })
	m = send(t, m, tea.WindowSizeMsg{Width: 120, Height: 32})
	m = send(t, m, m.fetchCmd()())
	if !m.haveData || m.fetchErr != "" || m.actions != nil {
		t.Fatalf("data %v, err %q, actions %v", m.haveData, m.fetchErr, m.actions)
	}
	if _, cmd := pressCmd(t, m, "p"); cmd != nil {
		t.Error("p acted without a registry")
	}
	api.noRegistry = false
	if m = send(t, m, m.fetchCmd()()); len(m.actions) == 0 {
		t.Error("the registry wasn't asked for again")
	}
}
