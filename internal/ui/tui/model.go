// Package tui is the attn board: a Bubble Tea program that shows what the
// daemon's API serves, in the order it serves it, and says plainly when it
// can't trust that or has lost the daemon. Its action keys come from the
// daemon's action registry. It never starts the daemon itself: a stopped
// daemon stays visibly stopped.
package tui

import (
	"context"
	"io/fs"
	"os"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
	"github.com/samsar/attn/internal/textutil"
)

// fetchTimeout bounds one refetch of the board and status, one fetch of the
// Archived view, and one action.
const fetchTimeout = 10 * time.Second

// API is the daemon API the board uses.
type API interface {
	Board(ctx context.Context, search string) (model.Board, error)
	Status(ctx context.Context) (model.Status, error)
	Usage(ctx context.Context) (model.Usage, error)
	Actions(ctx context.Context) ([]model.Action, error)
	Act(ctx context.Context, id, action string, req model.ActionRequest, key string) (model.ActionResult, error)
	Agent(ctx context.Context, id string) (model.AgentDetail, error)
	Card(ctx context.Context, id string, since *int64) (model.Card, error)
	WriteCard(ctx context.Context, id string, p model.CardPatch) (model.Card, error)
	Facts(ctx context.Context, id string, since time.Time) (model.Facts, error)
	Process(ctx context.Context, id string) (model.Process, error)
	Archived(ctx context.Context, search string) (model.Archived, error)
	Search(ctx context.Context, query string, limit int) (model.Found, error)
	Keys(ctx context.Context) (model.KeyMap, error)
	ChangeKeys(ctx context.Context, change model.KeyChange) (model.KeyMap, error)
	Transcript(ctx context.Context, id string, q model.TranscriptQuery) (model.Transcript, error)
	ConversationTranscript(ctx context.Context, session string, q model.TranscriptQuery) (model.Transcript, error)
	Matches(ctx context.Context, id string, q model.MatchQuery) (model.Matches, error)
	ConversationMatches(ctx context.Context, session string, q model.MatchQuery) (model.Matches, error)
	Conversations(ctx context.Context, id string) (model.Conversations, error)
	Events(ctx context.Context, id string, before int64, limit int) (model.AgentEvents, error)
	Work(ctx context.Context, id string) (model.Work, error)
	StartRun(ctx context.Context, req model.RunRequest, key string) (model.RunResult, error)
	Chief(ctx context.Context) (model.Chief, error)
	Memory(ctx context.Context) (model.Memory, error)
	MemoryNotes(ctx context.Context, q model.NotesQuery) (model.MemoryNotes, error)
	Forget(ctx context.Context, req model.ForgetRequest) (model.Forgotten, error)
	Library(ctx context.Context, search string) (model.Library, error)
	LibraryItem(ctx context.Context, kind, name string) (model.LibraryText, error)
	WriteLibraryItem(ctx context.Context, kind, name, text, version string) (model.LibraryItem, error)
	RemoveLibraryItem(ctx context.Context, kind, name, version string) (model.LibraryRemoved, error)
	StartChief(ctx context.Context, req model.ChiefRequest, key string) (model.Chief, error)
	Restart(ctx context.Context, id string, req model.RestartRequest, key string) (model.Operation, error)
	RestartAll(ctx context.Context, req model.RestartRequest, key string) (model.Restarts, error)
	CancelRestart(ctx context.Context, id string) (model.Operation, error)
	MovePreview(ctx context.Context, id string) (model.MovePreview, error)
	Move(ctx context.Context, id, key string) (model.Operation, error)
	CancelMove(ctx context.Context, id string) (model.Operation, error)
	Operation(ctx context.Context, id string, wait time.Duration) (model.Operation, error)
	Hosts(ctx context.Context) (model.Hosts, error)
	Providers(ctx context.Context) (model.Providers, error)
	AskedStar(ctx context.Context) (model.Ask, error)
	Proposals(ctx context.Context, q model.ProposalsQuery) (model.Proposals, error)
	UndoInstructions(ctx context.Context, version int64) (model.Chief, error)
	AcceptProposal(ctx context.Context, id string, req model.AcceptRequest) (model.ProposalAnswer, error)
	DeclineProposal(ctx context.Context, id string) (model.ProposalAnswer, error)
	Tasks(ctx context.Context) (model.Tasks, error)
	Task(ctx context.Context, id string) (model.TaskDetail, error)
	CancelTask(ctx context.Context, id string) (model.Task, error)
	AnswerChief(ctx context.Context, id int64, text string) (model.Chief, error)
}

// Model is the board's state. Every string in it that came from the API has
// passed through textutil.Clean.
type Model struct {
	// ctx bounds the requests the model starts, since Bubble Tea commands get no
	// context of their own.
	ctx   context.Context
	api   API
	focus Focuser
	// here is the board's terminal, which opens attn-hosted agents in its tabs
	// and splits.
	here  Opener
	clock func() time.Time
	// left is the agent the narrow board's selection left by itself, while that is
	// said or waits to be, and leftGen counts those said.
	left    *leaving
	leftGen int
	// after returns a command delivering msg after d; nil means tea.Tick.
	after func(d time.Duration, msg tea.Msg) tea.Cmd
	pal   palette

	// actions is the daemon's action registry, fetched with the first board;
	// keys is the daemon's keymap, fetched with each board.
	actions []model.Action
	keys    keymap
	// mouse is the daemon-served mouse setting; scroll tracks what the board
	// sent of alternate scroll mode, through which the wheel arrives when mouse
	// events aren't reported (wheel.go).
	mouse  model.Mouse
	scroll altScroll
	// termShowsStatus: the terminal answered the program status probe, so its tab
	// shows what needs you (tabstatus.go).
	termShowsStatus bool
	// relaunch is the command that brings the board back once its terminal
	// restarts (relaunch.go), nil for none.
	relaunch []string
	// syncs: the terminal supports synchronized updates, which Bubble Tea draws
	// in and the board holds across handovers (screen.go); drawing is how Bubble
	// Tea draws, reused for lastFrame; out is the terminal writer, nil in tests
	// without one; titled is the last title set (title.go), "" before any.
	syncs   bool
	drawing drawing
	out     *screen
	titled  string
	// theme is the daemon-served color scheme and termBg what the board knows of
	// the terminal's background (scheme.go); pal is the resulting palette.
	// savingTheme is a theme being saved, drawn until the daemon answers so Enter
	// keeps the preview rather than flashing the old one. settingsServed: the
	// daemon accepts mouse and theme changes (older ones don't).
	theme          model.Theme
	termBg         background
	savingTheme    model.Theme
	settingsServed bool
	// statusLine is where tmux's status line goes in the terminals the board
	// opens agents in, daemon-served and switched with b; statusLineServed: the
	// daemon accepts changes to it.
	statusLine       model.StatusLine
	statusLineServed bool
	// view is zen or full (zen.go), daemon-served and switched by the zen key;
	// savingView is a switch the daemon hasn't confirmed, shown meanwhile;
	// viewServed: the daemon accepts view changes.
	view       model.View
	savingView model.View
	viewServed bool
	form       *form   // the action being asked for, if any
	editor     *editor // the card being edited, if any
	// moving is a move into attn's tmux being confirmed (move.go).
	moving *moveConfirm
	// picker is the open new-agent folder picker. homeDir is shown as ~; environ
	// is the board's environment, passed to new agents as attn new does; stat
	// checks the picked folder (os.Stat outside tests). looks numbers the
	// checks, so an answer for a closed picker is dropped.
	picker  *folderPicker
	homeDir string
	// started is where the picker last started an agent, which it opens on
	// next; keepsStart keeps it for the next board, nil where nothing does.
	started    Start
	keepsStart func(Start) error
	// hosts is every host the daemon holds, this Mac first, as last fetched:
	// where N starts an agent, how a host's agent is reached, and what Hosts
	// shows; hostsErr is why the last read of them failed, until one works.
	hosts    []model.Host
	hostsErr string
	// unheld is the machines attn made at a provider that no host holds, read
	// with the hosts. adds is the hosts this board is adding, or failed to,
	// oldest first, and hostForm the form that asks for one while it is open
	// (addhost.go). act is what it does to a host the daemon holds now, nil
	// for nothing, and destroying the host it asks whether to destroy
	// (hostacts.go). runs runs the command of either (hostadds.go).
	unheld   []model.KeptMachine
	adds     []hostAdd
	hostForm *hostForm
	act      map[string]*hostAct
	runs     *hostRunner
	// quits is termBg.quitting as a handover sees it (unlessQuitting).
	quits *atomic.Bool
	// destroying is nil while nothing is asked.
	destroying *hostAct
	// keyForm is the form that asks whether to replace a host's key that
	// changed, while it is open (hostkey.go).
	keyForm *keyForm
	// providers is what the daemon's providers can make, nil before they were
	// read, and providersErr why the last read failed. They are read once per
	// connection (providersRead), as another daemon may have others.
	providers     []model.Provider
	providersErr  string
	providersRead bool
	environ       func() []string
	stat          func(string) (fs.FileInfo, error)
	looks         int
	toasts        []toast // newest last
	// help is the keys overlay (?), while shown.
	help keysHelp
	// command is the command palette, while open; recent is the ids of rows run
	// from it lately, newest first, which it ranks first.
	command commandPalette
	recent  []string

	// archived is the Archived view, one level in from the board, while open;
	// open is the agent shown full screen, one level in from either (empty id
	// otherwise).
	archived archivedView
	open     agentView
	// chief is the last fetched chief of staff desk (the zero desk from a daemon
	// without one); chiefOpen: its view, at level chiefIn, or its memory
	// (mem.open), shows (chief.go); chiefRow is the row its view's cursor is on.
	chief     model.Chief
	chiefOpen bool
	chiefIn   chiefLevel
	chiefRow  int
	// deck is where you are in the cards of the chief's view (cards.go).
	deck cardsView
	// tasks is what you asked the chief for as last read, which its view shows
	// (tasks.go); task is the task's page open one level in
	// (taskview.go), desk where you are on the desk's and deskRead what that page
	// read of it (deskview.go), and callingOff the task asked about calling off,
	// nil while nothing is asked.
	tasks      tasksView
	task       taskPage
	desk       deskPage
	deskRead   deskRead
	callingOff *model.Task
	// proposals are the chief's open proposals as last read (proposals.go),
	// which are cards in its view.
	proposals proposalsView
	// mem is the chief's memory, kept for the board's run and shown in the
	// chief's frame while mem.open (memory.go); resuming is the earlier desk
	// asked about resuming.
	mem      memoryView
	resuming *model.ChiefDeskPast
	// hostView is Hosts and agentsView Agents, each kept for the board's
	// run and shown while open (hosts.go, agents.go).
	hostView   hostsView
	agentsView agentsView
	// said is Search, kept for the board's run and shown while open (said.go).
	said saidView
	// library is your library, kept for the board's run and shown while open
	// (library.go); newItem is the form that asks for a new item, and removing
	// the item asked whether to remove, each nil while nothing is asked
	// (libraryacts.go). edits hands your editor the board's terminal
	// (terminal.NewEditor outside tests).
	library  libraryView
	newItem  *itemForm
	removing *model.LibraryItem
	edits    func(ctx context.Context, argv []string) *terminal.Handover

	// setup is what the board knows of attn's setup, and its panel (setup.go).
	setup setupState
	// renews is the board opening itself again after an upgrade (renew.go).
	renews renewal
	// leadsNew has an empty board say first that N starts an agent: where Enter
	// may not reach a tab of yours.
	leadsNew bool

	// star is where the board's run is with the ask for a star; browse opens
	// a URL in your browser, which Run sets (star.go).
	star   starState
	browse func(ctx context.Context, url string) error
	// timestamps: transcripts show each record's time. transcriptGen numbers
	// opened transcripts, so a read for one since closed is dropped.
	timestamps    bool
	transcriptGen int
	// findGen numbers the words searched for in transcripts, and finding is the
	// search in flight, nil for none (find.go).
	findGen int
	finding *finding
	// exits is the run of each agent, by its id, whose process attn ends and
	// the board watches exit, or has said hasn't (exit.go).
	exits map[string]string
	// pickUp is the agent whose pick-up panel is shown.
	pickUp *model.Agent
	// search is the board's search, typed or kept: every column shows only its
	// matches. firstMatch: the next board for fresh words selects its first
	// match. searchUnsupported: the daemon ignored the words (older than board
	// search), so the board is fetched without them until it reconnects.
	search            search
	firstMatch        bool
	searchUnsupported bool

	w, h int
	now  time.Time

	board    model.Board
	status   model.Status
	usage    model.Usage
	haveData bool
	dataAt   time.Time // when the board shown was fetched
	fetchErr string    // the last refetch's error, until one succeeds

	// outdated reports whether the daemon runs a newer build of this attn, which
	// only reopening the board picks up; nil never does. It reads the disk, so it
	// runs with the fetch, outside Update.
	outdated func(model.DaemonInfo) bool
	oldBuild bool // the last fetch found the daemon a newer build

	fetching bool // a refetch is in flight
	refetch  bool // a change arrived during it: fetch once more
	// opening is the Enter, b or s in flight, one at a time; openings numbers
	// them.
	opening  *opening
	openings int
	// archivedFetching: an Archived-only fetch is in flight; archivedAgain: the
	// search changed during it, so fetch once more.
	archivedFetching bool
	archivedAgain    bool

	disconnectedAt time.Time // zero while connected
	// stale: the daemon went away after the shown board was fetched, so its
	// counts may be outdated until a board fetched after reconnecting arrives;
	// the tab status says nothing meanwhile (tabstatus.go).
	stale bool

	col    int
	rows   []int // the selected row in each column
	starts []int // each column's first visible row
	selID  string
}

// newModel is the board before any data, using api, focusing agents' tabs
// through focus, and opening attn-hosted agents in here. It starts with the
// default mouse setting (wheel, which Init sets alternate scroll mode for)
// and the default theme (auto).
func newModel(ctx context.Context, api API, focus Focuser, here Opener, clock func() time.Time) Model {
	m := Model{ctx: ctx, api: api, focus: focus, here: here, clock: clock, pal: darkPalette(), now: clock(), fetching: true, keys: defaultKeymap(nil),
		mouse: model.MouseWheel, theme: model.ThemeAuto, view: model.ViewZen, environ: os.Environ, stat: os.Stat, edits: terminal.NewEditor, runs: &hostRunner{}, quits: &atomic.Bool{}}
	if here != nil {
		m.relaunch = here.Relaunch()
	}
	return m
}

type (
	// dataMsg is a refetch's result: the board for search, the registry when
	// fetched, the Archived view while open, and the open agent's view when one
	// is.
	dataMsg struct {
		board  model.Board
		search string
		status model.Status
		// usage and keys are nil when they couldn't be fetched; the board keeps what
		// it had.
		usage    *model.Usage
		keys     *model.KeyMap
		actions  []model.Action
		archived *archivedMsg
		agent    *agentMsg
		card     *cardMsg
		// chief is the chief's desk, nil when it couldn't be fetched (an older
		// daemon), keeping what the board had.
		chief *model.Chief
		// proposals are the open proposals, read while the chief counts any
		// (readsProposals).
		proposals *proposalsMsg
		// tasks is what you asked the chief for, read while its view or one of
		// its agents shows (readsTasks), and task the one whose page is open.
		tasks *tasksMsg
		task  *taskMsg
		// hosts is every host the daemon holds, nil when it couldn't be fetched,
		// keeping what the board had; hostsErr is why. kept is the machines attn
		// made that none of them holds.
		hosts    []model.Host
		kept     []model.KeptMachine
		hostsErr error
		// providers are the daemon's, nil when they weren't asked for or couldn't
		// be read; providersErr is why.
		providers    []model.Provider
		providersErr error
		oldBuild     bool
		err          error
		at           time.Time
	}
	// actedMsg is an action's result.
	actedMsg struct {
		action model.Action
		agent  model.Agent // as it was when asked
		req    model.ActionRequest
		res    model.ActionResult
		err    error
	}
	tickMsg time.Time
	// connectedMsg: the watch stream (re)connected.
	connectedMsg struct{}
	// noticeMsg: the watch stream sent a reset or a change.
	noticeMsg struct{ event client.Event }
	// disconnectedMsg: the watch stream ended, failed or went quiet.
	disconnectedMsg struct {
		err string
		at  time.Time
	}
)

// Init fetches the board, starts the clock, queries the terminal's background
// and enables scheme notices (scheme.go), probes for program status support
// (tabstatus.go), and queries then sets alternate scroll mode (wheel.go).
func (m Model) Init() tea.Cmd {
	return tea.Batch(m.fetchCmd(), tick(), tea.RequestBackgroundColor, tea.Raw(ansi.SetModeLightDark), tea.RequestProgramStatusSupport, tea.Raw(startScroll()))
}

// tick is the clock: once a second, so relative times age.
func tick() tea.Cmd {
	return tickAfter(time.Second)
}

func tickAfter(d time.Duration) tea.Cmd {
	return tea.Tick(d, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// nextTick schedules the next clock tick adaptively: 1s when a displayed
// relative timestamp is under 1m, a toast is expiring soon, or the star ask
// is pending; otherwise right when the soonest displayed minute timestamp or
// toast changes (capped at 60s), avoiding idle 1Hz full-screen redraws.
func (m Model) nextTick() tea.Cmd {
	return tickAfter(m.nextTickDelay())
}

func (m Model) nextTickDelay() time.Duration {
	// Cap idle tick at toastFor (4s) so any newly added toast is checked
	// promptly without adding extra commands to Update.
	const maxIdleTick = toastFor
	if m.star == starUnasked && m.board.AskStar {
		return time.Second
	}
	wait := maxIdleTick
	shorten := func(d time.Duration) {
		if d < wait {
			wait = d
		}
	}
	considerAge := func(t time.Time) {
		if t.IsZero() {
			return
		}
		age := m.now.Sub(t)
		if age < time.Minute {
			wait = time.Second
			return
		}
		// FormatSince flips on minute boundaries between 1m and 1h.
		if age < time.Hour {
			shorten(max(time.Minute-age%time.Minute, time.Second))
		}
	}
	for _, ts := range m.toasts {
		if ts.held {
			continue
		}
		rem := ts.at.Add(ts.life()).Sub(m.now)
		if rem <= time.Second {
			return time.Second
		}
		shorten(rem)
	}
	for _, c := range m.board.Columns {
		for _, a := range c.Rows {
			considerAge(a.Since)
			if wait <= time.Second {
				return time.Second
			}
		}
	}
	if m.archived.open {
		for _, a := range m.archived.list.Agents {
			if a.Left != nil {
				considerAge(a.Left.At)
				if wait <= time.Second {
					return time.Second
				}
			}
		}
	}
	return max(wait, time.Second)
}

// later delivers msg after d.
func (m Model) later(d time.Duration, msg tea.Msg) tea.Cmd {
	if m.after != nil {
		return m.after(d, msg)
	}
	return tea.Tick(d, func(time.Time) tea.Msg { return msg })
}

// fetchCmd refetches the board (for its search), status, usage, keys and the
// chief's desk, plus the registry until
// the board has it and the providers until it has this daemon's; the chief's
// tasks while they show (readsTasks), and the one whose page is open; the Archived
// view while open; and the open agent's view and card, with facts while its
// Overview shows (cardAsk). A registry, providers, usage
// or keys that can't be fetched (say, an older daemon still running) leave
// the board as it was and are retried next time; they never keep the board
// from showing.
func (m Model) fetchCmd() tea.Cmd {
	ctx, api, clock, registry, outdated, open := m.ctx, m.api, m.clock, m.actions == nil, m.outdated, m.open.id
	cardAsk, providersRead := m.open.cardAsk(true, m.overview()), m.providersRead
	tasks, task := m.readsTasks(), m.readsTask()
	archived, archivedWords, boardWords := m.archived.open, m.archived.search.words(), m.boardWords()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		msg := dataMsg{search: boardWords}
		if registry {
			if actions, err := api.Actions(ctx); err == nil {
				msg.actions = actions
			}
		}
		if msg.board, msg.err = api.Board(ctx, boardWords); msg.err != nil {
			return msg
		}
		if msg.status, msg.err = api.Status(ctx); msg.err != nil {
			return msg
		}
		if usage, err := api.Usage(ctx); err == nil {
			msg.usage = &usage
		}
		if km, err := api.Keys(ctx); err == nil {
			msg.keys = &km
		}
		if ch, err := api.Chief(ctx); err == nil {
			msg.chief = &ch
		}
		if readsProposals(msg.chief) {
			msg.proposals = fetchProposals(ctx, api)
		}
		if tasks {
			msg.tasks = fetchTasks(ctx, api)
		}
		if task != "" {
			msg.task = fetchTask(ctx, api, task)
		}
		if hosts, err := api.Hosts(ctx); err == nil {
			msg.hosts, msg.kept = cleanHosts(hosts.Hosts), cleanKept(hosts.Kept)
		} else {
			msg.hostsErr = err
		}
		if !providersRead {
			served, err := api.Providers(ctx)
			msg.providers, msg.providersErr = cleanProviders(served.Providers), err
		}
		if archived {
			list, err := api.Archived(ctx, archivedWords)
			msg.archived = &archivedMsg{search: archivedWords, list: list, err: err}
		}
		if open != "" {
			a := fetchAgent(ctx, api, open)
			c := cardAsk.fetch(ctx, api)
			msg.agent, msg.card = &a, &c
		}
		msg.oldBuild = outdated != nil && outdated(msg.status.Daemon)
		msg.at = clock()
		return msg
	}
}

// requestFetch refetches, or, with one in flight, schedules exactly one more
// after it.
func (m *Model) requestFetch() tea.Cmd {
	if m.fetching {
		m.refetch = true
		return nil
	}
	m.fetching = true
	return m.fetchCmd()
}

// setData takes in the cleaned API data and moves the selection to wherever
// the selected agent went (on a narrow screen, see stay), or to the first match
// of a fresh search. A nil board or usage leaves the shown one unchanged.
func (m *Model) setData(board *model.Board, status model.Status, usage *model.Usage, at time.Time) {
	var selected model.Agent
	newWords := false
	if board != nil {
		was := m.board
		selected, _ = m.selected()
		m.board = cleanBoard(*board)
		newWords = was.Search != m.board.Search
		m.stay(was)
		// A board fetched while the stream is down may predate the outage; only one
		// fetched after reconnecting is fresh.
		if m.disconnectedAt.IsZero() {
			m.stale = false
		}
	}
	m.status = cleanStatus(status)
	if usage != nil {
		m.usage = cleanUsage(*usage)
	}
	m.haveData, m.dataAt, m.fetchErr = true, at, ""
	m.follow()
	if !newWords {
		m.leaves(selected)
	}
	if board != nil && m.firstMatch {
		m.selectFirstMatch()
	}
}

// follow keeps the selection on the selected agent: focus moves to its
// column and row; if it is gone, the column stays and the row is clamped.
func (m *Model) follow() {
	n := len(m.board.Columns)
	m.rows = resize(m.rows, n)
	m.starts = resize(m.starts, n)
	m.col = max(min(m.col, n-1), 0)
	if ci, ri, ok := m.find(m.selID); ok {
		m.col, m.rows[ci] = ci, ri
	}
	for i, c := range m.board.Columns {
		m.rows[i] = max(min(m.rows[i], len(c.Rows)-1), 0)
	}
	m.track()
}

func (m Model) find(id string) (col, row int, ok bool) {
	if id == "" {
		return 0, 0, false
	}
	for ci, c := range m.board.Columns {
		for ri, a := range c.Rows {
			if a.ID == id {
				return ci, ri, true
			}
		}
	}
	return 0, 0, false
}

// track records the agent under the cursor and scrolls it into view.
func (m *Model) track() {
	m.selID = ""
	if a, ok := m.selected(); ok {
		m.selID = a.ID
	}
	d, columnH := m.density()
	for i, c := range m.board.Columns {
		m.starts[i], _ = d.stack().window(len(c.Rows), columnH, m.rows[i], m.starts[i])
	}
}

func (m Model) selected() (model.Agent, bool) {
	if m.col >= len(m.board.Columns) {
		return model.Agent{}, false
	}
	rows := m.board.Columns[m.col].Rows
	if r := m.rows[m.col]; r < len(rows) {
		return rows[r], true
	}
	return model.Agent{}, false
}

func resize(s []int, n int) []int {
	for len(s) < n {
		s = append(s, 0)
	}
	return s[:n]
}

// cleanBoard passes every string from the API through textutil.Clean before
// anything draws it, whatever the daemon already did.
func cleanBoard(b model.Board) model.Board {
	cols := make([]model.Column, len(b.Columns))
	for i, c := range b.Columns {
		c.Label, c.Glyph = clean(c.Label), clean(c.Glyph)
		rows := make([]model.Agent, len(c.Rows))
		for j, a := range c.Rows {
			rows[j] = cleanAgent(a)
		}
		c.Rows = rows
		cols[i] = c
	}
	b.Columns = cols
	b.Search, b.Installed = clean(b.Search), clean(b.Installed)
	return b
}

func cleanAgent(a model.Agent) model.Agent {
	a.ID, a.Title, a.Folder, a.Detail, a.TTY, a.Host = clean(a.ID), clean(a.Title), clean(a.Folder), clean(a.Detail), clean(a.TTY), clean(a.Host)
	a.SessionTitle, a.Goal, a.DoneWhen, a.Cwd = clean(a.SessionTitle), clean(a.Goal), clean(a.DoneWhen), clean(a.Cwd)
	a.SessionID, a.Model, a.Version, a.Task = clean(a.SessionID), clean(a.Model), clean(a.Version), clean(a.Task)
	a.Display.Glyph, a.Display.Label = clean(a.Display.Glyph), clean(a.Display.Label)
	if r := a.Restart; r != nil {
		cleaned := *r
		cleaned.Operation, cleaned.Version, cleaned.Waits = clean(r.Operation), clean(r.Version), clean(r.Waits)
		a.Restart = &cleaned
	}
	return a
}

func cleanActions(actions []model.Action) []model.Action {
	out := make([]model.Action, len(actions))
	for i, a := range actions {
		a.Key, a.Label = clean(a.Key), clean(a.Label)
		params := make([]model.Param, len(a.Params))
		for j, p := range a.Params {
			p.Label = clean(p.Label)
			choices := make([]model.Choice, len(p.Choices))
			for k, c := range p.Choices {
				c.Label = clean(c.Label)
				choices[k] = c
			}
			p.Choices = choices
			params[j] = p
		}
		a.Params = params
		out[i] = a
	}
	return out
}

func cleanStatus(s model.Status) model.Status {
	s.Trust.Summary = clean(s.Trust.Summary)
	return s
}

func cleanUsage(u model.Usage) model.Usage {
	accounts := make([]model.AccountUsage, len(u.Accounts))
	for i, a := range u.Accounts {
		// The only words of it the board shows: windows go by their length.
		a.Harness, a.ConfigDir = clean(a.Harness), clean(a.ConfigDir)
		accounts[i] = a
	}
	u.Accounts = accounts
	return u
}

func clean(s string) string { return textutil.Clean(s, 0) }

// cleanHosts is hosts with every string the board shows of each cleaned:
// its name, why it is down, its destination and home, a provider's machine
// and its words, its node, how it is kept, its tmux, an upgrade, a gap in
// its log and its harnesses. Never nil.
func cleanHosts(hosts []model.Host) []model.Host {
	out := make([]model.Host, 0, len(hosts))
	for _, h := range hosts {
		c := model.Host{Name: clean(h.Name), Kind: h.Kind, State: h.State, Since: h.Since, Why: clean(h.Why), NeedsLogin: h.NeedsLogin, TooManyKeys: h.TooManyKeys,
			KeyChanged: h.KeyChanged,
			SSH:        clean(h.SSH), Home: clean(h.Home),
			Provider: clean(h.Provider), Machine: clean(h.Machine), MachineState: h.MachineState, MachineSince: h.MachineSince, LeftS: h.LeftS,
			Location: clean(h.Location), MachineKind: clean(h.MachineKind), Ours: h.Ours, MachineWhy: clean(h.MachineWhy),
			MachineUnlisted: h.MachineUnlisted, ProviderFailing: clean(h.ProviderFailing)}
		if n := h.Node; n != nil {
			c.Node = &model.HostNode{ID: clean(n.ID), Machine: clean(n.Machine), OS: clean(n.OS), Arch: clean(n.Arch),
				Version: clean(n.Version), Commit: clean(n.Commit), Hash: clean(n.Hash), SkewMS: n.SkewMS}
		}
		if k := h.Kept; k != nil {
			c.Kept = &model.HostKept{By: clean(k.By), Unit: clean(k.Unit)}
		}
		if t := h.Tmux; t != nil {
			c.Tmux = &model.HostTmux{Version: clean(t.Version), Starts: t.Starts, Why: clean(t.Why), Own: clean(t.Own)}
		}
		if u := h.Upgrade; u != nil {
			c.Upgrade = &model.HostUpgrade{To: clean(u.To), Step: clean(u.Step), Since: u.Since, Failed: clean(u.Failed)}
		}
		if g := h.Gap; g != nil {
			c.Gap = &model.HostGap{From: g.From, To: g.To, Records: g.Records, Why: clean(g.Why)}
		}
		for _, hh := range h.Harnesses {
			there := model.HostHarness{ID: clean(hh.ID), Name: clean(hh.Name), Missing: hh.Missing, Version: clean(hh.Version),
				ServerVersion: clean(hh.ServerVersion), SignedIn: hh.SignedIn, Method: clean(hh.Method), Hooks: hh.Hooks, HooksWaiting: clean(hh.HooksWaiting), HooksUnsure: clean(hh.HooksUnsure)}
			if a := hh.Accounts; a != nil {
				there.Accounts = &model.HostAccounts{Count: a.Count}
				for _, to := range a.To {
					there.Accounts.To = append(there.Accounts.To, clean(to))
				}
			}
			c.Harnesses = append(c.Harnesses, there)
		}
		out = append(out, c)
	}
	return out
}

// cleanKept is the kept machines with every string of each cleaned.
func cleanKept(kept []model.KeptMachine) []model.KeptMachine {
	out := make([]model.KeptMachine, len(kept))
	for i, k := range kept {
		out[i] = model.KeptMachine{Provider: clean(k.Provider), Machine: clean(k.Machine), Name: clean(k.Name),
			State: model.MachineState(clean(string(k.State))), Location: clean(k.Location), Kind: clean(k.Kind)}
	}
	return out
}

// cleanProviders is the providers with every string the board shows of each
// cleaned. Never nil.
func cleanProviders(providers []model.Provider) []model.Provider {
	out := make([]model.Provider, len(providers))
	for i, p := range providers {
		options := make([]model.ProviderOption, len(p.Options))
		for j, o := range p.Options {
			options[j] = model.ProviderOption{Name: clean(o.Name), Kind: o.Kind, Words: clean(o.Words)}
		}
		p.Name, p.Options = clean(p.Name), options
		out[i] = p
	}
	return out
}

// cleanErr is an error as the status bar shows it.
func cleanErr(err error) string { return textutil.Clean(err.Error(), 200) }
