package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// memoryModel is the board with the chief's memory open from the palette,
// its fetch taken in.
func memoryModel(t *testing.T, w, h int) (Model, *fakeAPI) {
	t.Helper()
	m, api := memoryServed(t, w, h)
	m, cmd := m.openMemory()
	return send(t, m, cmd()), api
}

// memoryServed is the board with the daemon serving the chief's desk, its
// memory and four notes, one of them forgotten.
func memoryServed(t *testing.T, w, h int) (Model, *fakeAPI) {
	t.Helper()
	desk := deskAgent(false)
	m, api, _ := chiefModel(t, chiefOf(&desk, true), w, h)
	api.memory = model.Memory{
		Scopes: []model.MemoryScope{{Scope: "you", Notes: 3, Forgotten: 1}, {Scope: "project:/Users/test/projects/attn", Notes: 1}},
		Notes:  4, Due: 2, MergedAt: testNow.Add(-time.Hour), Waits: "it merges at 10:42, 10 minutes after the first came due",
		Unreached: "a forget doesn't reach attn's backups of attn.db until they roll off (7 daily copies, 3 before a change), " +
			"nor Claude's own transcripts of the desk's conversations, which are yours as any session's are",
	}
	api.notes = []model.MemoryNote{
		{Scope: "project:/Users/test/projects/attn", Pos: 0, At: testNow.Add(-2 * time.Hour), Source: "handoff", Text: "its CI needs docker"},
		{Scope: "you", Pos: 2, At: testNow.Add(-26 * time.Hour), Source: "chief", Text: "prefers squash merges, never rebases"},
		{Scope: "you", Pos: 1, At: testNow.Add(-50 * time.Hour), Forgotten: true},
		{Scope: "you", Pos: 0, At: testNow.Add(-74 * time.Hour), Source: "you", Text: "the canary lives in us-east"},
	}
	return m, api
}

// The chief's memory at each size: what it holds, every note newest first
// with its date, scope and writer, and what a forget can't reach.
func TestMemoryGolden(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {120, 32}, {160, 40}, {200, 50}} {
		name := fmt.Sprintf("memory_%dx%d", size[0], size[1])
		t.Run(name, func(t *testing.T) {
			m, _ := memoryModel(t, size[0], size[1])
			golden(t, name, send(t, m, tea.WindowSizeMsg{Width: size[0], Height: size[1]}))
		})
	}
}

// The palette opens the memory; Esc and q go to the board, from the chief's
// view too.
func TestMemoryFromThePalette(t *testing.T) {
	m, _ := memoryModel(t, 120, 32)
	if m.keyView() != model.KeyViewMemory || !strings.Contains(ansi.Strip(m.View().Content), "prefers squash merges, never rebases") {
		t.Fatalf("the memory isn't shown:\n%s", ansi.Strip(m.View().Content))
	}
	if m = press(t, m, "esc"); m.chiefOpen || m.mem.open {
		t.Errorf("Esc from the board's memory: chief %v, memory %v", m.chiefOpen, m.mem.open)
	}
	m, _ = memoryModel(t, 120, 32)
	m, _ = m.openChief()
	m, _ = m.openMemory()
	if m = press(t, m, "q"); m.chiefOpen || m.mem.open {
		t.Errorf("q from the memory opened over the chief's view: chief %v, memory %v", m.chiefOpen, m.mem.open)
	}
}

// x asks before it forgets the note selected; any key but y keeps it; a
// forgotten note can't be forgotten again.
func TestMemoryForgetAsks(t *testing.T) {
	m, api := memoryModel(t, 120, 32)
	m = press(t, m, "j", "x")
	if m.mem.forgets == nil || !strings.Contains(ansi.Strip(m.View().Content), "y forgets it") {
		t.Fatalf("x didn't ask:\n%s", ansi.Strip(m.View().Content))
	}
	if m = press(t, m, "n"); m.mem.forgets != nil || len(api.forgets) != 0 {
		t.Errorf("n forgot: %+v", api.forgets)
	}
	m, cmd := pressCmd(t, press(t, m, "x"), "y")
	if cmd == nil {
		t.Fatal("y sent nothing")
	}
	runAll(t, m, cmd)
	if len(api.forgets) != 1 || api.forgets[0].Scope != "you" || *api.forgets[0].Pos != 2 {
		t.Errorf("forgets %+v", api.forgets)
	}
	if m = press(t, m, "j", "x"); m.mem.forgets != nil {
		t.Error("x asked to forget a note forgotten already")
	}
}

// / searches the notes through recall as you type; Esc clears the search,
// then leaves.
func TestMemorySearch(t *testing.T) {
	m, api := memoryModel(t, 120, 32)
	m = press(t, m, "/")
	for _, r := range "canary" {
		var cmd tea.Cmd
		m, cmd = pressCmd(t, m, string(r))
		m = runAll(t, m, cmd)
	}
	if got := api.recalls[len(api.recalls)-1]; got != "canary" || len(m.mem.notes) != 1 {
		t.Errorf("recalled %q: %d notes", got, len(m.mem.notes))
	}
	m = press(t, m, "enter")
	if !strings.Contains(ansi.Strip(m.View().Content), "/canary") {
		t.Errorf("the search kept isn't shown:\n%s", ansi.Strip(m.View().Content))
	}
	m, cmd := pressCmd(t, m, "esc")
	m = runAll(t, m, cmd)
	if m.mem.search.on() || len(m.mem.notes) != 4 || !m.mem.open {
		t.Errorf("Esc kept the search: %q, %d notes", m.mem.search.words(), len(m.mem.notes))
	}
}

// The memory is a table in a box: memory and how many notes it holds in
// its top edge, of which a search matched those read; the location bar has
// what waits to be merged; under the rows, a forget's question in place of
// what a forget can't reach; none read, how notes come.
func TestMemoryInABox(t *testing.T) {
	m, _ := memoryModel(t, 120, 32)
	screen := ansi.Strip(m.View().Content)
	for _, want := range []string{"╭─ memory (3) ─", "│  DATE         SCOPE   BY        NOTE", "│▌ 2026-10-02   attn    handoff   its CI needs docker", "A forget doesn't reach"} {
		if !strings.Contains(screen, want) {
			t.Errorf("the memory lacks %q:\n%s", want, screen)
		}
	}
	if words := locationWords(m); !strings.HasPrefix(words, "2 to merge · merged") {
		t.Errorf("the location bar %q", words)
	}
	if s := statusWords(m); !strings.HasSuffix(s, "? keys ctrl+z show less") {
		t.Errorf("the status bar %q, want ? keys at its right", s)
	}
	asked := ansi.Strip(press(t, m, "j", "x").View().Content)
	if !strings.Contains(asked, "y forgets it, any other key keeps it") || strings.Contains(asked, "A forget doesn't reach") {
		t.Errorf("x's question:\n%s", asked)
	}
	m = press(t, m, "/")
	for _, r := range "canary" {
		var cmd tea.Cmd
		m, cmd = pressCmd(t, m, string(r))
		m = runAll(t, m, cmd)
	}
	if screen := ansi.Strip(press(t, m, "enter").View().Content); !strings.Contains(screen, "╭─ memory (1 of 3) ─") {
		t.Errorf("a search kept:\n%s", screen)
	}
	none, served := memoryServed(t, 120, 32)
	served.notes = nil
	none, cmd := none.openMemory()
	none = send(t, none, cmd())
	if screen := ansi.Strip(none.View().Content); !strings.Contains(screen, "│  no notes yet") || !strings.Contains(screen, "the chief keeps a line when you say remember") {
		t.Errorf("no notes:\n%s", screen)
	}
}

// The chief's view says when the desk next changes shift, how the last
// went and what memory holds; earlier desks are listed, Enter asking
// before it resumes one.
func TestChiefShiftAndEarlierDesks(t *testing.T) {
	desk := deskAgent(false)
	c := chiefOf(&desk, true)
	c.Lifecycle = &model.ChiefLifecycle{
		Claude: "2.1.327", Installed: "2.1.327",
		Shift: model.ChiefShift{Rule: model.RotateDaily, Due: model.BeganDaily, Waits: "you to leave it, or 2 minutes without a key",
			Last: &model.ChiefShiftLast{At: testNow.Add(-9 * time.Hour), Why: model.BeganDaily, Handoff: model.HandoffDone, Lines: 5}},
	}
	c.Memory = &model.ChiefMemory{Notes: 412, Due: 3, MergedAt: testNow.Add(-20 * time.Minute)}
	c.Desks = []model.ChiefDeskPast{
		{Agent: "a-0000000000d1", BeganAt: testNow.Add(-33 * time.Hour), BeganWhy: model.BeganFirst, EndedAt: testNow.Add(-9 * time.Hour),
			Handoff: model.HandoffDone, Lines: 5, Resumable: true},
		{Agent: "a-0000000000d2", BeganAt: testNow.Add(-80 * time.Hour), BeganWhy: model.BeganAsked, EndedAt: testNow.Add(-33 * time.Hour), Resumable: false},
	}
	m, api, _ := chiefModel(t, c, 120, 40)
	m, _ = m.openChief()
	screen := ansi.Strip(send(t, m, tea.WindowSizeMsg{Width: 120, Height: 40}).View().Content)
	for _, want := range []string{
		"shift change due · waits for you to leave it, or 2 minutes without a key",
		"last shift   9h ago · you were away 6 hours · handoff 5 lines",
		"memory       412 notes · 3 to merge · merged",
		"EARLIER DESKS", "its transcript is gone",
	} {
		if !strings.Contains(screen, want) {
			t.Errorf("the chief's view lacks %q:\n%s", want, screen)
		}
	}
	m = press(t, m, "enter")
	if m.resuming == nil || !strings.Contains(ansi.Strip(m.View().Content), "y resumes it") {
		t.Fatalf("Enter on an earlier desk didn't ask:\n%s", ansi.Strip(m.View().Content))
	}
	m, cmd := pressCmd(t, m, "y")
	if cmd == nil || m.opening == nil {
		t.Fatal("y resumed nothing")
	}
	start, _ := opens(t, cmd)
	start()
	if len(api.chiefStarts) != 1 || api.chiefStarts[0].Desk != "a-0000000000d1" {
		t.Errorf("asked %+v", api.chiefStarts)
	}
	m = press(t, m, "j")
	if m = press(t, m, "enter"); m.resuming != nil {
		t.Error("Enter asked to resume a desk whose transcript is gone")
	}
	if !slices.ContainsFunc(m.paletteItems(), func(it paletteItem) bool { return it.name == memoryRow }) {
		t.Error("the palette has no Memory")
	}
}

// ~ while a shift change is due says so, and, while its handoff runs, waits
// for the new desk, asking again, before it opens one.
func TestChiefKeyWaitsForTheShift(t *testing.T) {
	synctest.Test(t, chiefKeyWaitsForTheShift)
}

func chiefKeyWaitsForTheShift(t *testing.T) {
	desk := deskAgent(false)
	c := chiefOf(&desk, true)
	c.Lifecycle = &model.ChiefLifecycle{Shift: model.ChiefShift{Rule: model.RotateDaily, Due: model.BeganDaily}}
	m, api, _ := chiefModel(t, c, 120, 32)
	handing := c
	handing.Lifecycle = &model.ChiefLifecycle{Shift: model.ChiefShift{Rule: model.RotateDaily, Due: model.BeganDaily, HandingOff: time.Now()}}
	api.startedChief = handing
	newDesk := deskAgent(false)
	newDesk.ID = "a-0000000000ee"
	api.chief = chiefOf(&newDesk, true)
	m, cmd := pressCmd(t, m, "~")
	if m.opening == nil || m.opening.what != "Changing the chief's shift" {
		t.Fatalf("~ with a shift due: opening %v", m.opening)
	}
	start, _ := opens(t, cmd)
	got := start().(chiefStartedMsg)
	if got.err != nil || got.chief.Desk == nil || got.chief.Desk.ID != "a-0000000000ee" {
		t.Errorf("waited for %+v, %v; want the new desk", got.chief.Desk, got.err)
	}
}

// The notes are read a page at a time, the next as the selection nears the
// end of those read; while more are left the search's count says so.
func TestMemoryPagesOn(t *testing.T) {
	m, api := memoryModel(t, 120, 32)
	api.mu.Lock()
	api.notePage, api.notes = 50, nil
	for i := range 120 {
		api.notes = append(api.notes, model.MemoryNote{Scope: "you", Pos: 119 - i, At: testNow, Source: "you", Text: fmt.Sprintf("filler note %d", 119-i)})
	}
	api.mu.Unlock()
	m = runAll(t, m, m.fetchMemory(0))
	if len(m.mem.notes) != 50 || m.mem.before == "" {
		t.Fatalf("the first page: %d notes, before %q", len(m.mem.notes), m.mem.before)
	}
	if m, cmd := pressCmd(t, m, "j"); cmd != nil {
		t.Errorf("a page read at the top of the list: %v", m.mem.paging)
	}
	for _, want := range []int{100, 120} {
		var cmd tea.Cmd
		m, cmd = pressCmd(t, m, "G")
		if cmd == nil {
			t.Fatalf("G with %d notes read asked for no page", len(m.mem.notes))
		}
		if m = runAll(t, m, cmd); len(m.mem.notes) != want || m.mem.notes[want-1].Pos != 120-want {
			t.Fatalf("after G: %d notes, want %d", len(m.mem.notes), want)
		}
	}
	if _, cmd := pressCmd(t, m, "G"); m.mem.before != "" || cmd != nil {
		t.Errorf("a page asked with none left: before %q", m.mem.before)
	}
	m = press(t, m, "/")
	for _, r := range "filler" {
		var cmd tea.Cmd
		m, cmd = pressCmd(t, m, string(r))
		m = runAll(t, m, cmd)
	}
	if _, count, _, _ := m.typing(); count != "50+ notes match" {
		t.Errorf("the count with more left: %q", count)
	}
}

// The Memory view reads memory again as memory at a glance moves, not at
// every update.
func TestMemoryReadsAgainAsItMoves(t *testing.T) {
	m, api := memoryModel(t, 120, 32)
	update := func(notes int) {
		t.Helper()
		c := m.chief
		c.Memory = &model.ChiefMemory{Notes: notes, MergedAt: testNow}
		next, cmd := m.Update(dataMsg{board: api.f.Board, status: api.f.Status, usage: &api.f.Usage, chief: &c, at: testNow})
		m = next.(Model)
		if cmd != nil {
			m = runAll(t, m, cmd)
		}
	}
	update(3)
	api.mu.Lock()
	read := len(api.recalls)
	api.mu.Unlock()
	update(3)
	api.mu.Lock()
	again := len(api.recalls)
	api.mu.Unlock()
	if again != read {
		t.Errorf("an update with memory unchanged read the notes %d more times", again-read)
	}
	update(4)
	api.mu.Lock()
	moved := len(api.recalls)
	api.mu.Unlock()
	if moved != read+1 {
		t.Errorf("a note more read the notes %d times, want once", moved-read)
	}
}

// With no desk running, the chief serves no lifecycle but still says what
// memory holds: a forget elsewhere (attn chief forget --all) has the open
// Memory view read again, the forgotten words gone from it, and the chief's
// view says what memory holds.
func TestMemoryReadsAgainWithNoDesk(t *testing.T) {
	m, api, _ := chiefModel(t, chiefOf(nil, false), 120, 32)
	api.memory = model.Memory{Scopes: []model.MemoryScope{{Scope: "you", Notes: 2}}, Notes: 2}
	api.notes = []model.MemoryNote{
		{Scope: "you", Pos: 1, At: testNow.Add(-time.Hour), Source: "you", Text: "zebracorn is the codename"},
		{Scope: "you", Pos: 0, At: testNow.Add(-2 * time.Hour), Source: "you", Text: "ship on tuesday"},
	}
	update := func(notes int) {
		t.Helper()
		c := chiefOf(nil, false)
		c.Memory = &model.ChiefMemory{Notes: notes}
		next, cmd := m.Update(dataMsg{board: api.f.Board, status: api.f.Status, usage: &api.f.Usage, chief: &c, at: testNow})
		m = next.(Model)
		if cmd != nil {
			m = runAll(t, m, cmd)
		}
	}
	update(2)
	m, cmd := m.openMemory()
	m = runAll(t, m, cmd)
	if screen := ansi.Strip(m.View().Content); !strings.Contains(screen, "zebracorn") || m.chief.Lifecycle != nil {
		t.Fatalf("the Memory view before the forget (lifecycle %+v):\n%s", m.chief.Lifecycle, screen)
	}
	api.mu.Lock()
	api.memory = model.Memory{Scopes: []model.MemoryScope{}}
	api.notes = nil
	read := len(api.recalls)
	api.mu.Unlock()
	update(0)
	api.mu.Lock()
	again := len(api.recalls)
	api.mu.Unlock()
	if again != read+1 {
		t.Errorf("a forget with no desk running read the notes %d times, want once", again-read)
	}
	if screen := ansi.Strip(m.View().Content); strings.Contains(screen, "zebracorn") || len(m.mem.notes) != 0 {
		t.Errorf("the Memory view after the forget still shows %d notes:\n%s", len(m.mem.notes), screen)
	}
	m = press(t, m, "esc")
	m, _ = m.openChief()
	if screen := ansi.Strip(m.View().Content); !strings.Contains(screen, "memory       0 notes") {
		t.Errorf("the chief's view with no desk says nothing of memory:\n%s", screen)
	}
}
