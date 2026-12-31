package tui

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// archivedAgents are archived agents, most recent first, as the daemon
// serves them: done with its session still open, session ended by you,
// dropped, process ended, and unread in a long folder (made-up names).
func archivedAgents() []model.Agent {
	agent := func(id, title, folder string, st model.State, how model.LeftHow, ago time.Duration, actions ...string) model.Agent {
		return model.Agent{
			ID: id, Title: title, TitleSource: model.TitleFromAITitle, Folder: folder, Cwd: "/Users/you/projects/" + folder,
			SessionID: "00000000-0000-4000-8000-" + strings.TrimPrefix(id, "a-"), Kind: model.KindInteractive,
			State: st, Activity: model.ActivityEnded, Detail: string(st), Display: model.DisplayFor(st, ""),
			Since: testNow.Add(-ago), Left: &model.Left{How: how, At: testNow.Add(-ago)}, CreatedAt: testNow.Add(-ago - 48*time.Hour),
			Actions: append([]string{model.ActionPark, model.ActionWait}, append(actions, model.ActionEdit)...),
		}
	}
	open := agent("a-00000000000a", "fix token refresh race", "atlas", model.StateDone, model.LeftMarkedDone, 14*time.Minute,
		model.ActionResume, model.ActionDrop)
	open.Activity, open.Because, open.PID, open.TTY, open.Terminal = model.ActivityNeedsYou, model.BecauseTurnDone, 4002, "/dev/ttys002", model.TerminalITerm2
	unread := agent("a-00000000000e", "why does the token refresh flake on CI", "atlas-platform-services", model.StateEnded, model.LeftProcessEnded, 12*24*time.Hour,
		model.ActionDone, model.ActionDrop)
	unread.Unread = true
	return []model.Agent{
		open,
		agent("a-00000000000b", "meters: each card's context", "attn", model.StateDone, model.LeftEndedSession, 2*time.Hour, model.ActionDrop),
		agent("a-00000000000c", "bump protos in every downstream repo", "protos", model.StateDropped, model.LeftDropped, 3*24*time.Hour, model.ActionDone),
		agent("a-00000000000d", "nightly import of the bookmark archive", "curio", model.StateEnded, model.LeftProcessEnded, 6*24*time.Hour,
			model.ActionDone, model.ActionDrop),
		unread,
	}
}

// archivedModel is the board at w×h with its Archived view open on
// archivedAgents and every read its opening made answered.
func archivedModel(t *testing.T, w, h int) (Model, *fakeAPI) {
	t.Helper()
	return archivedModelOf(t, archivedAgents(), w, h)
}

// archivedModelOf is archivedModel on agents.
func archivedModelOf(t *testing.T, agents []model.Agent, w, h int) (Model, *fakeAPI) {
	t.Helper()
	m, api := apiModel(t, cardFixture(t), w, h)
	api.archived = agents
	m, cmd := pressCmd(t, m, "a")
	return settle(t, m, cmd), api
}

// shortTitled is archivedAgents with short titles, one with a wide rune.
func shortTitled() []model.Agent {
	agents := archivedAgents()
	for i, title := range []string{"fix login", "meters", "bump protos", "nightly 导入", "flaky CI"} {
		agents[i].Title = title
	}
	return agents
}

// labelWide is archivedAgents narrower than the table's labels: titles and
// folders shorter than AGENT and FOLDER, from a daemon that doesn't say how
// each left, so the state shows, shorter than HOW IT LEFT.
func labelWide() []model.Agent {
	agents := archivedAgents()
	for i, title := range []string{"ci", "x", "fix", "ok", "lint"} {
		agents[i].Title, agents[i].Folder, agents[i].Left = title, "a", nil
	}
	return agents
}

// lastColumnAt is the cell where label last starts in a frame's line.
func lastColumnAt(line, label string) int {
	before, _, ok := strings.CutLast(line, label)
	if !ok {
		return -1
	}
	return ansi.StringWidth(before)
}

// columnAt is the cell where label starts in a frame's line.
func columnAt(line, label string) int {
	before, _, ok := strings.Cut(line, label)
	if !ok {
		return -1
	}
	return ansi.StringWidth(before)
}

// archivedHeader is the line of the Archived table's labels in m's frame.
func archivedHeader(t *testing.T, m Model) string {
	t.Helper()
	for line := range strings.SplitSeq(ansi.Strip(m.View().Content), "\n") {
		if strings.Contains(line, "LEFT") && strings.Contains(line, howLabel) {
			return line
		}
	}
	t.Fatalf("no header:\n%s", ansi.Strip(m.View().Content))
	return ""
}

// typeText types text into the search one key at a time, answering each
// fetch.
func typeText(t *testing.T, m Model, text string) Model {
	t.Helper()
	for _, r := range text {
		var cmd tea.Cmd
		m, cmd = pressCmd(t, m, string(r))
		m = settle(t, m, cmd)
	}
	return m
}

func archivedTitles(m Model) []string {
	out := make([]string, 0, len(m.archived.list.Agents))
	for _, a := range m.archived.list.Agents {
		out = append(out, a.Title)
	}
	return out
}

func archivedSelectedTitle(m Model) string {
	a, _ := m.archivedSelected()
	return a.Title
}

// a opens the Archived view one level in: its path in the location bar,
// the archived count, the agents most recent first, and the way back in the
// status bar. Esc and q return to the board. o opens no view; it opens an
// agent in a tab.
func TestArchivedOpensAndCloses(t *testing.T) {
	if next, _ := boardModel(t, cardFixture(t), 120, 32).Update(key("o")); next.(Model).archived.open {
		t.Error("o opened the Archived view")
	}
	m, api := archivedModel(t, 120, 32)
	if !m.archived.open || !m.archived.have || len(m.archived.list.Agents) != 5 || archivedSelectedTitle(m) != "fix token refresh race" {
		t.Fatalf("archived %+v", m.archived)
	}
	if !slices.Equal(api.searches, []string{""}) {
		t.Errorf("searches %q", api.searches)
	}
	plain := ansi.Strip(m.View().Content)
	for _, want := range []string{" ── board › archived ─", "╭─ archived (5) ─", "/  search", "LEFT", "HOW IT LEFT",
		"14m ago", "you marked it done · session still open", "you ended its session", "you dropped it", "its process ended",
		"u  back to the board", "esc  board ←"} {
		if !strings.Contains(plain, want) {
			t.Errorf("lacks %q:\n%s", want, plain)
		}
	}
	m = press(t, m, "j", "j", "G")
	if archivedSelectedTitle(m) != "why does the token refresh flake on CI" {
		t.Errorf("G went to %q", archivedSelectedTitle(m))
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "u  how to pick it up") {
		t.Errorf("an ended agent's u:\n%s", ansi.Strip(m.View().Content))
	}
	if m = press(t, m, "esc"); m.archived.open || m.open.id != "" {
		t.Errorf("esc left it open: %+v", m.archived)
	}
	m, _ = archivedModel(t, 120, 32)
	if m = press(t, m, "q"); m.archived.open {
		t.Error("q left it open")
	}
	if _, cmd := m.Update(key("q")); cmd == nil {
		t.Error("q on the board doesn't quit")
	}
}

// / searches as you type: each key fetches the view, the first match
// selected; Enter keeps the search, Esc clears it, a second Esc returns to
// the board.
func TestArchivedSearch(t *testing.T) {
	m, api := archivedModel(t, 120, 32)
	m = press(t, m, "j", "/")
	if !m.archived.search.typing {
		t.Fatal("/ didn't start a search")
	}
	m = typeText(t, m, "token")
	if got := api.searches[len(api.searches)-1]; got != "token" || len(api.searches) != 6 {
		t.Errorf("searches %q", api.searches)
	}
	if !slices.Equal(archivedTitles(m), []string{"fix token refresh race", "why does the token refresh flake on CI"}) || archivedSelectedTitle(m) != "fix token refresh race" {
		t.Errorf("found %q, on %q", archivedTitles(m), archivedSelectedTitle(m))
	}
	if bar := ansi.Strip(m.statusBar()); !strings.HasPrefix(bar, " /token"+endCursor) || !strings.HasSuffix(bar, "2 of 5 off the board match   enter keep · esc clear ") ||
		ruleWords(m) != "board › archived" || locationWords(m) != "" {
		t.Errorf("while typing: %q, the rule %q, the location bar %q", bar, ruleWords(m), locationWords(m))
	}
	m = send(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	if archivedSelectedTitle(m) != "why does the token refresh flake on CI" {
		t.Errorf("down while typing went to %q", archivedSelectedTitle(m))
	}
	m, cmd := pressCmd(t, m, "backspace")
	if m = settle(t, m, cmd); m.archived.search.words() != "toke" {
		t.Errorf("after backspace: %q", m.archived.search.words())
	}
	m = press(t, m, "enter")
	if m.archived.search.typing || m.archived.search.words() != "toke" {
		t.Fatalf("enter: typing %v, search %q", m.archived.search.typing, m.archived.search.words())
	}
	if ruleWords(m) != "board › archived" || locationWords(m) != "/toke" || !strings.Contains(ansi.Strip(m.View().Content), "╭─ archived (2 of 5) ─") || !strings.Contains(statusWords(m), "/ edit esc clear") {
		t.Errorf("a kept search: %q, the status bar %q", locationWords(m), statusWords(m))
	}
	// u, j and the other keys act on the list again.
	if m = press(t, m, "k"); archivedSelectedTitle(m) != "fix token refresh race" {
		t.Errorf("k went to %q", archivedSelectedTitle(m))
	}
	m, cmd = pressCmd(t, m, "esc")
	if m = settle(t, m, cmd); !m.archived.open || m.archived.search.on() || len(m.archived.list.Agents) != 5 || archivedSelectedTitle(m) != "fix token refresh race" {
		t.Errorf("esc with a search: open %v, search %q, %d agents, on %q", m.archived.open, m.archived.search.words(), len(m.archived.list.Agents), archivedSelectedTitle(m))
	}
	if m = press(t, m, "esc"); m.archived.open {
		t.Error("a second esc left it open")
	}

	// Esc while typing clears the search; nothing found says so.
	m, _ = archivedModel(t, 120, 32)
	m = typeText(t, press(t, m, "/"), "zzz")
	if plain := ansi.Strip(m.View().Content); !strings.Contains(plain, "nothing archived matches “zzz”") {
		t.Errorf("nothing found:\n%s", plain)
	}
	m, cmd = pressCmd(t, m, "esc")
	if m = settle(t, m, cmd); m.archived.search.typing || m.archived.search.on() || len(m.archived.list.Agents) != 5 {
		t.Errorf("esc while typing: typing %v, search %q", m.archived.search.typing, m.archived.search.words())
	}

	// A paste types into the search, on one line.
	m = press(t, m, "/")
	next, cmd := m.Update(tea.PasteMsg{Content: "bump\nprotos"})
	if m = settle(t, next.(Model), cmd); m.archived.search.words() != "bump protos" {
		t.Errorf("pasted %q", m.archived.search.words())
	}
}

// The search box is a text field: moving its cursor fetches nothing, and
// typing at the cursor searches for the words as they then read.
func TestArchivedSearchCursor(t *testing.T) {
	m, api := archivedModel(t, 100, 24)
	m = typeText(t, press(t, m, "/"), "token race")
	m = press(t, m, "alt+b")
	golden(t, "archived_search_mid_100x24", m)
	fetched := len(api.searches)
	if m = press(t, m, "left", "left", "left", "right"); len(api.searches) != fetched || at(m.archived.search.box) != "toke|n race" {
		t.Errorf("moving: %q, %d fetches", at(m.archived.search.box), len(api.searches)-fetched)
	}
	m, cmd := pressCmd(t, m, "backspace")
	if m = settle(t, m, cmd); api.searches[len(api.searches)-1] != "tokn race" || len(archivedTitles(m)) != 0 {
		t.Errorf("searched %q, found %q", api.searches[len(api.searches)-1], archivedTitles(m))
	}
	m = typeText(t, m, "e")
	if got := api.searches[len(api.searches)-1]; got != "token race" || !slices.Equal(archivedTitles(m), []string{"fix token refresh race"}) {
		t.Errorf("searched %q, found %q", got, archivedTitles(m))
	}
}

// Opening the view and typing a search fetch only the Archived view, one
// fetch at a time: a key typed during a fetch queues exactly one more.
func TestArchivedSearchFetchesTheViewAlone(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	api.archived = archivedAgents()
	boards := api.fetches
	m, cmd := pressCmd(t, m, "a")
	m = press(t, settle(t, m, cmd), "/")
	m, first := pressCmd(t, m, "b")
	m, second := pressCmd(t, m, "u")
	if first == nil || second != nil {
		t.Fatalf("two keys: a fetch for each? %v, %v; want one in flight", first != nil, second != nil)
	}
	next, cmd := m.Update(first())
	m = settle(t, next.(Model), cmd)
	if !slices.Equal(api.searches, []string{"", "b", "bu"}) || api.fetches != boards {
		t.Errorf("searches %q, and the board fetched %d times", api.searches, api.fetches-boards)
	}
	if !slices.Equal(archivedTitles(m), []string{"bump protos in every downstream repo"}) || m.archivedFetching || m.archivedAgain {
		t.Errorf("found %q, fetching %v, again %v", archivedTitles(m), m.archivedFetching, m.archivedAgain)
	}
}

// A fetch for a search since typed over is ignored: the list always
// matches the shown search.
func TestArchivedIgnoresAStaleSearch(t *testing.T) {
	m, _ := archivedModel(t, 120, 32)
	m.archived.search.box = newField("protos", maxSearchRunes)
	m.onArchived(archivedMsg{search: "prot", list: model.Archived{Agents: archivedAgents()[:1]}})
	if len(m.archived.list.Agents) != 5 {
		t.Errorf("took a stale list: %q", archivedTitles(m))
	}
}

// u restores an agent: one with an open session returns to the board,
// active and selected; one whose process ended shows how to pick it up.
func TestArchivedBringsBack(t *testing.T) {
	m, api := archivedModel(t, 120, 32)
	open := m.archived.list.Agents[0]
	back := open
	back.State, back.Intent, back.Left = model.StateNeedsYou, model.IntentActive, nil
	back.Display = model.DisplayFor(model.StateNeedsYou, model.BecauseTurnDone)
	api.result = model.ActionResult{Agent: back, Change: 9}
	m, cmd := pressCmd(t, m, "u")
	m = run(t, m, cmd)
	if len(api.acts) != 1 || api.acts[0].action != model.ActionResume || api.acts[0].id != open.ID {
		t.Fatalf("acts %+v", api.acts)
	}
	if m.selID != open.ID || len(m.toasts) != 1 || m.toasts[0].text != "“fix token refresh race” is back on the board: needs you" {
		t.Errorf("selected %q on the board, toasts %+v", m.selID, m.toasts)
	}

	// A failed refresh says so, over the list it had.
	m.onArchived(archivedMsg{err: errors.New("database is locked")})
	if plain := ansi.Strip(m.View().Content); !strings.Contains(plain, "attn couldn't refresh the archived agents: database is locked; they show as last read") || !strings.Contains(plain, "you dropped it") {
		t.Errorf("a failed refresh:\n%s", plain)
	}

	m = press(t, m, "j", "j", "j")
	if a, _ := m.archivedSelected(); a.Title != "nightly import of the bookmark archive" {
		t.Fatalf("on %q", a.Title)
	}
	if m, cmd = pressCmd(t, m, "u"); cmd != nil || m.pickUp == nil || len(api.acts) != 1 {
		t.Fatalf("u on an ended agent: cmd %v, pick-up %v, acts %+v", cmd != nil, m.pickUp != nil, api.acts)
	}
	plain := ansi.Strip(m.View().Content)
	for _, want := range []string{"Pick up  nightly import of the bookmark archive", "Its process ended 6d ago", "attn can't start Claude here",
		"cd /Users/you/projects/curio", "claude --resume 00000000-0000-4000-8000-00000000000d"} {
		if !strings.Contains(plain, want) {
			t.Errorf("the pick-up lacks %q:\n%s", want, plain)
		}
	}
	if m, cmd = pressCmd(t, m, "p"); cmd != nil || m.pickUp == nil {
		t.Error("p acted under the pick-up")
	}
	if m = press(t, m, "esc"); m.pickUp != nil || !m.archived.open {
		t.Errorf("esc: pick-up %v, archived %v", m.pickUp != nil, m.archived.open)
	}
}

// endedNow is a once its process has ended, as the daemon has it: no pid,
// no resume, and a newer last conversation than the board's.
func endedNow(a model.Agent) model.Agent {
	a.Activity, a.Because, a.PID, a.TTY, a.Terminal = model.ActivityEnded, "", 0, "", ""
	a.SessionID = "00000000-0000-4000-8000-0000000000aa"
	a.Actions = slices.DeleteFunc(slices.Clone(a.Actions), func(s string) bool { return s == model.ActionResume })
	return a
}

// refusedEnded is the daemon's refusal to resume an agent whose process
// has ended.
var refusedEnded = &client.APIError{Status: http.StatusConflict, Problem: model.Problem{
	Type: model.ProblemProcessEnded, Detail: "its process has ended, and attn can't start Claude here; to pick it up, run this in a terminal: cd …",
}}

// A u racing the process ending (seen by the daemon, not yet the board)
// gets a refusal, which opens the pick-up panel with whole commands instead
// of a toast and refetches; the panel then shows the daemon's conversation.
// Other refusals are still toasts.
func TestResumeRefusedOnceTheProcessEnded(t *testing.T) {
	m, api := archivedModel(t, 120, 32)
	api.err = refusedEnded
	fetches := api.fetches
	m, cmd := pressCmd(t, m, "u")
	if cmd == nil || m.pickUp != nil {
		t.Fatalf("u on a live agent: cmd %v, pick-up %v", cmd != nil, m.pickUp != nil)
	}
	next, refetch := m.Update(cmd())
	m = next.(Model)
	if m.pickUp == nil || m.pickUp.ID != "a-00000000000a" || m.pickUp.Activity != model.ActivityEnded || len(m.toasts) != 0 {
		t.Fatalf("pick-up %+v, toasts %+v", m.pickUp, m.toasts)
	}
	api.archived[0] = endedNow(api.archived[0])
	m = settle(t, m, refetch)
	if api.fetches != fetches+1 {
		t.Errorf("refetched %d times, want once", api.fetches-fetches)
	}
	plain := ansi.Strip(m.View().Content)
	for _, want := range []string{"You marked it done 14m ago, and its process has ended", "cd /Users/you/projects/atlas",
		"claude --resume 00000000-0000-4000-8000-0000000000aa"} {
		if !strings.Contains(plain, want) {
			t.Errorf("the pick-up lacks %q:\n%s", want, plain)
		}
	}

	m = press(t, m, "esc")
	api.err = &client.APIError{Status: http.StatusNotFound, Problem: model.Problem{Type: "urn:attn:problem:not-found", Detail: "no agent a-00000000000b"}}
	m, cmd = pressCmd(t, press(t, m, "j"), "p")
	if m = run(t, m, cmd); m.pickUp != nil || len(m.toasts) != 1 || m.toasts[0].text != "park “meters: each card's context”: no agent a-00000000000b" {
		t.Errorf("another refusal: pick-up %v, toasts %+v", m.pickUp != nil, m.toasts)
	}
}

// A refusal arriving after you moved on or opened something over the agent
// opens no panel: a toast says u now shows how to pick it up, which it does
// once the refetch has the agent ended.
func TestResumeRefusedOnceYouMovedOn(t *testing.T) {
	tests := []struct {
		name string
		keys []string // pressed after u, before the refusal arrives
		back []string // what closes it again
	}{
		{"the keys open", []string{"?"}, []string{"esc"}},
		{"a form open", []string{"w"}, []string{"esc"}},
		{"the editor open", []string{"e"}, []string{"esc"}},
		{"another agent opened", []string{"j", "d"}, []string{"esc", "k"}},
		{"another agent selected", []string{"j"}, []string{"k"}},
		{"back on the board", []string{"esc"}, []string{"a"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, api := archivedModel(t, 120, 32)
			api.err = refusedEnded
			m, cmd := pressCmd(t, m, "u")
			for _, k := range tt.keys {
				var c tea.Cmd
				m, c = pressCmd(t, m, k)
				m = settle(t, m, c)
			}
			api.archived[0] = endedNow(api.archived[0])
			if m = settle(t, m, cmd); m.pickUp != nil || len(m.toasts) != 1 ||
				m.toasts[0].text != "resume “fix token refresh race”: its process has ended; u shows how to pick it up" || m.toasts[0].kind != toastErr {
				t.Fatalf("pick-up %v, toasts %+v", m.pickUp != nil, m.toasts)
			}
			for _, k := range tt.back {
				var c tea.Cmd
				m, c = pressCmd(t, m, k)
				m = settle(t, m, c)
			}
			if a, ok := m.archivedSelected(); !ok || a.ID != "a-00000000000a" || m.open.id != "" {
				t.Fatalf("back on %q, open %q", a.Title, m.open.id)
			}
			if m = press(t, m, "u"); m.pickUp == nil || m.pickUp.SessionID != "00000000-0000-4000-8000-0000000000aa" {
				t.Errorf("u once the board knows: %+v", m.pickUp)
			}
		})
	}
}

// The pick-up panel follows its agent across refetches, and closes once its
// process lives again by other means.
func TestPickUpFollowsTheAgent(t *testing.T) {
	m, api := archivedModel(t, 120, 32)
	m = press(t, m, "j", "j", "j")
	if m = press(t, m, "u"); m.pickUp == nil || m.pickUp.ID != "a-00000000000d" {
		t.Fatalf("pick-up %+v", m.pickUp)
	}
	api.archived[3].SessionID = "00000000-0000-4000-8000-0000000000dd"
	m = settle(t, m, m.requestFetch())
	if m.pickUp == nil || !strings.Contains(ansi.Strip(m.View().Content), "claude --resume 00000000-0000-4000-8000-0000000000dd") {
		t.Fatalf("after a refetch: %+v", m.pickUp)
	}
	back := &api.archived[3]
	back.Activity, back.PID, back.Actions = model.ActivityRunning, 4040, append(back.Actions, model.ActionResume)
	if m = settle(t, m, m.requestFetch()); m.pickUp != nil {
		t.Errorf("its process lives again, and the panel is open: %+v", m.pickUp)
	}
}

// The pick-up text says what you did and what follows; one without a
// resumable session has only its folder.
func TestPickUpText(t *testing.T) {
	a := archivedAgents()[1]
	if got := pickUpText(a, "Claude", testNow); !strings.HasPrefix(got, "You ended its session 2h ago. ") {
		t.Errorf("text %q", got)
	}
	done := archivedAgents()[0]
	done.Activity = model.ActivityEnded
	if got := pickUpText(done, "Claude", testNow); !strings.HasPrefix(got, "You marked it done 14m ago, and its process has ended since. ") {
		t.Errorf("text %q", got)
	}
	a.SessionID = ""
	if got := pickUpText(a, "Claude", testNow); got != "You ended its session 2h ago. It has no session attn can resume: this goes to its folder." {
		t.Errorf("without a session: %q", got)
	}
	m, _ := archivedModel(t, 120, 32)
	m.pickUp = &a
	if plain := ansi.Strip(m.View().Content); !strings.Contains(plain, "cd /Users/you/projects/attn") || strings.Contains(plain, "claude --resume") ||
		strings.Contains(plain, "▌   claude") {
		t.Errorf("the panel without a session:\n%s", plain)
	}
}

// A command too wide for the screen is cut on its one line, never wrapped
// (which would break it when copied); the panel says where to read it whole.
func TestPickUpNeverWrapsACommand(t *testing.T) {
	m, _ := archivedModel(t, 80, 24)
	a := archivedAgents()[3]
	a.Cwd = "/Users/you/projects/" + strings.Repeat("deeply-nested/", 6) + "curio"
	m.pickUp = &a
	plain := ansi.Strip(m.View().Content)
	line := ""
	for l := range strings.SplitSeq(plain, "\n") {
		if strings.Contains(l, "cd /Users/you/projects/") {
			line = l
		}
	}
	if !strings.Contains(line, "cd /Users/you/projects/deeply-nested/deeply-nested/") || !strings.Contains(line, "…") ||
		strings.Contains(plain, "deeply-nested/curio") {
		t.Errorf("the cd line %q:\n%s", line, plain)
	}
	if !strings.Contains(plain, "claude --resume 00000000-0000-4000-8000-00000000000d") ||
		!strings.Contains(plain, "Cut short to fit: attn agent show a-00000000000d") {
		t.Errorf("the pick-up:\n%s", plain)
	}
	a.Cwd = "/Users/you/projects/curio"
	if plain := ansi.Strip(m.View().Content); strings.Contains(plain, "Cut short") || !strings.Contains(plain, "cd /Users/you/projects/curio") {
		t.Errorf("a short folder:\n%s", plain)
	}

	// One without a session has only its folder, which the note says is whole.
	m, _ = archivedModel(t, 60, 24)
	a.Cwd, a.SessionID = "/Users/you/projects/"+strings.Repeat("deeply-nested/", 6)+"curio", ""
	m.pickUp = &a
	plain = strings.Join(strings.Fields(strings.NewReplacer("▌", "", "│", "").Replace(ansi.Strip(m.View().Content))), " ")
	if !strings.Contains(plain, "attn agent show a-00000000000d has its folder whole.") || strings.Contains(plain, "and session") ||
		strings.Contains(plain, "claude --resume") || strings.Contains(plain, "&& claude") {
		t.Errorf("cut short without a session:\n%s", ansi.Strip(m.View().Content))
	}
}

// u on the board also shows how to pick up an agent whose process ended
// (here without you ending it); the same agent continues there once you do.
func TestPickUpFromTheBoard(t *testing.T) {
	f := cardFixture(t)
	exited := &f.Board.Columns[0].Rows[2] // nightly import, failed
	exited.Activity, exited.Because = model.ActivityEnded, model.BecauseExited
	exited.Detail, exited.Display = "ended · its terminal closed, or it was stopped", model.DisplayFor(model.StateNeedsYou, model.BecauseExited)
	m := press(t, boardModel(t, f, 120, 32), "j", "j")
	if a, _ := m.selected(); a.ID != exited.ID {
		t.Fatalf("on %q", a.Title)
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "u  how to pick it up") {
		t.Errorf("the hint:\n%s", ansi.Strip(m.View().Content))
	}
	if m = press(t, m, "u"); m.pickUp == nil || m.pickUp.ID != exited.ID {
		t.Errorf("u on the board: %+v", m.pickUp)
	}
	if got := pickUpText(*m.pickUp, "Claude", testNow); !strings.HasPrefix(got, "Its process has ended. ") || !strings.HasSuffix(got, "and the same agent goes on as its conversation resumes.") {
		t.Errorf("on the board: %q", got)
	}
}

// d opens an agent from the Archived view one level further in: back leads
// to Archived, [ and ] step through it, and Esc returns with it selected.
func TestArchivedOpensAnAgent(t *testing.T) {
	m, _ := archivedModel(t, 120, 32)
	m, cmd := pressCmd(t, press(t, m, "j"), "d")
	m = settle(t, m, cmd)
	if m.open.id != "a-00000000000b" || !m.open.have {
		t.Fatalf("open %+v", m.open)
	}
	plain := ansi.Strip(m.View().Content)
	if !strings.Contains(plain, " ── board › archived › agent  meters: each card's context ─") ||
		!strings.Contains(plain, "agent 2 of 5 archived") || !strings.Contains(plain, "esc  archived ←") {
		t.Errorf("the agent's view:\n%s", plain)
	}
	m, cmd = pressCmd(t, m, "]")
	if m = settle(t, m, cmd); m.open.id != "a-00000000000c" {
		t.Errorf("] opened %s", m.open.id)
	}
	if m = press(t, m, "esc"); m.open.id != "" || !m.archived.open || archivedSelectedTitle(m) != "bump protos in every downstream repo" {
		t.Errorf("after esc: open %q, archived %v, on %q", m.open.id, m.archived.open, archivedSelectedTitle(m))
	}
}

// A long list scrolls with the selection, saying how many rows are
// above and below.
func TestArchivedScrolls(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 80, 16)
	for i := range 30 {
		a := archivedAgents()[3]
		a.ID, a.Title = "a-"+strings.Repeat("0", 10)+string(rune('a'+i/26))+string(rune('a'+i%26)), "agent "+string(rune('a'+i))
		a.Left.At = testNow.Add(-time.Duration(i) * time.Hour)
		api.archived = append(api.archived, a)
	}
	m, cmd := pressCmd(t, m, "a")
	m = settle(t, m, cmd)
	for range 20 {
		m = press(t, m, "j")
	}
	plain := ansi.Strip(m.View().Content)
	if !strings.Contains(plain, "▲") || !strings.Contains(plain, "▼") || !strings.Contains(plain, "agent u") {
		t.Errorf("scrolled to the 21st:\n%s", plain)
	}
}

// The table's columns are the component's: the title first, how it left
// second (its glyph in its state's color), then the folder and how long
// ago; each as wide as what it holds, the title up to 48 cells; on a narrow
// screen how long ago goes first, then the folder, how it left staying
// whole and the title cut with … to fit. Every line is as wide as the
// window, and rows align in cells, wide runes included.
func TestArchivedColumnsSitByTheTitle(t *testing.T) {
	const h = 24
	for _, tt := range []struct {
		name         string
		agents       []model.Agent
		w            int
		left, folder bool
	}{
		{"long titles at 200", archivedAgents(), 200, true, true},
		{"long titles at 120", archivedAgents(), 120, true, true},
		{"long titles at 100", archivedAgents(), 100, false, true},
		{"long titles at 80", archivedAgents(), 80, false, false},
		{"long titles at 60", archivedAgents(), 60, false, false},
		{"short titles at 120", shortTitled(), 120, true, true},
		{"short titles at 60", shortTitled(), 60, false, false},
		{"labels the widest at 120", labelWide(), 120, true, true},
		{"labels the widest at 60", labelWide(), 60, true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, _ := archivedModelOf(t, tt.agents, tt.w, h)
			lines := strings.Split(ansi.Strip(m.View().Content), "\n")
			if len(lines) != h {
				t.Errorf("%d lines, want %d", len(lines), h)
			}
			for i, l := range lines {
				if n := ansi.StringWidth(l); n != tt.w {
					t.Errorf("line %d is %d cells, want %d", i+1, n, tt.w)
				}
			}
			header := archivedHeader(t, m)
			titleAt, howAt := columnAt(header, titleLabel), columnAt(header, howLabel)
			folderAt, leftAt := columnAt(header, folderLabel), lastColumnAt(header, "   "+leftLabel)
			if titleAt != 4 || howAt <= titleAt || (folderAt >= 0) != tt.folder || (leftAt >= 0) != tt.left {
				t.Fatalf("TITLE at %d, HOW IT LEFT at %d, FOLDER at %d, LEFT at %d:\n%s", titleAt, howAt, folderAt, leftAt, header)
			}
			row := slices.Index(lines, header) + 1
			for i, a := range tt.agents {
				line := lines[row+i]
				title := strings.TrimSpace(strings.TrimPrefix(ansi.Cut(line, titleAt, howAt), "▌"))
				if !cellShows(title, ansi.Truncate(a.Title, maxTitleWidth, "…"), howAt-titleAt-tableGap) {
					t.Errorf("row %d's title is %q, want %q in %d cells:\n%s", i+1, title, a.Title, howAt-titleAt-tableGap, line)
				}
				if how := ansi.Cut(line, howAt, howAt+2); strings.TrimSpace(how) != a.Display.Glyph {
					t.Errorf("row %d's how it left begins %q, want its glyph %q:\n%s", i+1, how, a.Display.Glyph, line)
				}
			}
		})
	}
}

// During a search the columns keep the whole view's widths so they don't
// move as you type; a match beyond the view's agents widens them. Clearing
// the search fits them to the view again.
func TestArchivedColumnsStayPutAsYouSearch(t *testing.T) {
	m, _ := archivedModel(t, 160, 40)
	before := archivedHeader(t, m)
	m = press(t, m, "/")
	for _, text := range []string{"b", "bump", "bump protos"} {
		m = typeText(t, m, strings.TrimPrefix(text, m.archived.search.words()))
		if got := archivedHeader(t, m); got != before {
			t.Errorf("searching %q moved the columns:\n%s\nwant\n%s", text, got, before)
		}
	}
	if !slices.Equal(archivedTitles(m), []string{"bump protos in every downstream repo"}) {
		t.Fatalf("found %q", archivedTitles(m))
	}
	alone := m
	alone.archived.all = nil
	if archivedHeader(t, alone) == before {
		t.Fatalf("the matches alone would size the columns the same:\n%s", before)
	}

	long := archivedAgents()[2]
	long.Title = strings.Repeat("a long title ", 4)
	m = send(t, m, archivedMsg{search: "bump protos", list: model.Archived{View: "archived", Search: "bump protos", Total: 6, Matching: 1, Agents: []model.Agent{long}}})
	if header := archivedHeader(t, m); columnAt(header, howLabel)-columnAt(header, titleLabel) != maxTitleWidth+tableGap {
		t.Errorf("a match the view didn't hold: the title not %d cells wide:\n%s", maxTitleWidth, header)
	}
	m, cmd := pressCmd(t, press(t, m, "enter"), "esc")
	if m = settle(t, m, cmd); archivedHeader(t, m) != before {
		t.Errorf("after the search, the columns are\n%s\nwant\n%s", archivedHeader(t, m), before)
	}
}

// An unsearched fetch landing after a search began (a paste or typing
// ahead) still sizes the columns to the whole view, and they stay so once
// the search is cleared.
func TestArchivedColumnsFromAFetchThatLandsMidSearch(t *testing.T) {
	m, _ := archivedModel(t, 160, 40)
	want := archivedHeader(t, m)

	m, api := apiModel(t, cardFixture(t), 160, 40)
	api.archived = archivedAgents()
	m, opening := pressCmd(t, m, "a")
	m, cmd := pressCmd(t, press(t, m, "/"), "b")
	if cmd != nil {
		t.Fatal("the search fetched with the view's fetch in flight")
	}
	m = settle(t, m, opening)
	if !slices.Equal(api.searches, []string{"", "b"}) {
		t.Fatalf("searches %q", api.searches)
	}
	for _, text := range []string{"b", "bump protos"} {
		m = typeText(t, m, strings.TrimPrefix(text, m.archived.search.words()))
		if got := archivedHeader(t, m); got != want {
			t.Errorf("searching %q, the columns are\n%s\nwant\n%s", text, got, want)
		}
	}
	m, cmd = pressCmd(t, press(t, m, "enter"), "esc")
	if m = settle(t, m, cmd); archivedHeader(t, m) != want {
		t.Errorf("after the search, the columns are\n%s\nwant\n%s", archivedHeader(t, m), want)
	}
}

// The columns fit every agent, including those scrolled out of a short
// window, so they don't move as you scroll.
func TestArchivedColumnsFitRowsOutOfView(t *testing.T) {
	tall, _ := archivedModel(t, 120, 32)
	m, _ := archivedModel(t, 120, 10)
	if plain := ansi.Strip(m.View().Content); strings.Contains(plain, "atlas-platform") || !strings.Contains(plain, "more") {
		t.Fatalf("the widest folder's row is in view:\n%s", plain)
	}
	want := archivedHeader(t, tall)
	for _, k := range []string{"", "G", "g"} {
		if k != "" {
			m = press(t, m, k)
		}
		if got := archivedHeader(t, m); got != want {
			t.Errorf("after %q, the columns are\n%s\nwant\n%s", k, got, want)
		}
	}
}

// withCards gives five agents cards: a goal and done-when; a goal longer
// than its column; a done-when in wide runes; neither; a goal across line
// breaks (made-up words).
func withCards(agents []model.Agent) []model.Agent {
	cards := []struct{ goal, done string }{
		{"stop the 401s an hour into a session", "a day of CI without a 401"},
		{"show each card's context window as a gauge, and the account's usage in the header", ""},
		{"", "每个下游仓库都用上新的 protos"},
		{"", ""},
		{"find the flake\n\nand fix it", ""},
	}
	for i, c := range cards {
		agents[i].Goal, agents[i].DoneWhen = c.goal, c.done
	}
	return agents
}

// carded is shortTitled with cards; the short titles leave room for the
// goal from about 100 columns.
func carded() []model.Agent { return withCards(shortTitled()) }

// Goal and done-when are labeled columns after the folder, each only while
// some agent the view holds has one: each as wide as its longest, up to 40
// cells, longer ones cut (…); empty cells stay blank. On a narrower screen
// the done-when goes first, then the goal, before any other column; line
// breaks read as one space, and wide runes align.
func TestArchivedCardColumns(t *testing.T) {
	const h = 24
	for _, tt := range []struct {
		name       string
		agents     []model.Agent
		w          int
		goal, done bool
		// cells, when given, are each row's goal and done-when as shown.
		cells [][2]string
	}{
		{"short titles at 200", carded(), 200, true, true, [][2]string{
			{"stop the 401s an hour into a session", "a day of CI without a 401"},
			{"show each card's context window as a ga…", ""},
			{"", "每个下游仓库都用上新的 protos"},
			{"", ""},
			{"find the flake and fix it", ""},
		}},
		{"short titles at 160", carded(), 160, true, false, nil},
		{"short titles at 140", carded(), 140, false, false, nil},
		{"short titles at 120", carded(), 120, false, false, nil},
		{"short titles at 80", carded(), 80, false, false, nil},
		{"long titles at 200", withCards(archivedAgents()), 200, true, true, nil},
		{"long titles at 120", withCards(archivedAgents()), 120, false, false, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, _ := archivedModelOf(t, tt.agents, tt.w, h)
			lines := strings.Split(ansi.Strip(m.View().Content), "\n")
			for i, l := range lines {
				if n := ansi.StringWidth(l); n != tt.w {
					t.Errorf("line %d is %d cells, want %d", i+1, n, tt.w)
				}
			}
			header := archivedHeader(t, m)
			goalAt, doneAt := columnAt(header, goalLabel), columnAt(header, doneLabel)
			if (goalAt >= 0) != tt.goal || (doneAt >= 0) != tt.done {
				t.Fatalf("GOAL at %d and DONE WHEN at %d, want them shown: %v, %v\n%s", goalAt, doneAt, tt.goal, tt.done, header)
			}
			if !tt.goal {
				return
			}
			// width is a card column's: its widest text, at least its label, at
			// most 40 cells.
			width := func(label string, of func(model.Agent) string) int {
				w := len(label)
				for _, a := range tt.agents {
					w = max(w, ansi.StringWidth(collapseSpaces(of(a))))
				}
				return min(w, maxCardTextWidth)
			}
			goalW := width(goalLabel, func(a model.Agent) string { return a.Goal })
			doneW := width(doneLabel, func(a model.Agent) string { return a.DoneWhen })
			row := slices.Index(lines, header) + 1
			for i, a := range tt.agents {
				line := lines[row+i]
				got := [2]string{strings.TrimSpace(ansi.Cut(line, goalAt, goalAt+goalW)), ""}
				if tt.done {
					got[1] = strings.TrimSpace(ansi.Cut(line, doneAt, doneAt+doneW))
				}
				if tt.cells != nil && got != tt.cells[i] {
					t.Errorf("row %d's goal and done-when are %q, want %q:\n%s", i+1, got, tt.cells[i], line)
				}
				if !cellShows(got[0], collapseSpaces(a.Goal), goalW) {
					t.Errorf("row %d's goal holds %q, want %q:\n%s", i+1, got[0], a.Goal, line)
				}
			}
		})
	}
}

// cellShows reports whether cell shows text on one line in a w-cell column:
// whole if it fits, else as much of its start as fits before a closing ….
func cellShows(cell, text string, w int) bool {
	if ansi.StringWidth(text) <= w {
		return cell == text
	}
	start, cut := strings.CutSuffix(cell, "…")
	return cut && strings.HasPrefix(text, start) && ansi.StringWidth(cell) >= w-1
}

// Each column shows only when a row has content in it: without goals or
// done-whens the table is unchanged; either alone adds its own column after
// the folder, at least as wide as its label. Whitespace counts as nothing.
func TestArchivedCardColumnsOnlyWithText(t *testing.T) {
	tests := []struct {
		name       string
		goal, done string
		// after is the labels after HOW IT LEFT.
		after string
	}{
		{"nothing written", "", "", ""},
		{"spaces and line breaks", " \n\t ", "\n", ""},
		{"a goal alone", "ship it", "", goalLabel},
		{"a done-when alone", "", "CI green", doneLabel},
		{"both", "ok", "ok", goalLabel + " " + doneLabel},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agents := shortTitled()
			agents[3].Goal, agents[3].DoneWhen = tt.goal, tt.done
			m, _ := archivedModelOf(t, agents, 200, 24)
			header := archivedHeader(t, m)
			if _, after, _ := strings.Cut(strings.TrimRight(header, " │"), folderLabel); collapseSpaces(after) != strings.TrimSpace(tt.after+" "+leftLabel) {
				t.Errorf("after %s, the header has %q, want %q:\n%s", folderLabel, collapseSpaces(after), tt.after, header)
			}
			plain := ansi.Strip(m.View().Content)
			for _, text := range []string{tt.goal, tt.done} {
				if text = collapseSpaces(text); text != "" && !strings.Contains(plain, text) {
					t.Errorf("%q isn't shown:\n%s", text, plain)
				}
			}
		})
	}
	m, _ := archivedModel(t, 200, 50)
	if !strings.HasSuffix(collapseSpaces(strings.TrimRight(archivedHeader(t, m), " │")), folderLabel+" "+leftLabel) {
		t.Errorf("without cards, the header doesn't end with %s and %s:\n%s", folderLabel, leftLabel, archivedHeader(t, m))
	}
}

// As the window grows, the goal shows before the done-when and neither
// disappears again: while a row has a goal, the done-when shows only beside
// it (uncut, even if short); with no goals, done-whens show alone. No line
// is wider than the window.
func TestArchivedCardColumnsGiveWayInOrder(t *testing.T) {
	const h = 24
	shortDone := carded()
	for i := range shortDone {
		if shortDone[i].DoneWhen != "" {
			shortDone[i].DoneWhen = "CI green"
		}
	}
	doneAlone := carded()
	for i := range doneAlone {
		doneAlone[i].Goal = ""
	}
	for _, tt := range []struct {
		name   string
		agents []model.Agent
	}{
		{"short titles", carded()},
		{"long titles", withCards(archivedAgents())},
		{"short done-whens", shortDone},
		{"done-whens alone", doneAlone},
	} {
		t.Run(tt.name, func(t *testing.T) {
			hasGoal := slices.ContainsFunc(tt.agents, func(a model.Agent) bool { return a.Goal != "" })
			m, _ := archivedModelOf(t, tt.agents, narrowWidth, h)
			var goalWas, doneWas bool
			for w := narrowWidth; w <= 240; w++ {
				m = send(t, m, tea.WindowSizeMsg{Width: w, Height: h})
				for i, l := range strings.Split(ansi.Strip(m.View().Content), "\n") {
					if n := ansi.StringWidth(l); n > w {
						t.Fatalf("at %d, line %d is %d cells", w, i+1, n)
					}
				}
				header := archivedHeader(t, m)
				goal, done := columnAt(header, goalLabel) >= 0, columnAt(header, doneLabel) >= 0
				if hasGoal && done && !goal {
					t.Fatalf("at %d, DONE WHEN without GOAL:\n%s", w, header)
				}
				if goalWas && !goal || doneWas && !done {
					t.Fatalf("at %d, a column shown one cell narrower gave way:\n%s", w, header)
				}
				goalWas, doneWas = goal, done
			}
			if goalWas != hasGoal || !doneWas {
				t.Errorf("at 240, GOAL shown: %v, DONE WHEN shown: %v", goalWas, doneWas)
			}
		})
	}
}

// / finds an agent by a word of its goal or done-when, as the daemon
// matches, and the columns stay put: they are the whole view's, though the
// matches lack them.
func TestArchivedSearchFindsTheCard(t *testing.T) {
	for _, tt := range []struct {
		search string
		want   []string
	}{
		{"401S", []string{"fix login"}},
		{"without", []string{"fix login"}},
		{"gauge", []string{"meters"}},
		{"仓库", []string{"bump protos"}},
		{"flake fix", []string{"flaky CI"}},
		{"gauge 401s", nil},
	} {
		t.Run(tt.search, func(t *testing.T) {
			m, _ := archivedModelOf(t, carded(), 200, 50)
			before := archivedHeader(t, m)
			m = typeText(t, press(t, m, "/"), tt.search)
			if got := archivedTitles(m); !slices.Equal(got, tt.want) {
				t.Errorf("found %q, want %q", got, tt.want)
			}
			if len(tt.want) > 0 && archivedHeader(t, m) != before {
				t.Errorf("the columns moved:\n%s\nwant\n%s", archivedHeader(t, m), before)
			}
		})
	}
}

// saidArchived is Archived at w×h on carded agents, searched for "comma",
// which one agent's goal has and two others' conversations: "bump protos" in
// the one it was last in, "nightly 导入" in one before.
func saidArchived(t *testing.T, w, h int) (Model, *fakeAPI) {
	t.Helper()
	agents := carded()
	agents[0].Goal = "a comma after every field"
	m, api := archivedModelOf(t, agents, w, h)
	current, earlier := agents[2], agents[3]
	api.saidFor, api.said = "comma", map[string]model.SaidLine{
		current.ID: saidAt(current.SessionID, "", "300.0", model.RecordPrompt, "…the generated files put a comma after the last field, which protoc 28 refuses"),
		earlier.ID: saidAt(sessionB, "", "400.0", model.RecordText, "each row ends in a comma, so the importer reads one column too many"),
	}
	api.conversations = map[string]model.Conversations{earlier.ID: conversations(earlier.ID)}
	api.transcripts = map[string][]model.Record{transcriptKey(current.ID, ""): transcriptRecords(), transcriptKey(earlier.ID, sessionB): transcriptRecords()[:4]}
	return switchBy(t, typeText(t, press(t, m, "/"), "comma"), "enter"), api
}

// / finds an agent by what was said in its conversations too, in its place
// among the rest. While one was found by that alone, SAID shows the line found,
// the words marked, in place of GOAL and DONE WHEN, which come back with a
// search that finds none so.
func TestArchivedSearchFindsWhatWasSaid(t *testing.T) {
	m, api := saidArchived(t, 200, 50)
	if got := archivedTitles(m); !slices.Equal(got, []string{"fix login", "bump protos", "nightly 导入"}) {
		t.Errorf("found %q", got)
	}
	header := strings.Join(strings.Fields(strings.Trim(archivedHeader(t, m), " │")), " ")
	if screen := stripped(m); header != "TITLE HOW IT LEFT FOLDER SAID LEFT" || !strings.Contains(screen, "archived (3 of 5)") ||
		!strings.Contains(screen, "…the generated files put a comma after") || strings.Contains(screen, "a comma after every field") {
		t.Errorf("the columns %q\n%s", header, screen)
	}
	if s := styleAt(t, m, "comma after"); !sameColor(s.Fg, m.pal.accent) {
		t.Errorf("the word isn't marked: %v", s.Fg)
	}
	if m = switchBy(t, m, "esc"); !strings.Contains(archivedHeader(t, m), goalLabel) || strings.Contains(archivedHeader(t, m), saidLabel) {
		t.Errorf("with no search: %q", archivedHeader(t, m))
	}
	m = typeText(t, press(t, m, "/"), "after every")
	if !strings.Contains(archivedHeader(t, m), goalLabel) || len(api.searches) == 0 {
		t.Errorf("found by a goal: %q", archivedHeader(t, m))
	}
}

// t on an agent found by what was said opens its transcript at the message, in
// the conversation that holds it; Enter, d and t on the others do as ever.
func TestArchivedOpensWhereItWasSaid(t *testing.T) {
	m, api := saidArchived(t, 120, 32)
	open := func(keys ...string) Model { return switchBy(t, m, keys...) }
	at := open("j", "t")
	if r, _ := at.open.transcript.selected(); at.open.tab != tabTranscript || at.open.drilled() || r.ID != "300.0" || at.open.transcript.following {
		t.Errorf("t: tab %d, on %q", at.open.tab, r.ID)
	}
	if back := switchBy(t, at, "esc"); !back.archived.open || back.archived.search.words() != "comma" || back.archived.table.row != 1 {
		t.Errorf("Esc: %q, row %d", back.archived.search.words(), back.archived.table.row)
	}
	at = open("j", "j", "t")
	if r, _ := at.open.drill.selected(); at.open.drill.session != sessionB || r.ID != "400.0" || !strings.HasPrefix(ruleWords(at), "board › archived › agent › conversation 4c1e2f3a") {
		t.Errorf("t on an earlier conversation: %+v, the rule %q", at.open.drill, ruleWords(at))
	}
	asked := len(api.transcriptQueries)
	if at = open("j", "d"); at.open.tab != tabOverview || at.open.drilled() {
		t.Errorf("d: tab %d", at.open.tab)
	}
	if at = open("t"); at.open.tab != tabTranscript || at.open.transcript.at.record != "" || at.open.transcript.find.search.on() || api.transcriptQueries[asked].At != "" {
		t.Errorf("t on one found by its goal: at %q, %+v", at.open.transcript.at.record, at.open.transcript.find)
	}
}

// What a search of Archived couldn't read is said under the rows, or under that
// nothing matches; nothing is said without a search.
func TestArchivedSaysWhatItDidNotSearch(t *testing.T) {
	const note = "conversations aren't searched: config.yaml says search: off"
	for _, words := range []string{"token", "zebra"} {
		m, api := archivedModel(t, 120, 32)
		api.archivedNote = model.SearchNote(model.SearchTurnedOff, "")
		if m = typeText(t, press(t, m, "/"), words); !strings.Contains(stripped(m), note) {
			t.Errorf("%q lacks the note:\n%s", words, stripped(m))
		}
		if m = switchBy(t, m, "enter", "esc"); strings.Contains(stripped(m), note) {
			t.Errorf("said without a search:\n%s", stripped(m))
		}
	}
}

// Scroll positions clamp when the window grows: the agent view scrolls back
// at once with k; the keys follow their selection
// (TestHelpScrollsWithTheSelection).
func TestScrollsClampOnResize(t *testing.T) {
	m, _ := openModel(t, cardFixture(t), 80, 16, 0, 1)
	for range m.maxScroll() + 3 {
		m = press(t, m, "j")
	}
	if m.open.scroll == 0 {
		t.Fatal("the view didn't scroll")
	}
	if m = send(t, m, tea.WindowSizeMsg{Width: 200, Height: 50}); m.open.scroll != m.maxScroll() {
		t.Errorf("after growing: scroll %d, at most %d", m.open.scroll, m.maxScroll())
	}
}

// unexited are the archived agents, the first four each with a process attn
// ended and that hasn't exited: named, on this Mac and on a host; unknown; and
// one attn can't tell of.
func unexited() []model.Agent {
	agents := archivedAgents()
	for i, n := range []model.NotExited{{PID: 4242}, {PID: 91342}, {}, {Unsure: model.UnsureHost}} {
		a := &agents[i]
		a.Activity, a.Left = model.ActivityNeedsYou, &model.Left{How: a.Left.How, At: a.Left.At, NotExited: &n}
		if i%2 == 1 {
			a.Host = "box"
		}
	}
	return agents
}

// However narrow the screen, a row never cuts the command that ends a process:
// it has all of it, or none.
func TestArchivedNeverCutsACommand(t *testing.T) {
	whole := map[string]bool{}
	for w := narrowWidth; w <= 200; w++ {
		m, _ := archivedModelOf(t, unexited(), w, 24)
		for _, command := range []string{"kill -9 4242", "kill -9 91342 on box"} {
			lines := strings.Split(ansi.Strip(m.View().Content), "\n")
			i := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "kill") && strings.Contains(l, command[:9]) })
			switch {
			case i >= 0 && !strings.Contains(lines[i], command+" "):
				t.Errorf("at %d columns %q is cut:\n%s", w, command, lines[i])
			case i >= 0:
				whole[command] = true
			case whole[command] || w >= 80:
				t.Errorf("at %d columns %q isn't shown", w, command)
			}
		}
	}
}

// On a narrow screen the panel has it on a line of its own where it doesn't fit after
// the words, or, a line tall, all of it or none.
func TestSlimArchivedNeverCutsACommand(t *testing.T) {
	for w := minWidth; w < narrowWidth; w++ {
		for _, h := range []int{12, 18, 24, phoneH} {
			m, _ := archivedModelOf(t, unexited(), w, h)
			for _, command := range []string{"kill -9 4242", "kill -9 91342"} {
				got := stripped(m)
				if strings.Contains(got, "kill") != strings.Contains(got, command) || h >= 24 && !strings.Contains(got, command) {
					t.Errorf("%dx%d: %q isn't whole:\n%s", w, h, command, got)
				}
				m = press(t, m, "j")
			}
		}
	}
}

// The Archived view's frames: the list wide and narrow; short titles on a
// wide screen; goals and done-whens at 200 columns, the goal alone at 120,
// neither at 80, and beside long titles; processes attn ended that haven't
// exited; a search being typed; what was said; pick-up; an agent opened from it.
func TestArchivedGolden(t *testing.T) {
	cases := []struct {
		name   string
		agents []model.Agent
		w, h   int
		keys   []string
	}{
		{"archived_200x50", archivedAgents(), 200, 50, nil},
		{"archived_160x40", archivedAgents(), 160, 40, nil},
		{"archived_120x32", archivedAgents(), 120, 32, nil},
		{"archived_80x24", archivedAgents(), 80, 24, []string{"j", "j"}},
		{"archived_60x24", archivedAgents(), 60, 24, []string{"j", "j"}},
		{"archived_short_titles_200x50", shortTitled(), 200, 50, nil},
		{"archived_card_200x50", carded(), 200, 50, nil},
		{"archived_card_120x32", carded(), 120, 32, nil},
		{"archived_card_80x24", carded(), 80, 24, nil},
		{"archived_card_long_titles_200x50", withCards(archivedAgents()), 200, 50, []string{"j", "j"}},
		{"archived_not_exited_200x50", unexited(), 200, 50, nil},
		{"archived_not_exited_80x24", unexited(), 80, 24, nil},
		{"archived_search_100x24", archivedAgents(), 100, 24, []string{"/", "t", "o", "k"}},
		{"pick_up_120x32", archivedAgents(), 120, 32, []string{"G", "u"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := archivedModelOf(t, tc.agents, tc.w, tc.h)
			for _, k := range tc.keys {
				var cmd tea.Cmd
				m, cmd = pressCmd(t, m, k)
				m = settle(t, m, cmd)
			}
			golden(t, tc.name, m)
		})
	}
	for _, size := range [][2]int{{60, 24}, {80, 24}, {120, 32}, {160, 40}, {200, 50}} {
		name := fmt.Sprintf("archived_said_%dx%d", size[0], size[1])
		t.Run(name, func(t *testing.T) {
			m, api := saidArchived(t, size[0], size[1])
			api.archivedNote = model.SearchNote(model.SearchBuilding, "")
			m = settle(t, m, m.fetchCmd())
			golden(t, name, m)
			fitsTheWindow(t, m)
		})
	}
	t.Run("agent_from_archived_120x32", func(t *testing.T) {
		m, _ := archivedModel(t, 120, 32)
		m, cmd := pressCmd(t, press(t, m, "j", "j"), "d")
		golden(t, "agent_from_archived_120x32", settle(t, m, cmd))
	})
}
