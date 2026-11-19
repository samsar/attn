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
	// a tool's whole output.
	Timestamps = "timestamps"
	Follow     = "follow"
	Expand     = "expand"
	// OpenConversation opens the transcript of the conversation selected on
	// the Conversations tab.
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
	// OpenErrandAgent opens the agent of the errand selected in the chief's
	// view.
	OpenErrandAgent = "open_errand_agent"
	// ForgetNote forgets the note selected in the chief's memory, after
	// asking.
	ForgetNote = "forget_note"
	// NewChief starts a new chief's desk, like attn chief --new; the current
	// one ends after its turn.
	NewChief = "new_chief"
	// ViewBoard, ViewChief and ViewMemory switch between the top-level
	// views: the board, the chief's view and the chief's memory.
	ViewBoard  = "view_board"
	ViewChief  = "view_chief"
	ViewMemory = "view_memory"
)

var (
	onBoard = []model.KeyView{model.KeyViewBoard}
	inLists = []model.KeyView{model.KeyViewBoard, model.KeyViewArchived}
	// inChief is the chief of staff's view; toChief is where its desk opens
	// from.
	inChief = []model.KeyView{model.KeyViewChief}
	toChief = []model.KeyView{model.KeyViewBoard, model.KeyViewChief}
	// inMemory is the chief's memory, and beside is both views beside the
	// board that are the chief's.
	inMemory = []model.KeyView{model.KeyViewMemory}
	beside   = slices.Concat(inChief, inMemory)
	// InAgent is an agent's view, on any tab.
	InAgent    = []model.KeyView{model.KeyViewAgent, model.KeyViewTranscript, model.KeyViewConversations, model.KeyViewEvents, model.KeyViewBackground}
	scrolling  = slices.Concat(inLists, InAgent, inKeys)
	onAgents   = slices.Concat(inLists, InAgent)
	goingBack  = slices.Concat([]model.KeyView{model.KeyViewArchived}, InAgent, inKeys, beside)
	inKeys     = []model.KeyView{model.KeyViewKeys}
	inRecords  = []model.KeyView{model.KeyViewTranscript, model.KeyViewConversations, model.KeyViewEvents, model.KeyViewBackground}
	toFirst    = slices.Concat(inLists, inRecords)
	toTab      = []model.KeyView{model.KeyViewBoard, model.KeyViewArchived, model.KeyViewAgent, model.KeyViewEvents}
	inReading  = []model.KeyView{model.KeyViewTranscript}
	inChoosing = []model.KeyView{model.KeyViewConversations}
	inWork     = []model.KeyView{model.KeyViewBackground}
	// paging is where page keys work: views one level in, whose lists can
	// outgrow the screen, but not the board, whose columns rarely do.
	paging = slices.Concat([]model.KeyView{model.KeyViewArchived}, InAgent, inKeys, beside)
	// switching is where the view keys act: the top-level views and
	// Archived, never an agent's view, whose number keys pick its tabs.
	switching = slices.Concat(inLists, beside)
)

// board is the board's own bindings, ahead of the registry's actions.
//
//   - Down and up also scroll an agent's view and select in the keys view.
//   - Quit is the board's alone, since q goes back one level elsewhere;
//     ctrl+c quits anywhere.
//   - The palette and zen work wherever the keys view does, over it too.
//     ctrl+z is a key in raw mode, never a suspend.
//   - Enter opens an agent (hosted ones in the board's terminal, others in
//     their tab), except on a transcript, where it shows a tool's whole
//     output, and on the Conversations and Background tabs, where it opens
//     the selected item.
//   - l is a column right on the board and the Transcript tab in an
//     agent's view; t opens that tab from the board.
//   - N starts a new agent from the board, leaving n for deny.
//   - ~ and ` (the same key unshifted) show the chief's desk from the board
//     and its view. There, earlier desks and errands are a list, Enter
//     resumes a desk (after asking) or opens an errand's agent, and n
//     starts a new desk (n is free since no agent is acted on).
//   - The chief's memory lists its notes: / searches them, x forgets the
//     one selected after asking.
//   - 1, 3 and 4 switch between the board, the chief's view and its
//     memory, as numbered views do; 2 and 5 wait for the inbox and the
//     hosts. In an agent's view the numbers pick its tabs instead.
//   - ctrl+f/ctrl+b and pgdown/pgup page, as in less and vim, wherever a
//     list can outgrow the screen; a text field keeps them for its cursor.
var board = []model.Binding{
	{Name: MoveLeft, Label: "Column left", Defaults: []string{"h", "left"}, Views: onBoard},
	{Name: MoveRight, Label: "Column right", Defaults: []string{"l", "right"}, Views: onBoard},
	{Name: MoveDown, Label: "Move down", Defaults: []string{"j", "down"}, Views: slices.Concat(scrolling, beside)},
	{Name: MoveUp, Label: "Move up", Defaults: []string{"k", "up"}, Views: slices.Concat(scrolling, beside)},
	{Name: First, Label: "First", Defaults: []string{"g", "home"}, Views: slices.Concat(toFirst, beside)},
	{Name: Last, Label: "Last", Defaults: []string{"G", "end"}, Views: slices.Concat(toFirst, beside)},
	{Name: PageDown, Label: "Page down", Defaults: []string{"ctrl+f", "pgdown"}, Views: paging},
	{Name: PageUp, Label: "Page up", Defaults: []string{"ctrl+b", "pgup"}, Views: paging},
	{Name: NextNeedsYou, Label: "Next that needs you", Defaults: []string{"!"}, Views: onBoard},
	{Name: Details, Label: "Details", Defaults: []string{"d"}, Views: inLists},
	{Name: Transcript, Label: "Transcript", Defaults: []string{"t"}, Views: inLists},
	{Name: Archived, Label: "Archived", Defaults: []string{"a"}, Views: onBoard},
	{Name: ViewBoard, Label: "Board", Defaults: []string{"1"}, Views: switching},
	{Name: ViewChief, Label: "Chief's view", Defaults: []string{"3"}, Views: switching},
	{Name: ViewMemory, Label: "Chief's memory", Defaults: []string{"4"}, Views: switching},
	{Name: Search, Label: "Search", Defaults: []string{"/"}, Views: slices.Concat(inLists, inMemory)},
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
	{Name: OpenConversation, Label: "Open the conversation", Defaults: []string{"enter"}, Views: inChoosing},
	{Name: OpenWork, Label: "Open its transcript or output", Defaults: []string{"enter"}, Views: inWork},
	{Name: GoToTab, Label: "Open it", Defaults: []string{"enter"}, Views: toTab},
	{Name: OpenTab, Label: "Open it in a tab", Defaults: []string{"o"}, Views: onAgents},
	{Name: Split, Label: "Open it beside the board", Defaults: []string{"b"}, Views: onAgents},
	{Name: Shell, Label: "Shell beside the board", Defaults: []string{"s"}, Views: onAgents},
	{Name: New, Label: "New agent", Defaults: []string{"N"}, Views: onBoard},
	{Name: Chief, Label: "Chief of staff", Defaults: []string{"~", "`"}, Views: toChief},
	{Name: OpenErrandAgent, Label: "Open the errand's agent, or resume the desk", Defaults: []string{"enter"}, Views: inChief},
	{Name: NewChief, Label: "New chief desk", Defaults: []string{"n"}, Views: inChief},
	{Name: ForgetNote, Label: "Forget the note", Defaults: []string{"x"}, Views: inMemory},
	{Name: Back, Label: "Back", Defaults: []string{"q"}, Views: goingBack},
	{Name: Help, Label: "Keys", Defaults: []string{"?"}, Views: slices.Concat(scrolling, beside)},
	{Name: Palette, Label: "Command palette", Defaults: []string{":", "ctrl+k"}, Views: slices.Concat(scrolling, beside)},
	{Name: Zen, Label: "Show more or less", Defaults: []string{"ctrl+z"}, Views: slices.Concat(scrolling, beside)},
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
