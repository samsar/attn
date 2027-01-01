package tui

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/library"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/terminal"
	wordrule "github.com/samsar/attn/internal/words"
)

// testNow is the clock every test renders at.
var testNow = time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)

func TestMain(m *testing.M) {
	// Clock times on screen are local; pin the zone so frames match anywhere.
	time.Local = time.UTC
	os.Exit(m.Run())
}

// fixture is a board and status as the API serves them.
type fixture struct {
	Board  model.Board  `json:"board"`
	Status model.Status `json:"status"`
	Usage  model.Usage  `json:"usage"`
}

func loadFixture(t testing.TB, name string) fixture {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var f fixture
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

// fakeAPI serves a fixed board, status and registry, and the archived agents;
// it counts fetches and answers actions with result (or err), recording each.
type fakeAPI struct {
	mu sync.Mutex
	f  fixture
	// proposals are the chief's open proposals served; answers are the answers
	// asked ("accept p-… end", "decline p-…"), answerErr fails each, and
	// noProposals answers as a daemon that serves none.
	proposals   []model.Proposal
	answers     []string
	answerErr   error
	noProposals bool
	// tasks is what you asked the chief for as served, and details what it told
	// each task's agent, by id; tasksErr fails the reads of both, and noTasks
	// answers as a daemon that serves none. taskReads counts the reads of tasks;
	// calledOff is the tasks called off, which cancelErr refuses.
	tasks     model.Tasks
	details   map[string]model.TaskDetail
	tasksErr  error
	noTasks   bool
	taskReads int
	calledOff []string
	// lineAnswers are your answers to the chief's lines, which sayErr refuses.
	lineAnswers []string
	sayErr      error
	cancelErr   error
	// memory and notes are the chief's memory served, notePage notes at a
	// time when set; recalls are the words asked of it, and forgets the
	// forgets.
	memory   model.Memory
	notes    []model.MemoryNote
	notePage int
	recalls  []string
	forgets  []model.ForgetRequest
	// archived is the agents off the board, which Archived narrows by search,
	// each search recorded; boardSearches are the board's.
	archived []model.Agent
	searches []string
	// said is, by archived agent, the line that only what was said matches for
	// the words saidFor, and archivedNote what Archived's search may have
	// missed. found is what Search answers for the words found.Search, none for
	// others, foundErr failing it, and saidSearches the words it was asked.
	said          map[string]model.SaidLine
	saidFor       string
	archivedNote  string
	found         model.Found
	foundErr      error
	saidSearches  []string
	boardSearches []string
	fetches       int
	acts          []act
	result        model.ActionResult
	err           error
	// hosts is the hosts served beside this Mac, none unless set; local is
	// this Mac's, a host connected with no node unless set; hostsErr fails
	// the read of them.
	hosts    []model.Host
	local    *model.Host
	hostsErr error
	// unheld is the machines attn made that no host holds, none unless set.
	// providers is the daemon's providers, exe alone unless set, and
	// providersErr fails the read of them; providerReads counts those.
	unheld        []model.KeptMachine
	providers     []model.Provider
	providersErr  error
	providerReads int
	noRegistry    bool // answer GET /v1/actions as a daemon without the registry would
	noUsage       bool // answer GET /v1/usage as a daemon without usage would
	noKeys        bool // answer GET /v1/keys as a daemon without keys would
	// noSettings: serve the keys without the theme, as an older daemon does, and
	// refuse a change that sets it or the mouse; theme is served otherwise, auto
	// unless set. noStatusLine: serve none and refuse changes to it. view is the
	// view served, full unless set, so most tests see whole screens; noView
	// serves none and refuses changes to it.
	noSettings   bool
	noStatusLine bool
	theme        model.Theme
	view         model.View
	noView       bool
	// noBoardSearch: serve the whole board whatever the search, with the search
	// binding in Archived only, as a daemon without board search does.
	noBoardSearch bool
	// keys is the key map served, the defaults unless set; changes are the
	// changes asked for, which keysErr fails if set.
	keys    *model.KeyMap
	changes []model.KeyChange
	keysErr error
	// processes are each agent's process usage, by id; an agent with none has no
	// live process. detailed and read count the views fetched and processes read,
	// by id.
	processes map[string]model.Process
	detailed  map[string]int
	read      map[string]int
	// transcripts are each agent's records, by id and session ("" for the current
	// conversation), paged by index, with updates for a read past the end;
	// transcriptQueries records what was asked. conversations and events are per
	// agent, events newest first.
	transcripts map[string][]model.Record
	// copied holds, by transcript, when attn copied and Claude deleted those
	// read from attn's copy; standing is how every agent's transcript stands.
	copied map[string]model.Transcript
	// indexed says of a transcript that the search index alone has it, and apart
	// which host that has it isn't answering.
	indexed           map[string]bool
	apart             map[string]string
	standing          *model.AgentTranscript
	updates           map[string][]model.Record
	transcriptQueries []model.TranscriptQuery
	transcriptErr     error
	// long is what records hold whole, by record id, where they show only the
	// beginning of it; matchQueries records the searches of transcripts, and
	// matchesErr fails them. late has a search run out of time after so many
	// records.
	long          map[string]wordrule.Part
	matchQueries  []model.MatchQuery
	matchesErr    error
	late          int
	conversations map[string]model.Conversations
	events        map[string][]model.AgentEvent
	eventReads    []int64
	// work is each agent's background work, by id; workReads counts reads.
	work      map[string]model.Work
	workReads int
	// starts are the runs asked for, answered with started and startErr.
	starts   []model.RunRequest
	started  model.RunResult
	startErr error
	// restarts are the restarts asked for: each agent ("" for all) and request,
	// or a cancel; answered with restarted and restartErr.
	restarts   []restartAsked
	restarted  []model.Operation
	restartErr error
	// preview is what a move would leave behind, previewErr why it can't be
	// asked; moves are the moves asked for (or cancelled), answered with moved and
	// moveErr; looks are the operations GET /v1/operations returns in turn,
	// repeating the last, and looked what it was asked.
	preview    model.MovePreview
	previewErr error
	moves      []restartAsked
	moved      model.Operation
	moveErr    error
	looks      []model.Operation
	looked     []string
	// cards are each agent's card by id, as written; an agent with none has what
	// its row says (rowCard). cardReads and factReads record what Card and Facts
	// were asked, Card failing with cardErr when set; writes records WriteCard
	// calls, failing with writeErr when set, or as stale at another version.
	// facts are each agent's, by id.
	cards     map[string]model.Card
	cardReads []cardRead
	cardErr   error
	writes    []model.CardPatch
	writeErr  error
	facts     map[string]model.Facts
	factReads []factRead
	// chief is the desk GET /v1/chief returns, refused when noChief (an older
	// daemon); chiefStarts are the starts asked, answered with startedChief or
	// chiefErr.
	chief        model.Chief
	noChief      bool
	chiefStarts  []model.ChiefRequest
	startedChief model.Chief
	chiefErr     error
	// files is the library served, none in a daemon without one; librarySearches
	// is the words it was asked for, and libraryErr fails each read of it.
	files           *library.Library
	librarySearches []string
	libraryErr      error
	// stars counts the asks for a star recorded, each failing with starErr
	// when set.
	stars   int
	starErr error
}

// cardRead is a read of an agent's card, since a version or none.
type cardRead struct {
	id    string
	since *int64
}

// factRead is a read of an agent's facts, since a time.
type factRead struct {
	id    string
	since time.Time
}

func (f *fakeAPI) MovePreview(context.Context, string) (model.MovePreview, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.preview, f.previewErr
}

func (f *fakeAPI) Move(_ context.Context, id, _ string) (model.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moves = append(f.moves, restartAsked{id: id})
	return f.moved, f.moveErr
}

func (f *fakeAPI) CancelMove(_ context.Context, id string) (model.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moves = append(f.moves, restartAsked{id: id, cancel: true})
	return f.moved, f.moveErr
}

func (f *fakeAPI) Operation(_ context.Context, id string, _ time.Duration) (model.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.looked = append(f.looked, id)
	if len(f.looks) == 0 {
		return model.Operation{}, errors.New("no such operation")
	}
	op := f.looks[0]
	if len(f.looks) > 1 {
		f.looks = f.looks[1:]
	}
	return op, nil
}

// restartAsked is a restart asked of the fake: of agent id ("" for every
// agent behind), per req, or a cancel.
type restartAsked struct {
	id     string
	req    model.RestartRequest
	cancel bool
}

func (f *fakeAPI) Chief(context.Context) (model.Chief, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.noChief {
		return model.Chief{}, &client.APIError{Status: http.StatusNotFound}
	}
	return f.chief, nil
}

func (f *fakeAPI) Memory(context.Context) (model.Memory, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.memory, nil
}

// MemoryNotes answers the notes holding every word of q.Q, newest first,
// notePage at a time from q.Before (an index) when set.
func (f *fakeAPI) MemoryNotes(_ context.Context, q model.NotesQuery) (model.MemoryNotes, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recalls = append(f.recalls, q.Q)
	var matching []model.MemoryNote
	for _, n := range f.notes {
		if q.Q == "" || !n.Forgotten && containsAll(n.Text, q.Q) {
			matching = append(matching, n)
		}
	}
	from := 0
	if q.Before != "" {
		var err error
		if from, err = strconv.Atoi(q.Before); err != nil {
			return model.MemoryNotes{}, err
		}
	}
	out := model.MemoryNotes{Notes: append([]model.MemoryNote{}, matching[from:]...)}
	if f.notePage > 0 && len(out.Notes) > f.notePage {
		out.Notes, out.Before = out.Notes[:f.notePage], strconv.Itoa(from+f.notePage)
	}
	return out, nil
}

func containsAll(text, words string) bool {
	for w := range strings.FieldsSeq(words) {
		if !strings.Contains(strings.ToLower(text), strings.ToLower(w)) {
			return false
		}
	}
	return true
}

func (f *fakeAPI) Forget(_ context.Context, req model.ForgetRequest) (model.Forgotten, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forgets = append(f.forgets, req)
	for i, n := range f.notes {
		if req.Pos != nil && n.Scope == req.Scope && n.Pos == *req.Pos {
			f.notes[i].Forgotten, f.notes[i].Text = true, ""
			return model.Forgotten{Notes: 1, Unreached: "backups"}, nil
		}
	}
	return model.Forgotten{Unreached: "backups"}, nil
}

func (f *fakeAPI) StartChief(_ context.Context, req model.ChiefRequest, _ string) (model.Chief, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.chiefStarts = append(f.chiefStarts, req)
	if f.noChief {
		return model.Chief{}, &client.APIError{Status: http.StatusNotFound}
	}
	return f.startedChief, f.chiefErr
}

func (f *fakeAPI) StartRun(_ context.Context, req model.RunRequest, _ string) (model.RunResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts = append(f.starts, req)
	return f.started, f.startErr
}

func (f *fakeAPI) Restart(_ context.Context, id string, req model.RestartRequest, _ string) (model.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restarts = append(f.restarts, restartAsked{id: id, req: req})
	if f.restartErr != nil || len(f.restarted) == 0 {
		return model.Operation{}, f.restartErr
	}
	return f.restarted[0], nil
}

func (f *fakeAPI) RestartAll(_ context.Context, req model.RestartRequest, _ string) (model.Restarts, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restarts = append(f.restarts, restartAsked{req: req})
	return model.Restarts{Operations: f.restarted}, f.restartErr
}

func (f *fakeAPI) CancelRestart(_ context.Context, id string) (model.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restarts = append(f.restarts, restartAsked{id: id, cancel: true})
	if f.restartErr != nil || len(f.restarted) == 0 {
		return model.Operation{}, f.restartErr
	}
	return f.restarted[0], nil
}

// transcriptKey is where the fake keeps agent id's transcript of session.
func transcriptKey(id, session string) string { return id + "/" + session }

// itemKey is where the fake keeps the transcript of item, a piece of agent
// id's background work.
func itemKey(id, item string) string { return id + "#" + item }

// Work is the work set for agent id, or none.
func (f *fakeAPI) Work(_ context.Context, id string) (model.Work, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.workReads++
	w, ok := f.work[id]
	if !ok {
		return model.Work{Agent: id, Items: []model.WorkItem{}}, nil
	}
	w.Agent = id
	return w, nil
}

// Transcript pages through the records set for id's session, using their
// index as the cursor: the end's page, the page before a cursor, or what
// follows one, with its updates.
func (f *fakeAPI) Transcript(_ context.Context, id string, q model.TranscriptQuery) (model.Transcript, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.transcriptQueries = append(f.transcriptQueries, q)
	if f.transcriptErr != nil {
		return model.Transcript{}, f.transcriptErr
	}
	key := transcriptKey(id, q.Session)
	if q.Item != "" {
		key = itemKey(id, q.Item)
	}
	return f.window(key, id, q), nil
}

// ConversationTranscript is Transcript of a conversation no agent had, kept
// under the agent "".
func (f *fakeAPI) ConversationTranscript(ctx context.Context, session string, q model.TranscriptQuery) (model.Transcript, error) {
	q.Session = session
	return f.Transcript(ctx, "", q)
}

// Matches is the records set for id's session that hold q's words, from the
// one q.After counts, with what long has of them.
func (f *fakeAPI) Matches(ctx context.Context, id string, q model.MatchQuery) (model.Matches, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return model.Matches{}, err
	}
	f.matchQueries = append(f.matchQueries, q)
	if f.matchesErr != nil {
		return model.Matches{}, f.matchesErr
	}
	key := transcriptKey(id, q.Session)
	if q.Item != "" {
		key = itemKey(id, q.Item)
	}
	records, ok := f.transcripts[key]
	from, _ := strconv.Atoi(cmp.Or(q.After, "0"))
	to := len(records)
	if f.late > 0 {
		to = min(from+f.late, to)
	}
	out := model.Matches{Agent: id, SessionID: q.Session, Item: q.Item, Matches: []model.Match{}, End: strconv.Itoa(to), More: to < len(records), Missing: !ok, Indexed: f.indexed[key] || f.apart[key] != ""}
	query := wordrule.Parse(q.Search)
	for _, r := range records[from:to] {
		shown, long := query.Shown(r), f.long[r.ID]
		if !query.All(shown | query.Held(long.Text)) {
			continue
		}
		out.Total++
		if r.Tool != nil {
			out.InTools++
		}
		out.Matches = append(out.Matches, model.Match{Record: r.ID, Tool: r.Tool != nil, Past: query.Past(shown, long)})
	}
	return out, nil
}

// ConversationMatches is Matches in a conversation no agent had.
func (f *fakeAPI) ConversationMatches(ctx context.Context, session string, q model.MatchQuery) (model.Matches, error) {
	q.Session = session
	return f.Matches(ctx, "", q)
}

// window is what q asks of the records kept under key.
func (f *fakeAPI) window(key, id string, q model.TranscriptQuery) model.Transcript {
	records, ok := f.transcripts[key]
	t := model.Transcript{Agent: id, SessionID: q.Session, Records: []model.Record{}}
	if !ok {
		t.Missing = true
		return t
	}
	limit := q.Limit
	if limit == 0 {
		limit = 100
	}
	at := func(s string) int {
		n, err := strconv.Atoi(s)
		if err != nil {
			panic(err)
		}
		return n
	}
	var from, to int
	around := slices.IndexFunc(records, func(r model.Record) bool { return r.ID == q.At })
	switch {
	case q.At != "" && around >= 0:
		from = max(around-limit/2, 0)
		to = min(from+limit, len(records))
	case q.After != "":
		from = at(q.After)
		to = min(from+limit, len(records))
		t.Updates = f.updates[key]
		delete(f.updates, key)
	case q.Before != "":
		to = at(q.Before)
		from = max(to-limit, 0)
	default:
		to = len(records)
		from = max(to-limit, 0)
	}
	t.Records = slices.Clone(records[from:to])
	if q.After == "" && from > 0 {
		t.Start = strconv.Itoa(from)
	}
	if q.Before == "" {
		t.End = strconv.Itoa(to)
	}
	t.More, t.Reset, t.Indexed = q.Before == "" && to < len(records), q.At != "" && around < 0, f.indexed[key] || f.apart[key] != ""
	t.Apart = f.apart[key]
	t.KeptAt, t.DeletedAt = f.copied[key].KeptAt, f.copied[key].DeletedAt
	return t
}

func (f *fakeAPI) Conversations(_ context.Context, id string) (model.Conversations, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cs, ok := f.conversations[id]
	if !ok {
		return model.Conversations{}, &client.APIError{Status: http.StatusNotFound, Problem: model.Problem{Detail: "no agent " + id}}
	}
	return cs, nil
}

// Events pages through the events set for id, newest first, before a seq,
// recording each read's before.
func (f *fakeAPI) Events(_ context.Context, id string, before int64, limit int) (model.AgentEvents, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.eventReads = append(f.eventReads, before)
	page := model.AgentEvents{Agent: id, Events: []model.AgentEvent{}}
	for _, e := range f.events[id] {
		if before > 0 && e.Seq >= before {
			continue
		}
		if len(page.Events) == limit {
			page.More = true
			break
		}
		page.Events = append(page.Events, e)
	}
	return page, nil
}

// act is one action the fake was asked to take.
type act struct {
	id, action string
	req        model.ActionRequest
	key        string
}

// Board is the board with each column narrowed to agents whose title,
// Claude's title or folder contains every word of search, case-insensitively,
// as the daemon matches.
func (f *fakeAPI) Board(_ context.Context, search string) (model.Board, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetches++
	f.boardSearches = append(f.boardSearches, search)
	b := f.f.Board
	if f.noBoardSearch {
		return b, nil
	}
	b.Search = strings.TrimSpace(search)
	b.Columns = slices.Clone(b.Columns)
	for i, c := range b.Columns {
		rows := []model.Agent{}
		for _, a := range c.Rows {
			if matchesWords(a, search) {
				rows = append(rows, a)
			}
		}
		b.Columns[i].Rows, b.Columns[i].Matching = rows, len(rows)
	}
	return b, nil
}

// matchesWords reports whether every word of search is in a's title, Claude's
// title, folder, or more, case-insensitively, as the daemon matches: the
// board's search reads only those; Archived's adds the goal and done-when.
func matchesWords(a model.Agent, search string, more ...string) bool {
	hay := strings.ToLower(strings.Join(append([]string{a.Title, a.SessionTitle, a.Folder, a.Cwd}, more...), "\n"))
	return !slices.ContainsFunc(strings.Fields(strings.ToLower(search)), func(w string) bool { return !strings.Contains(hay, w) })
}

func (f *fakeAPI) Status(context.Context) (model.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.f.Status, nil
}

func (f *fakeAPI) Usage(context.Context) (model.Usage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.noUsage {
		return model.Usage{}, &client.APIError{Status: http.StatusNotFound, Problem: model.Problem{Detail: "no route for /v1/usage"}}
	}
	return f.f.Usage, nil
}

func (f *fakeAPI) Actions(context.Context) ([]model.Action, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.noRegistry {
		return nil, &client.APIError{Status: http.StatusNotFound, Problem: model.Problem{Detail: "no route for /v1/actions"}}
	}
	return registry(), nil
}

func (f *fakeAPI) Act(_ context.Context, id, action string, req model.ActionRequest, key string) (model.ActionResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.acts = append(f.acts, act{id, action, req, key})
	return f.result, f.err
}

// Hosts is this Mac, then the hosts set, or hostsErr.
func (f *fakeAPI) Hosts(context.Context) (model.Hosts, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hostsErr != nil {
		return model.Hosts{}, f.hostsErr
	}
	local := model.Host{Name: model.HostLocal, Kind: model.HostKindLocal, State: model.HostConnected}
	if f.local != nil {
		local = *f.local
	}
	return model.Hosts{Hosts: append([]model.Host{local}, f.hosts...), Kept: f.unheld}, nil
}

// exeProvider is exe as the daemon serves it.
var exeProvider = model.Provider{Name: model.ProviderExe, Capabilities: []string{"create", "start", "pause", "destroy"}, MaxCreated: 3,
	Options: []model.ProviderOption{{Name: "standalone", Kind: model.OptionFlag,
		Words: "billed by the second while it runs, not for CPU and memory while paused; your plan must allow it"}}}

func (f *fakeAPI) Providers(context.Context) (model.Providers, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.providerReads++
	if f.providersErr != nil {
		return model.Providers{}, f.providersErr
	}
	if f.providers == nil {
		return model.Providers{Providers: []model.Provider{exeProvider}}, nil
	}
	return model.Providers{Providers: f.providers}, nil
}

// Keys is the key map set, or the defaults, as a daemon without config.yaml
// serves.
func (f *fakeAPI) Keys(context.Context) (model.KeyMap, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.noKeys {
		return model.KeyMap{}, &client.APIError{Status: http.StatusNotFound, Problem: model.Problem{Detail: "no route for /v1/keys"}}
	}
	return f.keyMap(), nil
}

// keyMap is Keys. Callers hold mu.
func (f *fakeAPI) keyMap() model.KeyMap {
	if f.keys != nil {
		return *f.keys
	}
	bindings := keys.Defaults(registry())
	if f.noBoardSearch {
		i := slices.IndexFunc(bindings, func(b model.Binding) bool { return b.Name == keys.Search })
		bindings[i].Views = []model.KeyView{model.KeyViewArchived}
	}
	km := model.KeyMap{Bindings: bindings, Reserved: keys.ReservedKeys(), Mouse: model.MouseWheel, Theme: cmp.Or(f.theme, model.ThemeAuto),
		StatusLine: model.StatusLineOn, Config: model.ConfigFile{Path: "/Users/test/.attn/config.yaml"}}
	if f.noSettings {
		km.Theme = ""
	}
	if f.noSettings || f.noStatusLine {
		km.StatusLine = ""
	}
	km.View = cmp.Or(f.view, model.ViewFull)
	if f.noSettings || f.noStatusLine || f.noView {
		km.View = ""
	}
	return km
}

// ChangeKeys records change and applies it to the served keys and settings,
// unless keysErr fails it; with noSettings, a change that sets a setting is
// refused, as an older daemon refuses an unknown field.
func (f *fakeAPI) ChangeKeys(_ context.Context, change model.KeyChange) (model.KeyMap, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changes = append(f.changes, change)
	switch {
	case f.keysErr != nil:
		return model.KeyMap{}, f.keysErr
	case f.noSettings && (change.Theme != "" || change.Mouse != ""):
		return model.KeyMap{}, &client.APIError{Status: http.StatusBadRequest, Problem: model.Problem{Detail: `decode the body: json: unknown field "theme"`}}
	case (f.noSettings || f.noStatusLine) && change.StatusLine != "":
		return model.KeyMap{}, &client.APIError{Status: http.StatusBadRequest, Problem: model.Problem{Detail: `decode the body: json: unknown field "status_line"`}}
	case (f.noSettings || f.noStatusLine || f.noView) && change.View != "":
		return model.KeyMap{}, &client.APIError{Status: http.StatusBadRequest, Problem: model.Problem{Detail: `decode the body: json: unknown field "view"`}}
	}
	km := f.keyMap()
	km.Bindings = keys.With(km.Bindings, change.Set, change.Reset)
	km.Mouse, km.Theme = cmp.Or(change.Mouse, km.Mouse), cmp.Or(change.Theme, km.Theme)
	km.StatusLine = cmp.Or(change.StatusLine, km.StatusLine)
	km.View = cmp.Or(change.View, km.View)
	km.Config.Exists = true
	f.keys = &km
	return km, nil
}

// Agent is the agent with id, on the board or archived, as its view shows it:
// its first conversation, on the test's Mac.
func (f *fakeAPI) Agent(_ context.Context, id string) (model.AgentDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.detailed == nil {
		f.detailed = map[string]int{}
	}
	f.detailed[id]++
	agents := slices.Clone(f.archived)
	for _, c := range f.f.Board.Columns {
		agents = append(agents, c.Rows...)
	}
	for _, a := range agents {
		if a.ID == id && a.Harness == model.HarnessOpenCode {
			return model.AgentDetail{Agent: a, Conversations: 1, Conversation: 1, HostName: "mbp"}, nil
		}
		if a.ID == id {
			return model.AgentDetail{Agent: a, Conversations: 2, Conversation: 2, HostName: "mbp", Transcript: f.standing}, nil
		}
	}
	return model.AgentDetail{}, &client.APIError{Status: http.StatusNotFound, Problem: model.Problem{Detail: "no agent " + id}}
}

// agentByID is the agent with id, on the board or archived. Callers hold mu.
func (f *fakeAPI) agentByID(id string) (model.Agent, bool) {
	agents := slices.Clone(f.archived)
	for _, c := range f.f.Board.Columns {
		agents = append(agents, c.Rows...)
	}
	i := slices.IndexFunc(agents, func(a model.Agent) bool { return a.ID == id })
	if i < 0 {
		return model.Agent{}, false
	}
	return agents[i], true
}

// rowCard is the card a's row implies: your title, goal and done-when,
// written two hours before testNow, at version 1.
func rowCard(a model.Agent) model.Card {
	c := model.Card{
		Agent: a.ID, Title: model.Field[string]{Value: a.Title, Written: model.Written{By: model.AuthorClaude}},
		Decisions: model.Field[[]string]{Value: []string{}}, Links: model.Field[[]model.Link]{Value: []model.Link{}}, Versions: []model.CardVersion{},
	}
	yours := model.Written{By: model.AuthorYou, At: testNow.Add(-2 * time.Hour), Version: 1}
	for _, text := range []struct {
		value   string
		field   *model.Field[string]
		written bool
	}{{a.Title, &c.Title, a.TitleSource == model.TitleFromYou}, {a.Goal, &c.Goal, a.Goal != ""}, {a.DoneWhen, &c.DoneWhen, a.DoneWhen != ""}} {
		if text.written {
			*text.field, c.Version = model.Field[string]{Value: text.value, Written: yours}, 1
		}
	}
	return c
}

// cardOf is agent id's card. Callers hold mu.
func (f *fakeAPI) cardOf(id string) (model.Card, error) {
	if c, ok := f.cards[id]; ok {
		return c, nil
	}
	a, ok := f.agentByID(id)
	if !ok {
		return model.Card{}, &client.APIError{Status: http.StatusNotFound, Problem: model.Problem{Detail: "no agent " + id}}
	}
	return rowCard(a), nil
}

func (f *fakeAPI) Card(_ context.Context, id string, since *int64) (model.Card, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cardReads = append(f.cardReads, cardRead{id, since})
	if f.cardErr != nil {
		return model.Card{}, f.cardErr
	}
	return f.cardOf(id)
}

// WriteCard writes p as the daemon does, every field yours at testNow, at the
// next version; a write at the wrong version is refused as stale.
func (f *fakeAPI) WriteCard(_ context.Context, id string, p model.CardPatch) (model.Card, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, p)
	if f.writeErr != nil {
		return model.Card{}, f.writeErr
	}
	c, err := f.cardOf(id)
	if err != nil {
		return model.Card{}, err
	}
	if p.Version == nil || *p.Version != c.Version {
		return model.Card{}, &client.APIError{Status: http.StatusPreconditionFailed, Problem: model.Problem{Type: model.ProblemStaleCard, Detail: "its card is at a newer version"}}
	}
	c.Version++
	written := model.Written{By: model.AuthorYou, At: testNow, Version: c.Version}
	for _, text := range []struct {
		value *string
		field *model.Field[string]
	}{{p.Title, &c.Title}, {p.Goal, &c.Goal}, {p.DoneWhen, &c.DoneWhen}, {p.Stands, &c.Stands}, {p.NextStep, &c.NextStep}, {p.Needs, &c.Needs}} {
		if text.value != nil {
			*text.field = model.Field[string]{Value: *text.value, Written: written}
		}
	}
	if p.Decisions != nil {
		c.Decisions = model.Field[[]string]{Value: *p.Decisions, Written: written}
	}
	if p.Links != nil {
		c.Links = model.Field[[]model.Link]{Value: *p.Links, Written: written}
	}
	if f.cards == nil {
		f.cards = map[string]model.Card{}
	}
	f.cards[id] = c
	return c, nil
}

func (f *fakeAPI) Facts(_ context.Context, id string, since time.Time) (model.Facts, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.factReads = append(f.factReads, factRead{id, since})
	if facts, ok := f.facts[id]; ok {
		facts.Since = since
		return facts, nil
	}
	return model.Facts{Agent: id, Since: since, Missing: true}, nil
}

func (f *fakeAPI) Process(_ context.Context, id string) (model.Process, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.read == nil {
		f.read = map[string]int{}
	}
	f.read[id]++
	p, ok := f.processes[id]
	if !ok {
		return model.Process{}, &client.APIError{Status: http.StatusNotFound, Problem: model.Problem{Detail: id + " has no live process"}}
	}
	return p, nil
}

// Archived is the archived agents search matches, as the daemon matches.
func (f *fakeAPI) Archived(_ context.Context, search string) (model.Archived, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.searches = append(f.searches, search)
	v := model.Archived{View: "archived", Seq: 1, Search: search, Total: len(f.archived), Agents: []model.Agent{}}
	for _, a := range f.archived {
		said, ok := f.said[a.ID]
		ok = ok && search == f.saidFor
		switch {
		case matchesWords(a, search, a.Goal, a.DoneWhen):
		case ok:
			if v.Said == nil {
				v.Said = map[string]model.SaidLine{}
			}
			v.Said[a.ID] = said
		default:
			continue
		}
		v.Agents = append(v.Agents, a)
	}
	if strings.TrimSpace(search) != "" {
		v.Note = f.archivedNote
	}
	v.Matching = len(v.Agents)
	return v, nil
}

// Search is what was found for the words asked, recording them.
func (f *fakeAPI) Search(_ context.Context, query string, _ int) (model.Found, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saidSearches = append(f.saidSearches, query)
	if f.foundErr != nil {
		return model.Found{}, f.foundErr
	}
	if query != f.found.Search {
		return model.Found{Search: query, State: cmp.Or(f.found.State, model.SearchReady), Note: f.found.Note, Conversations: []model.FoundConversation{}}, nil
	}
	return f.found, nil
}

// registry is the action registry as the daemon serves it.
func registry() []model.Action { return state.Actions() }

// fakeTerminal is a terminal app that focuses whatever it's asked to, or
// fails with err, recording what it was asked.
type fakeTerminal struct {
	mu   sync.Mutex
	refs []terminal.Ref
	err  error
}

func (*fakeTerminal) CanFocus(terminal.Ref) bool { return true }

func (f *fakeTerminal) Focus(_ context.Context, ref terminal.Ref) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refs = append(f.refs, ref)
	return ref.ID, f.err
}

// fakeOpener is the board's terminal, app, which opens tabs and splits when
// it is iTerm2 or Ghostty and shows agents in place unless inAttnTmux. It
// records each open as how ("enter", "go", "split", "shell" or "here") and
// the agent id, failing with err. hangs never answers until its context ends,
// like a script cut short; stuck waits to be closed whatever the context,
// like a stat on a hung network mount. A handover runs attach with the id
// (or true, which exits at once, without one), recorded in handovers, with
// --synced before the id when the terminal supports synchronized updates.
// GoTo finds an agent where shownIn says: nowhere by default, a tab, or the
// board's split.
type fakeOpener struct {
	mu         sync.Mutex
	app        model.Terminal
	inAttnTmux bool
	// noSplits is a terminal that opens tabs alone.
	noSplits bool
	// windows is one that opens windows in place of splits, as Ghostty on
	// Linux.
	windows   bool
	shownIn   model.Place
	opened    []string
	err       error
	hangs     bool
	stuck     chan struct{}
	attach    []string
	handovers []*terminal.Handover
	// signs is the script SignIn hands over to, as /bin/sh's, or "" for one
	// that ends at once; signIns are its handovers.
	signs   string
	signIns []*terminal.Handover
	// ifNeeded is whether the last was asked for only if one is needed.
	ifNeeded bool
	// logs and logIns are Login's, as signs and signIns are SignIn's.
	logs   string
	logIns []*terminal.Handover
	// synced records whether each handover was asked to hold the frame.
	synced []bool
	// handing, unless nil, is called as a handover is asked for.
	handing func()
	// lines, views and hosts are the status line settings, views and agents'
	// hosts Split was asked with.
	lines []model.StatusLine
	views []model.View
	hosts []string
	// tab is what TabOf finds; reattached is the agents Reattach was asked to run
	// attn attach on, failed by reattachErr.
	tab         terminal.Tab
	reattached  []string
	reattachErr error
	// relaunch is what Relaunch returns.
	relaunch []string
}

func (f *fakeOpener) Relaunch() []string { return f.relaunch }

func (f *fakeOpener) TabOf(model.Agent) terminal.Tab {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tab
}

func (f *fakeOpener) Reattach(_ context.Context, tab terminal.Tab, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if tab != f.tab {
		return errors.New("another tab")
	}
	f.reattached = append(f.reattached, id)
	return f.reattachErr
}

func (f *fakeOpener) CanOpen() bool {
	return f.app == model.TerminalITerm2 || f.app == model.TerminalGhostty || f.app == model.TerminalRex
}

func (f *fakeOpener) CanSplit() bool { return f.CanOpen() && !f.noSplits }

func (f *fakeOpener) OpensWindows() bool { return f.CanSplit() && f.windows }

func (f *fakeOpener) App() model.Terminal { return f.app }

func (f *fakeOpener) InPlace() bool { return !f.inAttnTmux }

func (f *fakeOpener) Handover(ctx context.Context, id string, synced bool) (*terminal.Handover, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened = append(f.opened, "here "+id)
	f.synced = append(f.synced, synced)
	if f.handing != nil {
		f.handing()
	}
	if f.inAttnTmux {
		return nil, terminal.ErrCantOpen
	}
	argv := []string{"/usr/bin/true"}
	if len(f.attach) > 0 {
		argv = slices.Clone(f.attach)
		if synced {
			argv = append(argv, "--synced")
		}
		argv = append(argv, id)
	}
	h := terminal.NewHandover(ctx, argv)
	f.handovers = append(f.handovers, h)
	return h, nil
}

func (f *fakeOpener) SignIn(ctx context.Context, host, harness string, ifNeeded bool) (*terminal.Handover, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ifNeeded = ifNeeded
	opened := "sign in " + host
	if harness != model.HarnessClaude {
		opened += " " + harness
	}
	f.opened = append(f.opened, opened)
	if f.inAttnTmux {
		return nil, terminal.ErrCantOpen
	}
	h := terminal.NewSignIn(ctx, host, harness, []string{"/bin/sh", "-c", f.signs})
	f.signIns = append(f.signIns, h)
	return h, nil
}

func (f *fakeOpener) Login(ctx context.Context, l terminal.Login) (*terminal.Handover, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened = append(f.opened, strings.TrimPrefix(l.Command(), "attn host "))
	if f.inAttnTmux {
		return nil, terminal.ErrCantOpen
	}
	h := terminal.NewLogin(ctx, l, []string{"/bin/sh", "-c", f.logs})
	f.logIns = append(f.logIns, h)
	return h, nil
}

func (f *fakeOpener) Enter(ctx context.Context, a model.Agent) error {
	return f.open(ctx, "enter", a.ID)
}
func (f *fakeOpener) GoTo(ctx context.Context, a model.Agent) error {
	if err := f.open(ctx, "go", a.ID); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch f.shownIn {
	case model.PlaceSplit:
		return terminal.ErrInSplit
	case model.PlaceTab, model.PlaceBoard:
		return nil
	}
	return terminal.ErrNotShown
}

func (f *fakeOpener) Split(ctx context.Context, a model.Agent, setting model.StatusLine, view model.View) error {
	f.mu.Lock()
	f.lines, f.views, f.hosts = append(f.lines, setting), append(f.views, view), append(f.hosts, a.Host)
	f.mu.Unlock()
	return f.open(ctx, "split", a.ID)
}
func (f *fakeOpener) Shell(ctx context.Context, a model.Agent) error {
	return f.open(ctx, "shell", a.ID)
}

func (f *fakeOpener) open(ctx context.Context, how, id string) error {
	f.mu.Lock()
	f.opened = append(f.opened, how+" "+id)
	hangs, stuck, err := f.hangs, f.stuck, f.err
	f.mu.Unlock()
	if stuck != nil {
		<-stuck
	}
	if hangs {
		<-ctx.Done()
		return fmt.Errorf("ask %s: %w: interrupted: %w", f.app.Name(), terminal.ErrFailed, ctx.Err())
	}
	return err
}

// asked is what f was asked to open so far.
func (f *fakeOpener) asked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.opened)
}

// openerOf is the fake terminal m's board runs in.
func openerOf(m Model) *fakeOpener { return m.here.(*fakeOpener) }

// apps are the board's terminal apps, iTerm2, Ghostty and Rex, each term.
func apps(term *fakeTerminal) *terminal.Tabs {
	return terminal.NewTabs(terminal.Apps{model.TerminalITerm2: term, model.TerminalGhostty: term, model.TerminalRex: term})
}

// boardModel is the board at w×h showing f, with nothing in flight.
func boardModel(t testing.TB, f fixture, w, h int) Model {
	t.Helper()
	m, _ := apiModel(t, f, w, h)
	return m
}

// apiModel is boardModel, with the fake it works through.
func apiModel(t testing.TB, f fixture, w, h int) (Model, *fakeAPI) {
	t.Helper()
	m, api, _ := enterModel(t, f, w, h)
	return m, api
}

// enterModel is apiModel, with the terminal app agents' tabs are in.
func enterModel(t testing.TB, f fixture, w, h int) (Model, *fakeAPI, *fakeTerminal) {
	t.Helper()
	api, term := &fakeAPI{f: f}, &fakeTerminal{}
	m := newModel(t.Context(), api, apps(term), &fakeOpener{app: model.TerminalITerm2}, func() time.Time { return testNow })
	m.after = func(d time.Duration, msg tea.Msg) tea.Cmd { return func() tea.Msg { return timedMsg{d, msg} } }
	km := api.keyMap()
	m = send(t, m, dataMsg{board: f.Board, status: f.Status, usage: &f.Usage, actions: registry(), keys: &km, at: testNow})
	return send(t, m, tea.WindowSizeMsg{Width: w, Height: h}), api, term
}

// timedMsg is what a timer the board set delivers at once: msg, due after d.
type timedMsg struct {
	d   time.Duration
	msg tea.Msg
}

func send(t testing.TB, m Model, msg tea.Msg) Model {
	t.Helper()
	next, _ := m.Update(msg)
	return next.(Model)
}

// key is the key press Bubble Tea makes of k, named as attn names keys: a
// character or named key, optionally with ctrl, alt or shift (ctrl+u, alt+b,
// alt+left, shift+tab).
func key(k string) tea.KeyPressMsg {
	var mods tea.KeyMod
	base := k
	for _, m := range []struct {
		prefix string
		mod    tea.KeyMod
	}{{"ctrl+", tea.ModCtrl}, {"alt+", tea.ModAlt}, {"shift+", tea.ModShift}} {
		if rest, ok := strings.CutPrefix(base, m.prefix); ok && rest != "" {
			mods, base = mods|m.mod, rest
		}
	}
	special := map[string]rune{
		"enter": tea.KeyEnter, "up": tea.KeyUp, "down": tea.KeyDown, "backspace": tea.KeyBackspace, "delete": tea.KeyDelete,
		"left": tea.KeyLeft, "right": tea.KeyRight, "home": tea.KeyHome, "end": tea.KeyEnd, "esc": tea.KeyEscape, "tab": tea.KeyTab,
		"pgup": tea.KeyPgUp, "pgdown": tea.KeyPgDown,
	}
	switch r, ok := special[base]; {
	case ok:
		return tea.KeyPressMsg{Code: r, Mod: mods}
	case base == "space":
		return tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
	case mods != 0:
		return tea.KeyPressMsg{Code: []rune(base)[0], Mod: mods}
	}
	return tea.KeyPressMsg{Code: []rune(base)[0], Text: base}
}

func press(t testing.TB, m Model, pressed ...string) Model {
	t.Helper()
	for _, k := range pressed {
		m = send(t, m, key(k))
	}
	return m
}

func selectedTitle(m Model) string {
	a, ok := m.selected()
	if !ok {
		return ""
	}
	return a.Title
}

func TestNavigation(t *testing.T) {
	m := boardModel(t, loadFixture(t, "mixed"), 120, 32)
	steps := []struct {
		keys    []string
		col     int
		title   string
		comment string
	}{
		{nil, 0, "M5 weekly digest", "starts on the first card"},
		{[]string{"j"}, 0, "fix token refresh race", "j moves down"},
		{[]string{"down", "down"}, 0, "design attn", "down moves down"},
		{[]string{"G"}, 0, "git-repos-q6", "G goes to the bottom"},
		{[]string{"j"}, 0, "git-repos-q6", "j stops at the bottom"},
		{[]string{"g"}, 0, "M5 weekly digest", "g goes to the top"},
		{[]string{"k", "up"}, 0, "M5 weekly digest", "k stops at the top"},
		{[]string{"j", "l"}, 1, "ingest pipeline perf", "l switches columns"},
		{[]string{"end"}, 1, "~", "end goes to the bottom"},
		{[]string{"home", "h"}, 0, "fix token refresh race", "h switches back, keeping that column's row"},
		{[]string{"left"}, 0, "fix token refresh race", "h stops at the first column"},
		{[]string{"l", "l", "l", "j"}, 3, "flaky test hunt", "l reaches Paused"},
		{[]string{"right"}, 3, "flaky test hunt", "l stops at the last column"},
	}
	for _, s := range steps {
		m = press(t, m, s.keys...)
		if m.col != s.col || selectedTitle(m) != s.title {
			t.Errorf("%s: column %d on %q, want column %d on %q", s.comment, m.col, selectedTitle(m), s.col, s.title)
		}
	}
}

func TestNextNeedsYou(t *testing.T) {
	// degraded: question, approval, unknown, error, turn done, turn done; then
	// three running.
	m := boardModel(t, loadFixture(t, "degraded"), 120, 32)
	m = press(t, m, "l", "j")
	want := []string{"M5 weekly digest", "fix token refresh race", "nightly import", "design attn", "git-repos-q6", "M5 weekly digest"}
	for i, title := range want {
		m = press(t, m, "!")
		if m.col != 0 || selectedTitle(m) != title {
			t.Errorf("! #%d: column %d on %q, want %q (unknown is skipped, and it wraps)", i+1, m.col, selectedTitle(m), title)
		}
	}

	// From the unknown agent, ! goes to the next one that needs you.
	m = press(t, m, "g", "j", "j")
	if selectedTitle(m) != "dependency audit" {
		t.Fatalf("on %q", selectedTitle(m))
	}
	if m = press(t, m, "!"); selectedTitle(m) != "nightly import" {
		t.Errorf("! from unknown went to %q", selectedTitle(m))
	}

	// An ended agent whose time came needs you, though its activity is ended.
	f := loadFixture(t, "degraded")
	due := &f.Board.Columns[0].Rows[3]
	due.Activity, due.Because = model.ActivityEnded, model.BecauseExited
	m = press(t, boardModel(t, f, 120, 32), "g", "j", "j")
	if m = press(t, m, "!"); selectedTitle(m) != due.Title {
		t.Errorf("! from unknown went to %q, not the due agent", selectedTitle(m))
	}

	// Nothing needs you: ! does nothing.
	f = loadFixture(t, "degraded")
	f.Board.Columns[0].Rows = f.Board.Columns[0].Rows[2:3] // just the unknown
	m = press(t, boardModel(t, f, 120, 32), "l")
	if m = press(t, m, "!"); m.col != 1 || selectedTitle(m) != "ingest pipeline perf" {
		t.Errorf("! with nothing needing you moved to column %d, %q", m.col, selectedTitle(m))
	}
}

// Against the real API: the board lists what needs you newest first within
// each tier, approvals, questions and dialogs above finished turns, and ! on
// the board and ] in an agent's view follow that order.
func TestNeedsYouNewestFirst(t *testing.T) {
	now := time.Now()
	run := func(pid int, name string, activity model.Activity, because model.Because, ago time.Duration) node.Run {
		return node.Run{Key: fmt.Sprintf("pid:%d:%d", pid, pid), Harness: "claude", PID: pid, Kind: model.KindInteractive, Cwd: "/Users/test/p", Name: name,
			Activity: activity, Because: because, ChangedAt: now.Add(-ago)}
	}
	n := apitest.NewNode(node.Snapshot{
		Runs: []node.Run{
			run(1, "old turn", model.ActivityNeedsYou, model.BecauseTurnDone, 30*time.Minute),
			run(2, "old approval", model.ActivityNeedsYou, model.BecauseApproval, 20*time.Minute),
			run(3, "new turn", model.ActivityNeedsYou, model.BecauseTurnDone, 2*time.Minute),
			run(4, "new question", model.ActivityNeedsYou, model.BecauseQuestion, 5*time.Minute),
			run(5, "at work", model.ActivityRunning, "", time.Minute),
		},
		Health: node.Health{Interval: 2 * time.Second, Harnesses: []node.HarnessHealth{{Harness: "claude", LastSuccess: now}}},
	})
	s := apitest.Start(t, n, apitest.Options{})
	m := newModel(t.Context(), s.Client, apps(&fakeTerminal{}), &fakeOpener{app: model.TerminalITerm2}, func() time.Time { return now })
	m = send(t, m, tea.WindowSizeMsg{Width: 120, Height: 32})
	m = send(t, m, m.fetchCmd()())

	order := []string{"new question", "old approval", "new turn", "old turn", "at work"}
	m = press(t, m, "l")
	for i, title := range order[:4] {
		if m = press(t, m, "!"); selectedTitle(m) != title {
			t.Errorf("! #%d went to %q, want %q", i+1, selectedTitle(m), title)
		}
	}
	m = press(t, m, "!", "d")
	for _, title := range order[1:] {
		m = press(t, m, "]")
		if a, _ := m.openAgentNow(); a.Title != title {
			t.Errorf("] opened %q, want %q", a.Title, title)
		}
	}
}

// The selection follows its agent when the board changes: across columns,
// and, when it is gone, the column stays and the row clamps.
func TestSelectionFollowsTheAgent(t *testing.T) {
	f := loadFixture(t, "mixed")
	m := press(t, boardModel(t, f, 120, 32), "l", "j") // "bump protos in 4 repos"
	moving := m.board.Columns[1].Rows[1]

	// It finishes its turn: it moves to Needs you, at the end.
	moved := loadFixture(t, "mixed")
	running := moved.Board.Columns[1].Rows
	moving.Activity, moving.Because = model.ActivityNeedsYou, model.BecauseTurnDone
	moved.Board.Columns[0].Rows = append(moved.Board.Columns[0].Rows, moving)
	moved.Board.Columns[1].Rows = []model.Agent{running[0], running[2]}
	m = send(t, m, dataMsg{board: moved.Board, status: moved.Status, at: testNow})
	if m.col != 0 || selectedTitle(m) != "bump protos in 4 repos" || m.rows[0] != 5 {
		t.Errorf("after it moved: column %d row %d on %q", m.col, m.rows[0], selectedTitle(m))
	}

	// It ends: the column stays, the row clamps to the last card.
	gone := loadFixture(t, "mixed")
	gone.Board.Columns[1].Rows = moved.Board.Columns[1].Rows
	m = send(t, m, dataMsg{board: gone.Board, status: gone.Status, at: testNow})
	if m.col != 0 || m.rows[0] != 4 || selectedTitle(m) != "git-repos-q6" {
		t.Errorf("after it ended: column %d row %d on %q", m.col, m.rows[0], selectedTitle(m))
	}
}

func TestOtherKeysAreIgnored(t *testing.T) {
	m := press(t, boardModel(t, loadFixture(t, "mixed"), 120, 32), "j")
	// u (resume) is an action, but not one this agent's actions hold.
	for _, k := range []string{"space", "/", ":", "1", "2", "x", "esc", "u", "[", "]", "="} {
		next, cmd := m.Update(key(k))
		if cmd != nil {
			t.Errorf("%q gave a command", k)
		}
		if n := next.(Model); n.col != m.col || selectedTitle(n) != selectedTitle(m) {
			t.Errorf("%q moved the selection", k)
		}
	}
}

func TestQuit(t *testing.T) {
	for _, k := range []string{"q", "ctrl+c"} {
		next, cmd := boardModel(t, loadFixture(t, "mixed"), 120, 32).Update(key(k))
		if !beginsToQuit(next, cmd) {
			t.Errorf("%s doesn't quit", k)
		}
	}
}

// One fetch at a time: changes during a fetch cause exactly one more.
func TestFetchCoalesces(t *testing.T) {
	fetcher := &fakeAPI{f: loadFixture(t, "mixed")}
	m := newModel(t.Context(), fetcher, apps(&fakeTerminal{}), &fakeOpener{app: model.TerminalITerm2}, func() time.Time { return testNow }) // Init's fetch is in flight
	change := noticeMsg{event: client.Event{Type: client.EventChange, Seq: 2}}
	for range 3 {
		next, cmd := m.Update(change)
		if cmd != nil {
			t.Fatal("a change during a fetch started another")
		}
		m = next.(Model)
	}
	next, cmd := m.Update(dataMsg{board: fetcher.f.Board, status: fetcher.f.Status, at: testNow})
	if cmd == nil {
		t.Fatal("no refetch after changes arrived during the fetch")
	}
	m = next.(Model)
	// The first board titles the terminal too (title.go).
	msgs := msgsOf(cmd)
	i := slices.IndexFunc(msgs, func(msg tea.Msg) bool { _, ok := msg.(dataMsg); return ok })
	if i < 0 || fetcher.fetches != 1 {
		t.Fatalf("refetch gave %T after %d fetches", msgs, fetcher.fetches)
	}
	if _, cmd := m.Update(msgs[i]); cmd != nil {
		t.Error("a second refetch without a new change")
	}
}

// msgsOf is what cmd delivers, flattening batches, in order.
func msgsOf(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	batch, ok := msg.(tea.BatchMsg)
	if !ok {
		return []tea.Msg{msg}
	}
	var msgs []tea.Msg
	for _, c := range batch {
		msgs = append(msgs, msgsOf(c)...)
	}
	return msgs
}

func TestDisconnectAndReconnect(t *testing.T) {
	m := boardModel(t, loadFixture(t, "mixed"), 120, 32)
	first := testNow.Add(30 * time.Second)
	m = send(t, m, disconnectedMsg{err: "EOF", at: first})
	m = send(t, m, disconnectedMsg{err: "dial unix: no such file", at: first.Add(time.Second)})
	if !m.disconnectedAt.Equal(first) {
		t.Errorf("disconnected since %s, want the first disconnect %s", m.disconnectedAt, first)
	}
	next, cmd := m.Update(connectedMsg{})
	if m = next.(Model); !m.disconnectedAt.IsZero() || cmd == nil {
		t.Errorf("reconnecting: disconnected %s, refetch %v", m.disconnectedAt, cmd != nil)
	}
}

func TestBackgroundColorPicksTheScheme(t *testing.T) {
	m := boardModel(t, loadFixture(t, "mixed"), 120, 32)
	m = send(t, m, tea.BackgroundColorMsg{Color: hex("#fafafa")})
	if m.pal.ink != lightPalette().ink {
		t.Error("a light background didn't select the light tokens")
	}
	m = send(t, m, tea.BackgroundColorMsg{Color: hex("#282a36")})
	if m.pal.ink != darkPalette().ink || m.pal.raised == darkPalette().raised {
		t.Error("a dark background didn't derive dark surfaces from it")
	}
}

func TestTickAgesTimes(t *testing.T) {
	m := boardModel(t, loadFixture(t, "mixed"), 120, 32)
	next, cmd := m.Update(tickMsg(testNow.Add(time.Hour)))
	if cmd == nil {
		t.Error("the tick doesn't reschedule itself")
	}
	if got := next.(Model).now; !got.Equal(testNow.Add(time.Hour)) {
		t.Errorf("now = %s", got)
	}
}

// A stack shows the window of its items that keeps the cursor in view, with a
// row above and below counting what's hidden, all within its rows: one-row
// items (Archived, the keys, a short board) or five-row cards.
func TestStackWindow(t *testing.T) {
	cards := framedCards.stack()
	tests := []struct {
		s                   stack
		n, h, cursor, start int
		wantStart, wantEnd  int
	}{
		{rowStack, 5, 10, 3, 0, 0, 5},     // everything fits
		{rowStack, 20, 10, 0, 0, 0, 9},    // ▼ takes a row
		{rowStack, 20, 10, 8, 0, 0, 9},    // still visible
		{rowStack, 20, 10, 9, 0, 2, 10},   // ▲ and ▼ each take a row
		{rowStack, 20, 10, 19, 2, 11, 20}, // at the end: ▲ only
		{rowStack, 20, 10, 15, 11, 11, 20},
		{rowStack, 20, 10, 5, 11, 5, 13}, // moving up pulls the window up
		{cards, 3, 15, 2, 0, 0, 3},       // 3 cards fit in 15
		{cards, 4, 15, 0, 0, 0, 2},       // 2 cards, and ▼
		{cards, 9, 14, 0, 0, 0, 2},       // 80×24: two cards a column
		{cards, 9, 14, 2, 0, 1, 3},       // ▲ and ▼ around two cards
		{cards, 9, 14, 8, 1, 7, 9},       // at the end: ▲ only, reaching back up
		{cards, 9, 14, 3, 7, 3, 5},       // moving up pulls the window up
		{cards, 16, 40, 15, 0, 9, 16},    // 200×50: seven cards
		{cards, 2, 7, 1, 0, 1, 2},        // one card, with ▲ and ▼ rows
	}
	for _, tt := range tests {
		start, end := tt.s.window(tt.n, tt.h, tt.cursor, tt.start)
		if start != tt.wantStart || end != tt.wantEnd {
			t.Errorf("%+v.window(%d, %d, %d, %d) = [%d, %d), want [%d, %d)", tt.s, tt.n, tt.h, tt.cursor, tt.start, start, end, tt.wantStart, tt.wantEnd)
		}
		rows := (end-start)*tt.s.size + (end-start-1)*tt.s.gap
		if start > 0 {
			rows++
		}
		if end < tt.n {
			rows++
		}
		if rows > tt.h || tt.cursor < start || tt.cursor >= end {
			t.Errorf("%+v.window(%d, %d, %d, %d): %d rows for h %d, cursor visible %v", tt.s, tt.n, tt.h, tt.cursor, tt.start, rows, tt.h, tt.cursor >= start && tt.cursor < end)
		}
	}
}
