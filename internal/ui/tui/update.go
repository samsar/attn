package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
	"github.com/samsar/attn/internal/textutil"
)

// update handles msg; Update wraps it to schedule the background query that
// switching from dark or light to auto may need (scheme.go).
func (m Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	m.scroll.start()
	m.termBg.on = true
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.track()
		// Keep scroll positions within what the new size shows; a scroll past it
		// would take dead key presses before it moved.
		if m.help.open {
			m.trackHelp()
		}
		m.open.scroll = min(m.open.scroll, m.maxScroll())
		m.placeTabs()
		if m.said.reading() {
			m.placeTranscript(&m.said.read)
		}
		if m.library.reading() {
			m.library.read.scroll = min(m.library.read.scroll, m.maxItemScroll())
		}
		if m.archived.open {
			m.followArchived()
		}
	case tea.BackgroundColorMsg:
		return m.onBackground(msg.Color)
	case uv.DarkColorSchemeEvent:
		return m.onScheme(false)
	case uv.LightColorSchemeEvent:
		return m.onScheme(true)
	case askMsg:
		return m.onAsk(msg)
	case unansweredMsg:
		return m.onUnanswered(msg)
	case uv.PrimaryDeviceAttributesEvent:
		return m.onAttributes()
	case quitMsg:
		return m, tea.Quit
	case redrawnMsg:
		return m.onRedrawn()
	case tea.EnvMsg, tea.ColorProfileMsg:
		m.drawing = m.drawing.told(msg)
	case tea.ModeReportMsg:
		// Bubble Tea queries synchronized updates itself and draws in them once the
		// terminal reports them as off (supported); it never stops after. It
		// measures graphemes once the terminal answers for mode 2027 (drawing).
		switch msg.Mode {
		case ansi.ModeSynchronizedOutput:
			m.syncs = m.syncs || msg.Value == ansi.ModeReset
			return m, nil
		case ansi.ModeUnicodeCore:
			m.drawing = m.drawing.told(msg)
			return m, nil
		}
		return m.onModeReport(msg)
	case tea.ProgramStatusSupportMsg:
		m.termShowsStatus = true
	case tickMsg:
		m.keepingCard(func() { m.now = time.Time(msg) })
		m.expireToasts()
		return m, m.nextTick()
	case dataMsg:
		return m.onData(msg)
	case memoryMsg:
		return m.onMemory(msg)
	case notesPageMsg:
		return m.onNotesPage(msg)
	case forgotMsg:
		return m.onForgot(msg)
	case archivedMsg:
		return m.onArchivedFetched(msg)
	case saidMsg:
		return m.onSaid(msg)
	case saidDueMsg:
		return m.onSaidDue()
	case libraryMsg:
		return m.onLibrary(msg)
	case libraryDueMsg:
		return m.onLibraryDue()
	case editedMsg:
		return m.onEdited(msg)
	case itemMadeMsg:
		return m.onItemMade(msg)
	case itemRemovedMsg:
		return m.onItemRemoved(msg)
	case restartedMsg:
		return m.onRestarted(msg)
	case movePreviewMsg:
		return m.onMovePreview(msg)
	case movedMsg:
		return m.onMoved(msg)
	case moveFollowedMsg:
		return m.onMoveFollowed(msg)
	case moveFollowAgainMsg:
		return m, m.followMove(msg.follow)
	case reattachedMsg:
		return m.onReattached(msg)
	case exitLookMsg:
		return m, m.lookAtExit(msg.watch)
	case exitSeenMsg:
		return m.onExitSeen(msg)
	case deskReadMsg:
		return m, m.onDeskRead(msg)
	case deskDueMsg:
		return m, m.onDeskDue(msg)
	case cardsReadMsg:
		m.deck.fresh = false
		return m, nil
	case lineAnsweredMsg:
		return m.onLineAnswered(msg)
	case taskOffedMsg:
		return m.onTaskOffed(msg)
	case instructionsBackMsg:
		return m.onInstructionsBack(msg)
	case proposalAnsweredMsg:
		return m.onProposalAnswered(msg)
	case actedMsg:
		return m.onActed(msg)
	case resumedMsg:
		return m.onResumed(msg)
	case keysSavedMsg:
		return m.onKeysSaved(msg)
	case settingSavedMsg:
		return m.onSettingSaved(msg)
	case paletteSearchDueMsg:
		return m.onPaletteSearchDue(msg)
	case paletteArchivedMsg:
		return m.onPaletteArchived(msg)
	case enteredMsg:
		next, cmd := m.onEntered(msg)
		return next, tea.Batch(cmd, m.wentTo(msg.agent, msg.err))
	case wentMsg:
		next, cmd := m.onWent(msg)
		return next, tea.Batch(cmd, m.wentTo(msg.agent, msg.err))
	case backMsg:
		return m.onBack(msg)
	case signedInMsg:
		return m.onSignedIn(msg)
	case signInReadMsg:
		return m.onSignInRead(msg)
	case loggedInMsg:
		return m.onLoggedIn(msg)
	case settledMsg:
		return m.onSettled(msg)
	case besideMsg:
		return m.onBesideOpened(msg)
	case pickerFoldersMsg:
		return m.onPickerFolders(msg)
	case lookedMsg:
		return m.onLooked(msg)
	case startedMsg:
		return m.onStarted(msg)
	case startKeptMsg:
		if msg.err != nil {
			m.addToast(toastErr, "Couldn't keep where that agent started: "+cleanErr(msg.err))
		}
		return m, nil
	case addSaidMsg:
		return m.onAddSaid(msg)
	case addEndedMsg:
		return m.onAddEnded(msg)
	case addHeldMsg:
		return m.onAddHeld(msg)
	case actSaidMsg:
		return m.onActSaid(msg)
	case actEndedMsg:
		return m.onActEnded(msg)
	case actHeldMsg:
		return m.onActHeld(msg)
	case chiefStartedMsg:
		return m.onChiefStarted(msg)
	case openSlowMsg:
		return m.onOpenSlow(msg)
	case agentMsg:
		return m, m.onAgent(msg)
	case cardMsg:
		return m, m.onCard(msg)
	case cardDueMsg:
		return m.onCardDue(msg)
	case factsDueMsg:
		return m.onFactsDue(msg)
	case editCardMsg:
		return m.onEditCard(msg)
	case cardWrittenMsg:
		return m.onCardWritten(msg)
	case processMsg:
		return m, m.onProcess(msg)
	case processDueMsg:
		return m.onProcessDue(msg)
	case seenMsg:
		m.onSeen(msg)
	case transcriptMsg:
		return m.onTranscript(msg)
	case transcriptDueMsg:
		return m.onTranscriptDue(msg)
	case matchesMsg:
		return m.onMatches(msg)
	case findDueMsg:
		return m.onFindDue(msg)
	case conversationsMsg:
		m.onConversations(msg)
	case eventsMsg:
		m.onEvents(msg)
	case workMsg:
		return m, m.onWork(msg)
	case workDueMsg:
		return m, m.onWorkDue(msg)
	case leftMsg:
		if m.left != nil && m.left.gen == msg.gen {
			m.left = nil
		}
	case tea.MouseClickMsg:
		return m.onClick(msg.Mouse())
	case tea.MouseWheelMsg:
		return m.onWheel(msg.Mouse())
	case tea.PasteMsg:
		return m.onPaste(msg.Content)
	case connectedMsg:
		// The daemon reconnected to may be another build, so board search is tried
		// again and its providers are read.
		m.disconnectedAt, m.searchUnsupported, m.providersRead = time.Time{}, false, false
		return m, m.requestFetch()
	case noticeMsg:
		if msg.event.Type == client.EventReset || msg.event.Type == client.EventChange {
			return m, m.requestFetch()
		}
	case disconnectedMsg:
		if m.disconnectedAt.IsZero() {
			m.disconnectedAt = msg.at
		}
		m.stale = true
		return m, m.retitle()
	case tea.KeyPressMsg:
		return m.onKey(msg)
	}
	return m, nil
}

// onPaste puts a paste wherever you are typing: the palette, the focused card
// field, the folder picker, the add form, the name that has a host's key
// replaced, the form, or a search box, the
// keys' (?) among them. Elsewhere it is dropped: a paste never runs keys.
func (m Model) onPaste(text string) (tea.Model, tea.Cmd) {
	switch {
	case m.setup.panel != nil, m.renews.news != nil:
	case m.command.open:
		return m.onPalettePaste(text)
	case m.picker != nil:
		return m.onPickerPaste(text)
	case m.hostForm != nil:
		return m.onHostFormPaste(text)
	case m.keyForm != nil:
		return m.onKeyFormPaste(text)
	case m.newItem != nil:
		return m.onNewItemPaste(text)
	case m.editor != nil:
		e := *m.editor
		e.paste(text)
		m.editor = &e
	case m.form != nil:
		f := *m.form
		f.paste(text)
		m.form = &f
	case m.help.open && m.help.search.typing:
		m.pasteInHelp(text)
	case m.overlaid():
	case m.open.id != "" || m.said.reading():
		return m, m.pasteInFind(text)
	case m.agentsView.open || m.hostView.open:
		m.pasteInList(text)
	case m.said.open:
		if m.said.search.typing && m.said.search.paste(text) {
			m.said.list = tableState{}
			return m, m.findSaid()
		}
	case m.onCards():
		m.pasteReply(text)
	case m.library.open:
		if m.library.search.typing && m.library.search.paste(text) {
			return m.findInLibrary()
		}
	case m.archived.open:
		if m.archived.search.typing && m.archived.search.paste(text) {
			return m.searchArchived()
		}
	case m.search.typing:
		if m.search.paste(text) {
			return m, m.searchBoard()
		}
	}
	return m, nil
}

func (m Model) onData(msg dataMsg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	m.fetching = false
	if msg.err != nil {
		m.fetchErr = cleanErr(msg.err)
	} else {
		if msg.actions != nil {
			m.actions = cleanActions(msg.actions)
		}
		m.takeKeys(msg.keys)
		var mouse tea.Cmd
		if msg.keys != nil {
			mouse = m.takeMouse(msg.keys.Mouse)
			m.takeTheme(msg.keys.Theme)
			m.settingsServed = msg.keys.Theme != ""
			m.statusLine, m.statusLineServed = msg.keys.StatusLine, msg.keys.StatusLine != ""
			m.takeView(msg.keys.View)
		}
		m.oldBuild = msg.oldBuild
		memMoved := false
		m.keepingCard(func() {
			if msg.chief != nil {
				was := m.chief.Memory
				m.takeChief(*msg.chief)
				memMoved = memoryMoved(was, m.chief.Memory)
			}
			m.takeProposals(msg.proposals)
			m.takeTasks(msg.tasks)
		})
		if m.deck.opened && msg.tasks != nil && m.chiefOpen {
			m.openedCards()
			m.deck.opened = false
		}
		m.takeTask(msg.task)
		switch {
		case msg.hosts != nil:
			m.takeHosts(msg.hosts, msg.kept)
		case msg.hostsErr != nil:
			m.hostsErr = cleanErr(msg.hostsErr)
		}
		m.takeProviders(msg.providers, msg.providersErr)
		m.setData(m.boardFor(msg), msg.status, msg.usage, msg.at)
		if msg.archived != nil {
			m.onArchived(*msg.archived)
		}
		if msg.agent != nil {
			cmd = m.onAgent(*msg.agent)
		}
		if msg.card != nil {
			cmd = tea.Batch(cmd, m.onCard(*msg.card))
		}
		cmd = tea.Batch(cmd, m.refreshTab(), mouse)
		if m.deskMoved() {
			cmd = tea.Batch(cmd, m.readDesk())
		}
		if m.mem.open && memMoved {
			cmd = tea.Batch(cmd, m.fetchMemory(len(m.mem.notes)))
		}
		if m.said.open && m.said.err != "" {
			cmd = tea.Batch(cmd, m.findSaid())
		}
		if m.library.open && m.library.err != "" {
			cmd = tea.Batch(cmd, m.readLibrary())
		}
		m.followPickUp()
		m.refreshPalette()
	}
	cmd = tea.Batch(cmd, m.retitle())
	if m.refetch {
		m.refetch = false
		return m, tea.Batch(cmd, m.requestFetch())
	}
	return m, cmd
}

// boardFor is the refetched board to show, or nil if it was fetched for words
// you've since changed (a fetch for the new words follows). A daemon that
// can't search serves the whole board: a toast says so, the board stays
// whole, and the box keeps taking input until closed; a kept search is
// cleared, since none may sit over the whole board.
func (m *Model) boardFor(msg dataMsg) *model.Board {
	if msg.search != m.boardWords() {
		return nil
	}
	if strings.TrimSpace(msg.search) != "" && msg.board.Search == "" {
		m.searchUnsupported, m.firstMatch = true, false
		if !m.search.typing {
			m.search.clear()
		}
		m.addToast(toastErr, cantSearchBoard)
	}
	return &msg.board
}

// takeKeys takes the daemon's keys, layered over the registry's defaults;
// with none served, the board keeps what it had. A freshly reread
// config.yaml with problems toasts the first one, and the keys and settings
// stay as they were.
func (m *Model) takeKeys(served *model.KeyMap) {
	if served == nil {
		if !m.keys.served {
			m.keys = defaultKeymap(m.actions)
		}
		return
	}
	was := m.keys.config
	m.keys = servedKeymap(*served, m.actions)
	if c := m.keys.config; len(c.Problems) > 0 && !c.ReadAt.Equal(was.ReadAt) {
		m.addToast(toastErr, badConfigText(c))
	}
}

// badConfigText says config.yaml has problems, names the first, and that the
// current keys and settings stay.
func badConfigText(c model.ConfigFile) string {
	text := "config.yaml, " + c.Problems[0].String()
	if n := c.ProblemCount() - 1; n > 0 {
		text += fmt.Sprintf(" (and %d more: attn keys check)", n)
	}
	return text + ". Your keys and settings stay as they were"
}

// onKey handles a key. ctrl+c always quits, except while the keys overlay
// waits for a new key, where it is refused with a reason. Then, in order: the
// open overlay (the palette first), the agent view, Archived, the board's
// search box while typing, the board's own keys (Esc clears a kept search),
// and finally the shared keys (Enter, ?, and the registry's actions). Keys
// are resolved per view from the daemon's keymap; anything else is ignored.
func (m Model) onKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if msg.String() == keys.CtrlC && !m.recording() {
		return m.quit()
	}
	switch {
	case m.setup.panel != nil:
		return m.onSetupKey(msg)
	case m.renews.news != nil:
		return m.onNewsKey(msg)
	case m.command.open:
		return m.onPaletteKey(msg)
	case m.editor != nil:
		return m.onEditorKey(msg)
	case m.picker != nil:
		return m.onPickerKey(msg)
	case m.hostForm != nil:
		return m.onHostFormKey(msg)
	case m.keyForm != nil:
		return m.onKeyFormKey(msg)
	case m.destroying != nil:
		return m.onDestroyKey(msg)
	case m.newItem != nil:
		return m.onNewItemKey(msg)
	case m.removing != nil:
		return m.onRemovingKey(msg)
	case m.callingOff != nil:
		return m.onCallingOffKey(msg)
	case m.resuming != nil:
		return m.onResumingKey(msg)
	case m.form != nil:
		return m.onFormKey(msg)
	case m.moving != nil:
		return m.onMoveConfirmKey(msg)
	case m.pickUp != nil:
		return m.onPickUpKey(msg)
	case m.help.open:
		return m.onHelpKey(msg)
	case m.open.id != "":
		return m.onAgentKey(msg)
	case m.agentsView.open:
		return m.onAgentsKey(msg)
	case m.chiefOpen:
		return m.onChiefKey(msg)
	case m.hostView.open:
		return m.onHostsKey(msg)
	case m.said.open:
		return m.onSaidKey(msg)
	case m.library.open:
		return m.onLibraryKey(msg)
	case m.archived.open:
		return m.onArchivedKey(msg)
	case m.search.typing:
		return m.onBoardSearchKey(msg)
	}
	k := msg.String()
	if k == keys.Esc && m.search.on() {
		return m, m.clearBoardSearch()
	}
	name := m.keys.in(model.KeyViewBoard, k)
	switch {
	case !m.paused():
		if m.left != nil && m.left.gen > 0 {
			m.left = nil // seen
		}
	case m.actsOnSelected(name):
		return m.ignore(keys.Cap(k))
	}
	switch name {
	case keys.Quit:
		return m.quit()
	case keys.Setup:
		return m.setupKey()
	case keys.Archived:
		return m.openArchived()
	case keys.Search:
		m.search.start()
		if m.searchUnsupported {
			m.addToast(toastErr, cantSearchBoard)
		}
		return m, nil
	case keys.Details, keys.Transcript:
		if a, ok := m.selected(); ok {
			return m.openAgent(a, tabOpened(name))
		}
	case keys.MoveLeft:
		m.col = max(m.col-1, 0)
	case keys.MoveRight:
		m.col = max(min(m.col+1, len(m.board.Columns)-1), 0)
	case keys.MoveDown:
		m.moveRow(1)
	case keys.MoveUp:
		m.moveRow(-1)
	case keys.First:
		m.setRow(0)
	case keys.Last:
		if m.col < len(m.board.Columns) {
			m.setRow(len(m.board.Columns[m.col].Rows) - 1)
		}
	case keys.NextNeedsYou:
		m.nextNeedsYou()
	default:
		return m.onSharedKey(name)
	}
	m.track()
	return m, nil
}

// onSharedKey handles the bindings shared by the board and views: Enter, a
// tab, a split, a new agent, a new host, pausing, resuming and destroying
// one, the chief's desk, switching views, a new item of the library, editing
// and removing one, the keys, the palette, the zen view, and the agent's
// actions; resume also shows the pick-up panel for an agent the daemon can't
// bring back.
func (m Model) onSharedKey(name string) (tea.Model, tea.Cmd) {
	switch name {
	case "":
		return m, nil
	case keys.ViewBoard:
		return m.openBoard()
	case keys.ViewAgents:
		return m.openAgents()
	case keys.ViewChief:
		return m.openChief()
	case keys.ViewMemory:
		return m.openMemory()
	case keys.ViewSearch:
		return m.openSearch()
	case keys.ViewLibrary:
		return m.openLibrary()
	case keys.NewItem:
		return m.askNewItem()
	case keys.EditItem:
		return m.editSelected()
	case keys.RemoveItem:
		return m.askRemoveItem()
	case keys.ViewHosts:
		return m.openHosts()
	case keys.GoToTab:
		return m.onEnter()
	case keys.OpenTab:
		return m.onOpenTab()
	case keys.Split:
		return m.onBeside(terminal.Attach)
	case keys.Shell:
		return m.onBeside(terminal.Shell)
	case keys.New:
		return m.onNew()
	case keys.AddHost:
		return m.onAddHost()
	case keys.Chief:
		return m.onChief()
	case keys.Help:
		m.openHelp()
		return m, nil
	case keys.Palette:
		m.openPalette()
		return m, nil
	case keys.Zen:
		return m.switchView()
	}
	if v, ok := verbNamed(name); ok {
		return m.onHostVerb(v)
	}
	if a, ok := m.current(); ok && name == model.ActionResume {
		switch {
		case canPickUp(a):
			m.pickUp = &a
			return m, nil
		case !live(a) && slices.Contains(a.Actions, model.ActionResume), m.resumesBeside(a):
			return m.onBringBack(a)
		}
	}
	return m.onActionKey(name)
}

func (m *Model) moveRow(d int) {
	if m.col < len(m.rows) {
		m.setRow(m.rows[m.col] + d)
	}
}

func (m *Model) setRow(r int) {
	if m.col >= len(m.board.Columns) {
		return
	}
	m.rows[m.col] = max(min(r, len(m.board.Columns[m.col].Rows)-1), 0)
}

// nextNeedsYou goes to the first agent that needs you (not an unknown one),
// or, already in that column, to the next after the cursor, wrapping around.
// An ended agent whose time came needs you too, though its activity is
// ended.
func (m *Model) nextNeedsYou() {
	ci := m.columnIndex(model.ColumnNeedsYou)
	if ci < 0 {
		return
	}
	rows := m.board.Columns[ci].Rows
	from := -1
	if m.col == ci {
		from = m.rows[ci]
	}
	for step := 1; step <= len(rows); step++ {
		r := (from + step + len(rows)) % len(rows)
		if rows[r].State == model.StateNeedsYou {
			m.col, m.rows[ci] = ci, r
			return
		}
	}
}

func (m Model) columnIndex(id model.ColumnID) int {
	for i, c := range m.board.Columns {
		if c.ID == id {
			return i
		}
	}
	return -1
}

// onActionKey takes the named action on the current agent: at once, through a
// form when it has params or wants confirming, or through the card editor
// for an edit.
func (m Model) onActionKey(name string) (tea.Model, tea.Cmd) {
	a, ok := m.current()
	if !ok {
		return m, nil
	}
	for _, act := range m.actions {
		if act.Name != name || !usable(act) || !slices.Contains(a.Actions, act.Name) {
			continue
		}
		if act.Name == model.ActionEdit {
			return m.editCard(a)
		}
		if f := newForm(act, a, m.now); f != nil {
			m.form = f
			return m, nil
		}
		return m, m.actCmd(act, a, model.ActionRequest{})
	}
	return m, nil
}

func (m Model) onFormKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	f := *m.form
	done, submit := f.key(msg, m.now)
	m.form = &f
	if !done {
		return m, nil
	}
	m.form = nil
	switch {
	case !submit:
		return m, nil
	case f.proposal != nil:
		return m, m.acceptCmd(*f.proposal, model.AcceptRequest{Process: f.req.Process})
	}
	return m, m.actCmd(f.action, f.agent, f.req)
}

// actCmd takes action on agent a under a fresh idempotency key.
func (m Model) actCmd(action model.Action, a model.Agent, req model.ActionRequest) tea.Cmd {
	ctx, api := m.ctx, m.api
	return func() tea.Msg { return takeAction(ctx, api, action, a, req) }
}

// takeAction takes action on agent a under a fresh idempotency key and
// reports the result.
func takeAction(ctx context.Context, api API, action model.Action, a model.Agent, req model.ActionRequest) actedMsg {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	res, err := api.Act(ctx, a.ID, action.Name, req, client.NewIdempotencyKey())
	return actedMsg{action: action, agent: a, req: req, res: res, err: err}
}

// onActed toasts what an action did; the watch stream brings the board up to
// date.
func (m Model) onActed(msg actedMsg) (tea.Model, tea.Cmd) {
	if apiErr, ok := errors.AsType[*client.APIError](msg.err); ok {
		switch apiErr.Problem.Type {
		case model.ProblemProcessEnded:
			return m.onEndedRefusal(msg)
		case model.ProblemWorking:
			return m.onWorkingRefusal(msg, textutil.Clean(apiErr.Problem.Detail, 300))
		}
	}
	if msg.err != nil {
		m.addErrToast(strings.ToLower(msg.action.Label)+" ", msg.agent, cleanErr(msg.err))
		return m, nil
	}
	cmd := m.sayActed(msg)
	return m, cmd
}

// sayActed toasts what an action the daemon took did.
func (m *Model) sayActed(msg actedMsg) tea.Cmd {
	title := "“" + msg.agent.Title + "”"
	a := cleanAgent(msg.res.Agent)
	switch {
	case m.archived.open && msg.action.Group == model.GroupStatus && msg.res.Change != 0 && a.State.OnBoard():
		return m.broughtBack(a, title+" is back on the board: "+shown(a))
	case msg.action.Group == model.GroupCard && msg.res.Change == 0:
		m.addToast(toastInfo, "nothing changed on "+title+"'s card")
	case msg.action.Group == model.GroupCard:
		m.addToast(toastOK, "saved the card of “"+a.Title+"”")
	case msg.res.Ending != "":
		m.addToast(toastOK, title+" → "+shown(a)+"; attn is ending its "+m.harnessWord(msg.agent))
		return m.watchExit(msg.agent.ID, msg.res.Ending)
	case msg.res.Change == 0:
		m.addToast(toastInfo, title+" is "+shown(a)+" already")
	case msg.req.Process == model.ProcessKeep:
		m.addToast(toastOK, title+" → "+shown(a)+"; its "+m.harnessWord(msg.agent)+" runs on")
	case msg.action.Group == model.GroupStatus:
		m.addToast(toastOK, title+" → "+shown(a))
	default:
		m.addToast(toastOK, strings.ToLower(msg.action.Label)+": "+title)
	}
	return nil
}

// onWorkingRefusal handles done or drop refused because an attn-hosted
// agent's Claude is working, which the board hadn't seen yet. Over that agent
// with nothing else open, it asks whether to end it, as the key will now;
// otherwise it toasts the daemon's reason (busy) and that the key now asks.
// The refetch brings the agent's current state.
func (m Model) onWorkingRefusal(msg actedMsg, busy string) (tea.Model, tea.Cmd) {
	if a, ok := m.current(); ok && a.ID == msg.agent.ID && !m.overlaid() {
		m.form = &form{action: msg.action, agent: a, busy: busy}
		return m, m.requestFetch()
	}
	text := busy
	if says := m.keys.says(msg.action.Name, "asks whether to end it"); says != "" {
		text += "; " + says
	}
	m.addToast(toastErr, text)
	return m, m.requestFetch()
}

// broughtBack handles an agent brought back from Archived (resumed, parked or
// waiting): it becomes the board's selection, and the toast says text. A kept
// board search might hide it, so it is cleared, saying so.
func (m *Model) broughtBack(a model.Agent, text string) tea.Cmd {
	m.selID = a.ID
	if !m.search.on() {
		m.addToast(toastOK, text)
		return nil
	}
	m.addToast(toastOK, text+"; the board's search is cleared, to show it")
	return m.clearBoardSearch()
}

// onEndedRefusal handles a resume refused because the agent's process ended,
// which the board hadn't seen yet. A toast would wrap the pick-up commands,
// so over that agent with nothing else open it shows the panel, as u will
// now. If you've moved on or opened something over it, a toast says what u
// now does instead. The refetch brings the agent the panel then shows.
func (m Model) onEndedRefusal(msg actedMsg) (tea.Model, tea.Cmd) {
	if a, ok := m.current(); ok && a.ID == msg.agent.ID && !m.overlaid() {
		a.Activity = model.ActivityEnded
		m.pickUp = &a
	} else {
		text := fmt.Sprintf("%s “%s”: its process has ended", strings.ToLower(msg.action.Label), msg.agent.Title)
		if says := m.keys.says(model.ActionResume, "shows how to pick it up"); says != "" {
			text += "; " + says
		}
		m.addToast(toastErr, text)
	}
	return m, m.requestFetch()
}

// followPickUp keeps the pick-up panel on its agent as last fetched, so its
// commands name the conversation the daemon has now. If the process is alive
// again (brought back some other way), the panel closes.
func (m *Model) followPickUp() {
	if m.pickUp == nil {
		return
	}
	a, ok := m.agentNow(m.pickUp.ID)
	switch {
	case !ok:
	case live(a):
		m.pickUp = nil
	default:
		// Whether resume is offered or not, the daemon listed it because it can't
		// resume the agent here.
		m.pickUp = &a
	}
}

// agentNow is agent id as last fetched: in its own view, on the board, or in
// Archived.
func (m Model) agentNow(id string) (model.Agent, bool) {
	if m.open.id == id && m.open.have {
		return m.open.detail.Agent, true
	}
	if ci, ri, ok := m.find(id); ok {
		return m.board.Columns[ci].Rows[ri], true
	}
	if i := slices.IndexFunc(m.archived.list.Agents, func(a model.Agent) bool { return a.ID == id }); i >= 0 {
		return m.archived.list.Agents[i], true
	}
	return model.Agent{}, false
}

// shown is how a toast states an agent's state: what you set, in the card's
// words, or an active agent's activity.
func shown(a model.Agent) string {
	if a.Intent == model.IntentActive {
		return a.Display.Label
	}
	return a.Detail
}
