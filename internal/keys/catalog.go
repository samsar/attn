package keys

import (
	"slices"

	"github.com/samsar/attn/internal/model"
)

// The board's own binding names, used in config.yaml's keys: section
// alongside the registry's action names.
const (
	MoveLeft     = "move_left"
	MoveRight    = "move_right"
	MoveDown     = "move_down"
	MoveUp       = "move_up"
	First        = "first"
	Last         = "last"
	PageDown     = "page_down"
	PageUp       = "page_up"
	NextNeedsYou = "next_needs_you"
	Details      = "details"
	Archived     = "archived"
	Search       = "search"
	Previous     = "previous_agent"
	Next         = "next_agent"
	GoToTab      = "go_to_tab"
	Back         = "back"
	Help         = "help"
	Quit         = "quit"
	// Setup opens attn's setup, as attn setup does, or puts attn's hooks back
	// where they were taken out.
	Setup = "setup"
	// Rebind and Reset belong to the keys view (?): they rebind the selected
	// key and restore its defaults.
	Rebind = "rebind"
	Reset  = "reset"
	// Transcript opens the selected agent on its Transcript tab, from the
	// board and Archived, like k9s's logs.
	Transcript = "transcript"
	// The agent view's tabs: next, previous, and each directly.
	NextTab          = "next_tab"
	PreviousTab      = "previous_tab"
	OverviewTab      = "overview_tab"
	TranscriptTab    = "transcript_tab"
	ConversationsTab = "conversations_tab"
	EventsTab        = "events_tab"
	BackgroundTab    = "background_tab"
	// Transcript bindings: toggle timestamps, follow again, and show or fold
	// a tool's whole output; and go to the next and the previous match of the
	// search in it.
	Timestamps    = "timestamps"
	Follow        = "follow"
	Expand        = "expand"
	NextMatch     = "next_match"
	PreviousMatch = "previous_match"
	// OpenConversation opens the transcript of the conversation selected on
	// the Conversations tab, or of the one found, at the message selected, in
	// Search.
	OpenConversation = "open_conversation"
	// OpenWork opens the transcript or output of the background work selected
	// on the Background tab.
	OpenWork = "open_work"
	// Palette opens the command palette, one search over views, agent
	// actions, agents, themes and settings.
	Palette = "palette"
	// Zen toggles every screen between the minimal zen view and the full one,
	// saving the choice in config.yaml's view:.
	Zen = "zen"
	// Split opens a hosted agent in a split beside the board; Shell opens a
	// shell in the agent's folder there.
	Split = "split"
	Shell = "shell"
	// New picks a folder, starts an agent there in attn's tmux and opens it
	// as Enter does, like attn new.
	New = "new"
	// OpenTab opens a hosted agent in a tab, or goes to the terminal showing
	// it, where Enter opens it in the board's terminal. For other agents it
	// does what Enter does: go to their tab.
	OpenTab = "open_tab"
	// Chief shows the chief of staff's desk in the board's place, starting it
	// if none runs.
	Chief = "chief"
	// OpenChiefItem goes to what is selected in the chief's view: a task's agent,
	// as Enter does on the board, or its page while it has none; the agent of a
	// proposal; or an earlier desk, which it resumes after asking. A request folds
	// or opens.
	OpenChiefItem = "open_chief_item"
	// AnswerChief opens a line on the card of what the chief asks or tells you, for
	// your own words to it.
	AnswerChief  = "answer_chief"
	FirstInChief = "first_in_chief"
	// OpenTask opens the page of the task selected in the chief's view;
	// CallOffTask calls off a task with no agent yet, after asking, or drops the
	// agent of one that has it.
	OpenTask    = "open_task"
	CallOffTask = "call_off_task"
	// ForgetNote forgets the note selected in the chief's memory, after
	// asking.
	ForgetNote = "forget_note"
	// NewChief starts a new chief's desk from the desk's page, like attn chief
	// --new; the current one ends after its turn.
	NewChief = "new_chief"
	// TakeBackInstructions takes back the last change to the chief's
	// instructions, from the desk's page.
	TakeBackInstructions = "take_back_instructions"
	// AcceptProposal does what the chief's proposal shows, as you: the first
	// on an agent's Overview, or the one selected in the chief's view;
	// DeclineProposal declines it.
	AcceptProposal  = "accept_proposal"
	DeclineProposal = "decline_proposal"
	// OpenItem reads the library's item selected, one level in; EditItem opens
	// its file in your editor, NewItem adds one and RemoveItem takes it out,
	// after asking, like attn library show, edit, add and remove.
	OpenItem   = "open_item"
	EditItem   = "edit_item"
	NewItem    = "new_item"
	RemoveItem = "remove_item"
	// ViewBoard, ViewAgents, ViewHosts, ViewChief, ViewMemory, ViewSearch and
	// ViewLibrary switch between the top-level views: the board, every agent,
	// the hosts, the chief's view, the chief's memory, the search of
	// conversations and your library.
	ViewBoard   = "view_board"
	ViewAgents  = "view_agents"
	ViewHosts   = "view_hosts"
	ViewChief   = "view_chief"
	ViewMemory  = "view_memory"
	ViewSearch  = "view_search"
	ViewLibrary = "view_library"
	// HostAgents shows the agents of the host selected in Hosts, one level
	// in.
	HostAgents = "host_agents"
	// AddHost opens the form in Hosts that puts attn on a machine, a new one
	// at a provider or one ssh reaches, like attn host new and attn host add.
	AddHost = "add_host"
	// PauseHost, ResumeHost and DestroyHost pause, start and destroy the
	// machine of the host selected in Hosts, a provider's, like attn host
	// pause, start and destroy. On a direct SSH host, X instead asks to remove attn.
	PauseHost   = "pause_host"
	ResumeHost  = "resume_host"
	DestroyHost = "destroy_host"
	// SortTitle, SortFolder, SortHost, SortSince, SortAge and SortContext
	// sort a table of agents by that column, again the other way; SortOff
	// puts it back in attention order.
	SortTitle   = "sort_title"
	SortFolder  = "sort_folder"
	SortHost    = "sort_host"
	SortSince   = "sort_since"
	SortAge     = "sort_age"
	SortContext = "sort_context"
	SortOff     = "sort_off"
)

var (
	onBoard = []model.KeyView{model.KeyViewBoard}
	// inLists is where agents are listed to act on: the board, Archived and
	// every agent's table; inAgents is that table, and a host's agents.
	inLists  = []model.KeyView{model.KeyViewBoard, model.KeyViewAgents, model.KeyViewArchived}
	inAgents = []model.KeyView{model.KeyViewAgents}
	// inChief is the chief of staff's view; toChief is where its desk opens
	// from.
	inChief = []model.KeyView{model.KeyViewChief}
	toChief = []model.KeyView{model.KeyViewBoard, model.KeyViewChief}
	// answering is where the chief's proposals are answered: an agent's
	// Overview, and the chief's view.
	answering = []model.KeyView{model.KeyViewAgent, model.KeyViewChief}
	// inMemory is the chief's memory, and beside is both views beside the
	// board that are the chief's.
	inMemory = []model.KeyView{model.KeyViewMemory}
	beside   = slices.Concat(inChief, inMemory)
	// inHosts is every host attn holds, inSearch the search of conversations
	// and inLibrary your library, top-level views beside the board; aside is
	// every top-level view but the board.
	inHosts   = []model.KeyView{model.KeyViewHosts}
	inSearch  = []model.KeyView{model.KeyViewSearch}
	inLibrary = []model.KeyView{model.KeyViewLibrary}
	aside     = slices.Concat(beside, inHosts, inSearch, inLibrary)
	// InAgent is an agent's view, on any tab.
	InAgent   = []model.KeyView{model.KeyViewAgent, model.KeyViewTranscript, model.KeyViewConversations, model.KeyViewEvents, model.KeyViewBackground}
	scrolling = slices.Concat(inLists, InAgent, inKeys)
	onAgents  = slices.Concat(inLists, InAgent)
	goingBack = slices.Concat([]model.KeyView{model.KeyViewArchived}, inAgents, InAgent, inKeys, aside)
	inKeys    = []model.KeyView{model.KeyViewKeys}
	inRecords = []model.KeyView{model.KeyViewTranscript, model.KeyViewConversations, model.KeyViewEvents, model.KeyViewBackground}
	toFirst   = slices.Concat(inLists, inRecords)
	// toTop is the top-level views where First goes to the top: all but the
	// chief's (FirstInChief).
	toTop      = slices.Concat(inMemory, inHosts, inSearch, inLibrary)
	toTab      = []model.KeyView{model.KeyViewBoard, model.KeyViewArchived, model.KeyViewAgents, model.KeyViewAgent, model.KeyViewEvents}
	inReading  = []model.KeyView{model.KeyViewTranscript}
	inChoosing = []model.KeyView{model.KeyViewConversations}
	inWork     = []model.KeyView{model.KeyViewBackground}
	// paging is where page keys work: views one level in, whose lists can
	// outgrow the screen, but not the board, whose columns rarely do.
	paging = slices.Concat([]model.KeyView{model.KeyViewArchived}, inAgents, InAgent, inKeys, aside)
	// switching is where the view keys act: the top-level views and
	// Archived, never an agent's view, whose number keys pick its tabs.
	switching = slices.Concat(inLists, aside)
)

// board is the board's own bindings, ahead of the registry's actions.
//
//   - Down and up also scroll an agent's view and select in the keys view.
//   - Quit is the board's alone, since q goes back one level elsewhere;
//     ctrl+c quits anywhere.
//   - The palette and zen work wherever the keys view does, over it too.
//   - Enter opens an agent (hosted ones in the board's terminal, others in
//     their tab), except on a transcript, where it shows a tool's whole
//     output, and on the Conversations and Background tabs and in Search,
//     where it opens the selected item.
//   - l is a column right on the board and the Transcript tab in an
//     agent's view; t opens that tab from the board.
//   - N starts a new agent from the board, leaving n for deny. In a
//     transcript, where no agent starts, n and N go to the next match of its
//     search and the previous one, as in vim and less.
//   - ~ and ` (the same key unshifted) show the chief's desk from the board
//     and its view. There, what waits for you and the work are cards: Enter goes
//     to a task's agent, as it does elsewhere, g opens the task's page, r answers
//     the chief in your own words and X calls the task off or drops its agent, as X
//     drops one elsewhere. On a card that offers answers, their numbers pick one,
//     before the view keys. So home alone goes
//     to the top there. d is the desk itself, its earlier ones with it, and n
//     starts a new one.
//   - The chief's memory lists its notes: / searches them, x forgets the
//     one selected after asking.
//   - y accepts the chief's proposal and x declines it, on an agent's
//     Overview (its first) and in the chief's view (the one selected); x
//     is memory's forget only in memory, a view of its own.
//   - 1 to 7 switch between the board, every agent, the hosts, the
//     chief's view, its memory, the search of conversations and your library,
//     as numbered views do. In an agent's view the numbers pick its tabs
//     instead.
//   - In the library, Enter reads the item selected, / finds by any word in
//     one, e edits it, as it edits an agent's card, n adds one and X removes
//     it, as it drops an agent elsewhere.
//   - Every agent's table takes a row's keys from the board, with search,
//     paging and q back.
//   - In Hosts, Enter shows the host's agents and d its details, one level
//     in; N starts a new agent on the host selected and A adds a host. p
//     pauses the host selected, u resumes it and X destroys it, as they
//     park, resume and drop an agent elsewhere.
//   - A table of agents sorts by a column on its capital (T title, W where
//     its folder is, H host, S since, A age, C context), the same key again
//     reversing it, and 0 puts it back in attention order.
//   - ctrl+f/ctrl+b and pgdown/pgup page, as in less and vim, wherever a
//     list can outgrow the screen; a text field keeps them for its cursor.
var board = []model.Binding{
	{Name: MoveLeft, Label: "Column left", Defaults: []string{"h", "left"}, Views: onBoard},
	{Name: MoveRight, Label: "Column right", Defaults: []string{"l", "right"}, Views: onBoard},
	{Name: MoveDown, Label: "Move down", Defaults: []string{"j", "down"}, Views: slices.Concat(scrolling, aside)},
	{Name: MoveUp, Label: "Move up", Defaults: []string{"k", "up"}, Views: slices.Concat(scrolling, aside)},
	{Name: First, Label: "First", Defaults: []string{"g", "home"}, Views: slices.Concat(toFirst, toTop)},
	{Name: Last, Label: "Last", Defaults: []string{"G", "end"}, Views: slices.Concat(toFirst, aside)},
	{Name: PageDown, Label: "Page down", Defaults: []string{"ctrl+f", "pgdown"}, Views: paging},
	{Name: PageUp, Label: "Page up", Defaults: []string{"ctrl+b", "pgup"}, Views: paging},
	{Name: NextNeedsYou, Label: "Next that needs you", Defaults: []string{"!"}, Views: onBoard},
	{Name: Details, Label: "Details", Defaults: []string{"d"}, Views: slices.Concat(inLists, inHosts, inChief)},
	{Name: Transcript, Label: "Transcript", Defaults: []string{"t"}, Views: inLists},
	{Name: Archived, Label: "Archived", Defaults: []string{"a"}, Views: onBoard},
	{Name: ViewBoard, Label: "Board", Defaults: []string{"1"}, Views: switching},
	{Name: ViewAgents, Label: "Agents", Defaults: []string{"2"}, Views: switching},
	{Name: ViewHosts, Label: "Hosts", Defaults: []string{"3"}, Views: switching},
	{Name: ViewChief, Label: "Chief's view", Defaults: []string{"4"}, Views: switching},
	{Name: ViewMemory, Label: "Chief's memory", Defaults: []string{"5"}, Views: switching},
	{Name: ViewSearch, Label: "Search conversations", Defaults: []string{"6"}, Views: switching},
	{Name: ViewLibrary, Label: "Library", Defaults: []string{"7"}, Views: switching},
	{Name: Search, Label: "Search", Defaults: []string{"/"}, Views: slices.Concat(inLists, inMemory, inSearch, inLibrary, inReading)},
	{Name: NextMatch, Label: "Next match", Defaults: []string{"n"}, Views: inReading},
	{Name: PreviousMatch, Label: "Previous match", Defaults: []string{"N"}, Views: inReading},
	{Name: Previous, Label: "Previous agent", Defaults: []string{"["}, Views: InAgent},
	{Name: Next, Label: "Next agent", Defaults: []string{"]"}, Views: InAgent},
	{Name: NextTab, Label: "Next tab", Defaults: []string{"tab"}, Views: InAgent},
	{Name: PreviousTab, Label: "Previous tab", Defaults: []string{"shift+tab"}, Views: InAgent},
	{Name: OverviewTab, Label: "Overview tab", Defaults: []string{"1"}, Views: InAgent},
	{Name: TranscriptTab, Label: "Transcript tab", Defaults: []string{"2", "l"}, Views: InAgent},
	{Name: ConversationsTab, Label: "Conversations tab", Defaults: []string{"3"}, Views: InAgent},
	{Name: EventsTab, Label: "Events tab", Defaults: []string{"4"}, Views: InAgent},
	{Name: BackgroundTab, Label: "Background tab", Defaults: []string{"5"}, Views: InAgent},
	{Name: Timestamps, Label: "Timestamps", Defaults: []string{"t"}, Views: inReading},
	{Name: Follow, Label: "Follow", Defaults: []string{"F"}, Views: inReading},
	{Name: Expand, Label: "Whole output", Defaults: []string{"enter"}, Views: inReading},
	{Name: OpenConversation, Label: "Open the conversation", Defaults: []string{"enter"}, Views: slices.Concat(inChoosing, inSearch)},
	{Name: OpenWork, Label: "Open its transcript or output", Defaults: []string{"enter"}, Views: inWork},
	{Name: GoToTab, Label: "Open it", Defaults: []string{"enter"}, Views: toTab},
	{Name: OpenTab, Label: "Open it in a tab", Defaults: []string{"o"}, Views: onAgents},
	{Name: Split, Label: "Open it beside the board", Defaults: []string{"b"}, Views: onAgents},
	{Name: Shell, Label: "Shell beside the board", Defaults: []string{"s"}, Views: onAgents},
	{Name: New, Label: "New agent", Defaults: []string{"N"}, Views: slices.Concat(onBoard, inAgents, inHosts)},
	{Name: HostAgents, Label: "The host's agents", Defaults: []string{"enter"}, Views: inHosts},
	{Name: AddHost, Label: "Add a host", Defaults: []string{"A"}, Views: inHosts},
	{Name: PauseHost, Label: "Pause the host", Defaults: []string{"p"}, Views: inHosts},
	{Name: ResumeHost, Label: "Resume the host", Defaults: []string{"u"}, Views: inHosts},
	{Name: DestroyHost, Label: "Remove an SSH host or destroy a VM", Defaults: []string{"X"}, Views: inHosts},
	{Name: SortTitle, Label: "Sort by title", Defaults: []string{"T"}, Views: inAgents},
	{Name: SortFolder, Label: "Sort by folder", Defaults: []string{"W"}, Views: inAgents},
	{Name: SortHost, Label: "Sort by host", Defaults: []string{"H"}, Views: inAgents},
	{Name: SortSince, Label: "Sort by time in state", Defaults: []string{"S"}, Views: inAgents},
	{Name: SortAge, Label: "Sort by age", Defaults: []string{"A"}, Views: inAgents},
	{Name: SortContext, Label: "Sort by context", Defaults: []string{"C"}, Views: inAgents},
	{Name: SortOff, Label: "Attention order", Defaults: []string{"0"}, Views: inAgents},
	{Name: Chief, Label: "Chief of staff", Defaults: []string{"~", "`"}, Views: toChief},
	{Name: OpenChiefItem, Label: "Open what is selected in the chief's view", Defaults: []string{"enter"}, Views: inChief},
	{Name: AnswerChief, Label: "Answer the chief in your own words", Defaults: []string{"r"}, Views: inChief},
	{Name: OpenTask, Label: "The task's page", Defaults: []string{"g"}, Views: inChief},
	{Name: CallOffTask, Label: "Call off the task, or drop its agent", Defaults: []string{"X"}, Views: inChief},
	{Name: FirstInChief, Label: "First in the chief's view", Defaults: []string{"home"}, Views: inChief},
	{Name: NewChief, Label: "New chief desk", Defaults: []string{"n"}, Views: inChief},
	{Name: TakeBackInstructions, Label: "Take back the change to the chief's instructions", Defaults: []string{"u"}, Views: inChief},
	{Name: ForgetNote, Label: "Forget the note", Defaults: []string{"x"}, Views: inMemory},
	{Name: OpenItem, Label: "Read the library's item", Defaults: []string{"enter"}, Views: inLibrary},
	{Name: EditItem, Label: "Edit the library's item", Defaults: []string{"e"}, Views: inLibrary},
	{Name: NewItem, Label: "Add to the library", Defaults: []string{"n"}, Views: inLibrary},
	{Name: RemoveItem, Label: "Remove from the library", Defaults: []string{"X"}, Views: inLibrary},
	{Name: AcceptProposal, Label: "Accept the chief's proposal", Defaults: []string{"y"}, Views: answering},
	{Name: DeclineProposal, Label: "Decline the chief's proposal", Defaults: []string{"x"}, Views: answering},
	{Name: Back, Label: "Back", Defaults: []string{"q"}, Views: goingBack},
	{Name: Help, Label: "Keys", Defaults: []string{"?"}, Views: slices.Concat(scrolling, aside)},
	{Name: Palette, Label: "Command palette", Defaults: []string{":", "ctrl+k"}, Views: slices.Concat(scrolling, aside)},
	{Name: Zen, Label: "Show more or less", Defaults: []string{"z"}, Views: slices.Concat(scrolling, aside)},
	{Name: Setup, Label: "Set up attn", Defaults: []string{"S"}, Views: onBoard},
	{Name: Quit, Label: "Quit", Defaults: []string{"q"}, Views: onBoard},
	{Name: Rebind, Label: "Rebind", Defaults: []string{"r"}, Views: inKeys},
	{Name: Reset, Label: "Reset to default", Defaults: []string{"backspace"}, Views: inKeys},
}

// reserved are the keys no binding takes, and what each always does.
var reserved = []model.ReservedKey{{Key: CtrlC, Label: "Quit"}, {Key: Esc, Label: "Back"}}

// alwaysHas maps each reserved key to the binding it always performs; that
// binding may list it too.
var alwaysHas = map[string]string{CtrlC: Quit, Esc: Back}

// unshifted holds defaults that are a binding's first key typed without
// shift, such as the chief's ` beside its ~. Rebinding in the keys view
// drops them along with the first key, as config.yaml keys replace them
// all, while other defaults (h's left) stay.
var unshifted = map[string][]string{Chief: {"`"}}

// ReservedKeys returns the keys no binding takes, and what each does.
func ReservedKeys() []model.ReservedKey { return slices.Clone(reserved) }

// Defaults returns every binding with its default keys: the board's own,
// then each registry action that has a default key, which acts on the
// agent on the board, in Archived and in its view. Actions without a key
// (marking read or unread) get no binding.
func Defaults(actions []model.Action) []model.Binding {
	out := make([]model.Binding, 0, len(board)+len(actions))
	for _, b := range board {
		out = append(out, defaulted(b))
	}
	for _, a := range actions {
		if a.Key == "" {
			continue
		}
		out = append(out, defaulted(model.Binding{Name: a.Name, Label: a.Label, Defaults: []string{a.Key}, Views: onAgents}))
	}
	return out
}

// defaulted returns b with its defaults, in slices of its own.
func defaulted(b model.Binding) model.Binding {
	b.Defaults, b.Views = slices.Clone(b.Defaults), slices.Clone(b.Views)
	b.Keys, b.Yours = slices.Clone(b.Defaults), false
	return b
}
