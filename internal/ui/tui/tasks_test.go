package tui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

func (f *fakeAPI) Tasks(context.Context) (model.Tasks, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.taskReads++
	if f.noTasks {
		return model.Tasks{}, &client.APIError{Status: http.StatusNotFound}
	}
	t := f.tasks
	t.Requests = slices.Clone(t.Requests)
	return t, f.tasksErr
}

func (f *fakeAPI) Task(_ context.Context, id string) (model.TaskDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.tasks.Requests {
		for _, t := range r.Tasks {
			if t.ID == id {
				d := f.details[id]
				r.Tasks = nil
				d.Task, d.Request = t, r
				return d, f.tasksErr
			}
		}
	}
	return model.TaskDetail{}, &client.APIError{Status: http.StatusNotFound, Problem: model.Problem{Detail: "no task " + id}}
}

func (f *fakeAPI) CancelTask(_ context.Context, id string) (model.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calledOff = append(f.calledOff, id)
	return model.Task{ID: id}, f.cancelErr
}

func (f *fakeAPI) AnswerChief(_ context.Context, id int64, text string) (model.Chief, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lineAnswers = append(f.lineAnswers, fmt.Sprintf("%d %s", id, text))
	if f.sayErr != nil {
		return model.Chief{}, f.sayErr
	}
	f.chief.Says = slices.DeleteFunc(slices.Clone(f.chief.Says), func(l model.ChiefSays) bool { return l.ID == id })
	f.chief.News = &model.ChiefNews{Answers: 1}
	return f.chief, nil
}

// taskAgent is an agent with task id, in state because of because, saying
// detail, since ago.
func taskAgent(id, title string, state model.State, because model.Because, detail string, ago time.Duration) *model.Agent {
	a := model.Agent{
		ID: "a-0000000000" + id, Title: title, Task: "t-0000000000" + id, Folder: "importer", Cwd: "/Users/test/src/importer",
		Harness: model.HarnessClaude, Runtime: model.RuntimeTmux, RunID: "r-0000000000" + id, Terminal: model.TerminalTmux, TTY: "/dev/ttys0" + id,
		State: state, Because: because, Detail: detail, Display: model.DisplayFor(state, because), Since: testNow.Add(-ago), CreatedAt: testNow.Add(-time.Hour),
		Model: "claude-opus-5-5", Version: "2.1.304", Activity: model.ActivityRunning, Actions: []string{model.ActionDone, model.ActionDrop, model.ActionEdit},
	}
	switch {
	case !state.OnBoard():
		a.Activity, a.Actions = model.ActivityEnded, nil
	case state == model.StateNeedsYou:
		a.Activity = model.ActivityNeedsYou
	}
	return &a
}

// started is the task of agent a, at work since it was created.
func started(a *model.Agent) model.Task {
	return model.Task{
		ID: a.Task, Title: a.Title, DoneWhen: "the tests pass ten times in a row and the change is in review", Folder: a.Cwd, Harness: a.Harness,
		Phase: model.TaskStarted, CreatedAt: a.CreatedAt, StartedAt: a.CreatedAt, Agent: a,
	}
}

// endedTask is task id, ended ago as end says.
func endedTask(id, title string, end model.TaskEnd, ago time.Duration) model.Task {
	return model.Task{
		ID: "t-0000000000" + id, Title: title, DoneWhen: "it is merged", Folder: "/Users/test/src/docs", Harness: model.HarnessClaude,
		Phase: model.TaskEnded, Ended: end, CreatedAt: testNow.Add(-ago - time.Hour), StartedAt: testNow.Add(-ago - time.Hour), EndedAt: testNow.Add(-ago),
	}
}

// steps are a task's: x done, > at it, . to do.
func steps(ss ...string) []model.TaskStep {
	out := make([]model.TaskStep, len(ss))
	for i, s := range ss {
		out[i] = model.TaskStep{Text: s[1:], State: map[byte]model.StepState{'x': model.StepDone, '>': model.StepDoing, '.': model.StepTodo}[s[0]]}
	}
	return out
}

// tasksFixture is what you asked for in every state a task has: something that
// needs you; under way; all ended; and a request attn couldn't
// read. They come newest first, as the daemon serves them.
func tasksFixture() model.Tasks {
	at := func(ago time.Duration) time.Time { return testNow.Add(-ago) }
	leak := started(taskAgent("11", "find the importer's leak", model.StateNeedsYou, model.BecauseTurnDone, "turn done", 4*time.Minute))
	leak.Needs, leak.Stands, leak.NextStep = "which release the fix goes in", "the leak is in the batch reader; the fix is ready", "open the pull request"
	flaky := started(taskAgent("12", "fix the flaky import test", model.StateRunning, "", "Bash: go test ./importer -count=10", 38*time.Minute))
	flaky.Stands, flaky.NextStep = "in review, round 2", "answer the second review"
	flaky.Agent.Busy = "has 2 subagents · 1 shell command running"
	flaky.Steps, flaky.WroteAt = steps("xFind why it fails", "xFix the race", ">Run it ten times in a row", ".Second review", ".Open the pull request"), at(time.Minute)
	leak.Steps, leak.WroteAt = steps("xReproduce the leak", "xFind what holds the memory", "xStream the rows", "xRun it for two hours", ">Put it in a release"), at(4*time.Minute)
	rotate := started(taskAgent("13", "rotate the deploy keys", model.StateNeedsYou, model.BecauseApproval, "approve Bash: gh secret set DEPLOY_KEY", 11*time.Minute))
	rotate.Agent.Pending = &model.Pending{}
	queued := func(id, title, waits string, ago time.Duration) model.Task {
		return model.Task{ID: "t-0000000000" + id, Title: title, DoneWhen: "every repo is on the new version", Folder: "/Users/test/src/protos", Harness: model.HarnessClaude,
			Phase: model.TaskQueued, Waits: waits, CreatedAt: at(ago)}
	}
	bump := queued("14", "bump protos in 4 repos", "after rotate the deploy keys", 40*time.Minute)
	bump.After = rotate.ID
	place := queued("15", "読み込みを速くする ⚡", "a place: 5 of 5 agents are at work", 3*time.Minute)
	starting := queued("16", "write the changelog", "", 20*time.Second)
	starting.Phase = model.TaskStarting
	held := queued("17", "publish the docs", "after dark mode for the docs, which was dropped", 26*time.Hour)
	held.Held, held.After = true, "t-000000000018"
	audit := started(taskAgent("23", "audit the dependencies", model.StateWaiting, "", "waiting on CI", 2*time.Hour))
	dark := endedTask("18", "dark mode for the docs", model.TaskDropped, 25*time.Hour)
	dark.Agent = taskAgent("18", dark.Title, model.StateDropped, "", "dropped", 25*time.Hour)
	merged := endedTask("19", "upgrade the linter", model.TaskDone, 50*time.Hour)
	merged.Outcome = "merged as #412, with two rules off"
	merged.Checked, merged.Unchecked = "every repo lints clean on the new version", "the two rules that are off"
	failed := endedTask("20", "upgrade the formatter", model.TaskFailed, 51*time.Hour)
	failed.Why, failed.StartedAt = "Claude isn't logged in", time.Time{}
	off := endedTask("21", "upgrade the test runner", model.TaskCanceled, 50*time.Hour)
	off.StartedAt = time.Time{}
	unread := endedTask("22", "tidy the scripts", model.TaskDone, 80*time.Hour)
	return model.Tasks{
		Requests: []model.TaskRequest{
			{ID: "q-1", Text: "読み込みが遅いので速くして、それから変更履歴も書いてください 🙏", At: at(3 * time.Minute), Tasks: []model.Task{place, starting}},
			{ID: "q-2", Text: "fix the flaky import test and look into the memory leak", At: at(58 * time.Minute), Tasks: []model.Task{leak, flaky}},
			{ID: "q-3", Text: "rotate the deploy keys, then bump protos everywhere", At: at(100 * time.Minute), Tasks: []model.Task{rotate, bump}},
			{ID: "q-4", Text: "dark mode for the docs, then publish them, and audit what we depend on while you are at it, please", At: at(27 * time.Hour),
				Tasks: []model.Task{dark, held, audit}},
			{ID: "q-5", Text: "bring the tools up to date", At: at(52 * time.Hour), Tasks: []model.Task{merged, failed, off}},
			{ID: "q-6", At: at(81 * time.Hour), Tasks: []model.Task{unread}},
		},
		Limits: model.TaskLimits{Agents: 5, MaxAgents: 5, Today: 7, MaxADay: 30},
	}
}

// tasksModel is the chief's view at w×h with its desk running and tasks served,
// once they are read.
func tasksModel(t *testing.T, tasks model.Tasks, w, h int, setup ...func(*fakeAPI)) (Model, *fakeAPI) {
	t.Helper()
	desk := deskAgent(true)
	m, api, _ := chiefModel(t, chiefOf(&desk, true), w, h)
	api.tasks = tasks
	for _, s := range setup {
		s(api)
	}
	m, cmd := m.openChief()
	return send(t, settle(t, m, cmd), cardsReadMsg{}), api
}

// onItem is m with the card of the task titled title shown.
func onItem(t *testing.T, m Model, title string) Model {
	t.Helper()
	for i, c := range m.cards() {
		if c.task != nil && c.task.Title == title {
			m.chiefRow = i
			return m
		}
	}
	t.Fatalf("no card of %q", title)
	return m
}

// selectedItem is the title of the task whose card shows, else the card's key.
func selectedItem(m Model) string {
	c, ok := m.cardSelected()
	switch {
	case !ok:
		return ""
	case c.task != nil:
		return c.task.Title
	}
	return c.key()
}

// The chief's view is a card, of what waits for you first, over the work and what has
// finished: large, on a small screen, and on each kind of card.
func TestTasksGolden(t *testing.T) {
	for _, tt := range []struct {
		name, on string
		w, h     int
	}{
		{"chief_tasks_120x32", "", 120, 32},
		{"chief_tasks_160x50", "fix the flaky import test", 160, 50},
		{"chief_tasks_80x24", "fix the flaky import test", 80, 24},
		{"chief_tasks_60x20", "", 60, 20},
		{"chief_tasks_40x12", "upgrade the linter", 40, 12},
		{"chief_tasks_finished_120x40", "upgrade the linter", 120, 40},
		{"chief_tasks_held_80x24", "publish the docs", 80, 24},
		{"chief_tasks_with_chief_100x40", "find the importer's leak", 100, 40},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, _ := tasksModel(t, tasksFixture(), tt.w, tt.h)
			if tt.on != "" {
				m = onItem(t, m, tt.on)
			}
			golden(t, tt.name, m)
		})
	}
}

// sayingChief is a chief whose desk asks something, where ask is set, with two lines for you
// and news of its agents that waits for you to leave the desk.
func sayingChief(ask bool) model.Chief {
	desk := deskAgent(true)
	if ask {
		desk.Because, desk.Detail, desk.Pending, desk.Since = model.BecauseQuestion, "question: Should the leak fix go out in this release, or wait?", &model.Pending{}, testNow.Add(-4*time.Minute)
	}
	c := chiefOf(&desk, true)
	c.Says = []model.ChiefSays{
		{ID: 7, At: testNow.Add(-4 * time.Minute), Task: "t-000000000011", Text: "Which release should the leak fix go in?",
			Why:     "The fix is reviewed and tested, and memory stays flat for two hours. This release ships today; the next one is two weeks away.",
			Choices: []string{"This release", "The next one"}, Suggest: 1},
		{ID: 8, At: testNow.Add(-2 * time.Minute), Text: "The docs you asked about are ready to read: docs/import.md"},
	}
	c.News = &model.ChiefNews{Tasks: 2, Waits: "you to leave the desk, or 2 minutes without a key there"}
	return c
}

// What the chief asks, and has for you, are the first cards, with the answers it
// offers; on short screens too, where they all still show. Your own words go on the
// card.
func TestChiefSaysGolden(t *testing.T) {
	for _, tt := range []struct {
		name      string
		w, h      int
		ask       bool
		proposals bool
		press     []string
	}{
		{"chief_says_120x40", 120, 40, false, false, nil},
		{"chief_says_80x24", 80, 24, true, false, nil},
		{"chief_says_60x20", 60, 20, true, false, nil},
		{"chief_says_40x10", 40, 10, true, false, nil},
		{"chief_says_line_80x24", 80, 24, false, false, []string{"j"}},
		{"chief_says_desk_80x24", 80, 24, true, false, []string{"j", "j"}},
		{"chief_says_reply_100x32", 100, 32, false, false, []string{"r", "N", "e", "x", "t"}},
		{"chief_says_proposal_120x40", 120, 40, true, true, []string{"j", "j", "j", "j", "j"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, _ := tasksModel(t, tasksFixture(), tt.w, tt.h, func(api *fakeAPI) { api.chief = sayingChief(tt.ask) })
			if tt.proposals {
				m, _ = tasksModel(t, tasksFixture(), tt.w, tt.h, func(api *fakeAPI) {
					api.chief = sayingChief(tt.ask)
					withProposals(api, proposalsFor(m.board.Columns[0].Rows[1]))
				})
			}
			golden(t, tt.name, press(t, m, tt.press...))
		})
	}
}

// A click on a row of the list shows its card, on the card opens its task's page, and
// on an answer gives it.
func TestChiefSaysMouse(t *testing.T) {
	m, api := tasksModel(t, tasksFixture(), 120, 40, func(api *fakeAPI) { api.chief = sayingChief(true) })
	m = withMouse(m, model.MouseOn)
	if on := click(t, m, "audit the dependencies"); selectedItem(on) != "audit the dependencies" || on.chiefIn != chiefCards {
		t.Errorf("a click on the list: on %q, level %v", selectedItem(on), on.chiefIn)
	} else if page := click(t, on, "waiting on CI"); page.chiefIn != chiefTask {
		t.Errorf("a click on the card: level %v", page.chiefIn)
	}
	click(t, m, "The next one")
	if !slices.Equal(api.lineAnswers, []string{"7 The next one"}) {
		t.Errorf("a click on an answer: %q", api.lineAnswers)
	}
}

// Where there is no tree to show, the box says how to begin, or why there is
// nothing: with no desk yet, with the chief off, where attn can't start it, with a
// daemon from before tasks, and with one that can't read them.
func TestNoTasksGolden(t *testing.T) {
	desk := deskAgent(true)
	off := chiefOf(nil, false)
	off.Off, off.CantStart = true, "config.yaml says chief: off, so attn starts no chief until you take it out"
	cant := chiefOf(nil, false)
	cant.CantStart = "Claude isn't logged in: run claude, then /login"
	for _, tt := range []struct {
		name  string
		chief model.Chief
		w, h  int
		setup func(*fakeAPI)
	}{
		{"chief_tasks_none_120x32", chiefOf(&desk, true), 120, 32, nil},
		{"chief_tasks_none_80x24", chiefOf(nil, false), 80, 24, nil},
		{"chief_tasks_off_80x24", off, 80, 24, nil},
		{"chief_tasks_cant_start_80x24", cant, 80, 24, nil},
		{"chief_tasks_older_80x24", chiefOf(&desk, true), 80, 24, func(api *fakeAPI) { api.noTasks = true }},
		{"chief_tasks_error_80x24", chiefOf(&desk, true), 80, 24, func(api *fakeAPI) { api.tasksErr = errors.New("database is locked") }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, api, _ := chiefModel(t, tt.chief, tt.w, tt.h)
			if tt.setup != nil {
				tt.setup(api)
			}
			m, cmd := m.openChief()
			golden(t, tt.name, settle(t, m, cmd))
		})
	}
}

// detailed serves what the chief told the agents of the fixture's tasks, and what
// runs under one.
func detailed(api *fakeAPI) {
	api.details = map[string]model.TaskDetail{
		"t-000000000011": {Brief: "Find why importing a **large file** holds on to its memory.\n\n- Start from the heap profile in `docs/leak.md`.\n- Don't change the file format.\n\nPut the fix up for review before you merge it.",
			Prompt: "attn's own words around it"},
		"t-000000000012": {
			Brief: "The import test fails about one run in five.\n\nFind out why, fix the cause rather than the test, and put it up for review.",
			Messages: []model.TaskMessage{
				{At: testNow.Add(-20 * time.Minute), Text: "The person says the old fixture can go."},
				{At: testNow.Add(-2 * time.Minute), Text: "Hold the merge until the release is cut.", Failed: "its terminal is waiting on an approval"},
			},
		},
	}
	api.work = map[string]model.Work{"a-000000000012": {Items: []model.WorkItem{
		{ID: "w1", Kind: model.WorkSubagent, Label: "review the change", Status: model.WorkRunning, StartedAt: testNow.Add(-6 * time.Minute)},
		{ID: "w2", Kind: model.WorkSubagent, Label: "run the soak test", Status: model.WorkRunning, StartedAt: testNow.Add(-3 * time.Minute)},
		{ID: "w3", Kind: model.WorkShell, Label: "go vet ./...", Status: model.WorkFinished, StartedAt: testNow.Add(-9 * time.Minute)},
	}}}
}

// taskOpen is the page of the fixture's task titled title at w×h, once it is read.
func taskOpen(t *testing.T, title string, w, h int) (Model, *fakeAPI) {
	t.Helper()
	m, api := tasksModel(t, tasksFixture(), w, h, detailed)
	m, cmd := pressCmd(t, onItem(t, m, title), "g")
	return settle(t, m, cmd), api
}

// A task's page is one column: what you asked, its state, what it needs from you,
// where it stands, what runs under it, and what the chief told its agent, over where
// it runs and on what. In zen what the chief said is cut to a few lines.
func TestTaskPageGolden(t *testing.T) {
	for _, tt := range []struct {
		name, title string
		w, h        int
		zen         bool
	}{
		{"task_running_120x40", "fix the flaky import test", 120, 40, false},
		{"task_running_80x24", "fix the flaky import test", 80, 24, false},
		{"task_needs_you_120x32", "find the importer's leak", 120, 32, false},
		{"task_needs_you_zen_80x24", "find the importer's leak", 80, 24, true},
		{"task_approval_80x24", "rotate the deploy keys", 80, 24, false},
		{"task_queued_80x24", "読み込みを速くする ⚡", 80, 24, false},
		{"task_failed_80x24", "upgrade the formatter", 80, 24, false},
		{"task_done_50x20", "upgrade the linter", 50, 20, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, _ := taskOpen(t, tt.title, tt.w, tt.h)
			if tt.zen {
				m.view = model.ViewZen
			}
			golden(t, tt.name, m)
		})
	}
}

// setTask changes the fixture's task titled title as served.
func setTask(t *testing.T, api *fakeAPI, title string, change func(*model.Task)) {
	t.Helper()
	api.mu.Lock()
	defer api.mu.Unlock()
	for i := range api.tasks.Requests {
		tasks := slices.Clone(api.tasks.Requests[i].Tasks)
		for j := range tasks {
			if tasks[j].Title == title {
				if a := tasks[j].Agent; a != nil {
					c := *a
					tasks[j].Agent = &c
				}
				change(&tasks[j])
				api.tasks.Requests[i].Tasks = tasks
				return
			}
		}
	}
	t.Fatalf("no task %q", title)
}

// cardOrder is the cards by their tasks' titles or keys, those for you in brackets.
func cardOrder(m Model) []string {
	cards := m.cards()
	out := make([]string, 0, len(cards))
	for i, c := range cards {
		m.chiefRow = i
		title := selectedItem(m)
		if c.group == forYou {
			title = "[" + title + "]"
		}
		out = append(out, title)
	}
	return out
}

// What waits for you comes first: what the chief asks, what an agent asks that only
// you can answer, and what is on hold. A task whose agent ended its turn is the
// chief's to look at, until ten minutes have passed, it leaves it alone, or it doesn't
// run. Then the work, what is under way before what is to come, and what has ended,
// the latest first. As that changes the card shown stays.
func TestCardsOrder(t *testing.T) {
	m, api := tasksModel(t, tasksFixture(), 120, 40)
	work := []string{"find the importer's leak", "fix the flaky import test", "audit the dependencies", "write the changelog", "読み込みを速くする ⚡", "bump protos in 4 repos",
		"dark mode for the docs", "upgrade the linter", "upgrade the test runner", "upgrade the formatter", "tidy the scripts"}
	if got, want := cardOrder(m), append([]string{"[rotate the deploy keys]", "[publish the docs]"}, work...); !slices.Equal(got, want) {
		t.Fatalf("the order %q, want %q", got, want)
	}
	if got := selectedItem(m); got != "rotate the deploy keys" {
		t.Errorf("the view opens on %q", got)
	}
	m = onItem(t, m, "audit the dependencies")
	api.chief = sayingChief(true)
	m = settle(t, m, m.fetchCmd())
	if got, want := cardOrder(m)[:5], []string{"[find the importer's leak]", "[line/8]", "[desk]", "[rotate the deploy keys]", "[publish the docs]"}; !slices.Equal(got, want) {
		t.Errorf("with the chief's lines: %q, want %q", got, want)
	}
	if got := selectedItem(m); got != "audit the dependencies" {
		t.Errorf("then on %q, want the one it was on", got)
	}

	for name, change := range map[string]func(*fakeAPI){
		"left alone": func(api *fakeAPI) {
			setTask(t, api, "find the importer's leak", func(task *model.Task) { task.Quiet = true })
		},
		"ten minutes on": func(api *fakeAPI) {
			setTask(t, api, "find the importer's leak", func(task *model.Task) { task.Agent.Since = testNow.Add(-10 * time.Minute) })
		},
		"no desk": func(api *fakeAPI) { api.chief = chiefOf(nil, false) },
	} {
		m, _ := tasksModel(t, tasksFixture(), 120, 40, change)
		if got := cardOrder(m); !slices.Contains(got, "[find the importer's leak]") {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// A number answers the line shown and r says something else, which the chief is told;
// the card stays on the task, saying what you answered, until its agent writes again.
// What didn't arrive stays in its box.
func TestAnswerTheChief(t *testing.T) {
	m, api := tasksModel(t, tasksFixture(), 120, 40, func(api *fakeAPI) { api.chief = sayingChief(false) })
	if got := statusWords(m); !strings.HasPrefix(got, "1-2 answer r your own words ⏎ open here") {
		t.Errorf("the status bar %q", got)
	}
	if words := ruleWords(m); strings.Contains(words, "1 board") || strings.Contains(words, "2 agents") || !strings.Contains(words, "3 hosts") {
		t.Errorf("the rule names the view keys that answer here: %q", words)
	}
	if on := switchBy(t, m, "3"); shownView(on) != viewHosts {
		t.Errorf("3, which answers nothing here: %s", shownView(on))
	}
	answered, cmd := pressCmd(t, m, "2")
	if again, second := pressCmd(t, answered, "1"); second != nil || again.deck.sending != 7 {
		t.Error("an answer on its way was followed by another")
	}
	answered = settle(t, answered, cmd)
	if !slices.Equal(api.lineAnswers, []string{"7 The next one"}) || !hasToast(answered, "“The next one” → the chief") {
		t.Fatalf("2: answers %q, toasts %q", api.lineAnswers, toastTexts(answered))
	}
	if screen := ansi.Strip(answered.render()); selectedItem(answered) != "find the importer's leak" || !strings.Contains(screen, "You answered “The next one”. The chief hears it next.") {
		t.Errorf("then on %q:\n%s", selectedItem(answered), screen)
	}
	setTask(t, api, "find the importer's leak", func(task *model.Task) { task.WroteAt = testNow.Add(time.Minute) })
	if answered = settle(t, answered, answered.fetchCmd()); strings.Contains(ansi.Strip(answered.render()), "You answered") {
		t.Error("its agent wrote since, and the card still says what you answered")
	}

	api.chief, api.lineAnswers = sayingChief(false), nil
	typed := press(t, m, "r", "q", "1", "?")
	if typed.deck.reply == nil || typed.deck.reply.box.value() != "q1?" || !typed.chiefOpen {
		t.Fatalf("r: %+v", typed.deck.reply)
	}
	if kept := press(t, typed, "esc"); kept.deck.reply != nil || !kept.chiefOpen {
		t.Error("esc left the view, or kept the line")
	}
	api.sayErr = &client.APIError{Status: http.StatusConflict, Problem: model.Problem{Detail: "the chief doesn't ask that any more"}}
	failed, cmd := pressCmd(t, typed, "enter")
	if failed = settle(t, failed, cmd); failed.deck.reply == nil || !hasToast(failed, "The chief didn't get your answer: "+cleanErr(api.sayErr)) {
		t.Errorf("refused: %+v, toasts %q", failed.deck.reply, toastTexts(failed))
	}
	api.sayErr = nil
	sent, cmd := pressCmd(t, failed, "enter")
	if sent = settle(t, sent, cmd); sent.deck.reply != nil || api.lineAnswers[len(api.lineAnswers)-1] != "7 q1?" {
		t.Errorf("enter: %+v, answers %q", sent.deck.reply, api.lineAnswers)
	}
}

// A question that takes another's place under you isn't answered by the key you meant
// for that, or for a view: the first says that the card changed.
func TestAnswersNothingUnread(t *testing.T) {
	m, api := tasksModel(t, tasksFixture(), 120, 40, func(api *fakeAPI) { api.chief = sayingChief(false) })
	again := sayingChief(false)
	again.Says[0].ID, again.Says[0].Text = 9, "Which branch should it go to?"
	api.chief = again
	m = settle(t, m, m.fetchCmd())
	first, cmd := pressCmd(t, m, "1")
	if cmd != nil || len(api.lineAnswers) != 0 || !hasToast(first, "the card here just changed: read it, then answer") || !first.chiefOpen {
		t.Fatalf("the first key: answers %q, toasts %q", api.lineAnswers, toastTexts(first))
	}
	second, cmd := pressCmd(t, first, "1")
	settle(t, second, cmd)
	if !slices.Equal(api.lineAnswers, []string{"9 This release"}) {
		t.Errorf("the second: answers %q", api.lineAnswers)
	}

	api.lineAnswers = nil
	on := onItem(t, first, "audit the dependencies")
	api.chief.Says = append(slices.Clone(api.chief.Says), model.ChiefSays{ID: 10, At: testNow, Task: "t-000000000023", Text: "Drop the old one?", Choices: []string{"Yes", "No"}})
	on = settle(t, on, on.fetchCmd())
	if next, cmd := pressCmd(t, on, "1"); cmd != nil || len(api.lineAnswers) != 0 || !hasToast(next, "the card here just changed: read it, then answer") {
		t.Errorf("one that came on the card shown: answers %q, toasts %q", api.lineAnswers, toastTexts(next))
	}
}

// A second press of the key that opened the view answers nothing, nor does one before
// the cards were read.
func TestAnswersNothingAsItOpens(t *testing.T) {
	chief := sayingChief(false)
	chief.Says[0].Choices = []string{"One", "Two", "Three", "Four"}
	m, api := tasksModel(t, tasksFixture(), 120, 40, func(api *fakeAPI) { api.chief = chief })
	m = press(t, m, "esc")
	m, read := pressCmd(t, m, "4")
	for _, step := range []func(){func() {}, func() { m = settle(t, m, read) }} {
		step()
		if next, cmd := pressCmd(t, m, "4"); cmd != nil || len(api.lineAnswers) != 0 || !next.onCards() {
			t.Fatalf("as it opened: answers %q, the cards show %v", api.lineAnswers, next.onCards())
		}
	}
	m, cmd := pressCmd(t, send(t, m, cardsReadMsg{}), "4")
	settle(t, m, cmd)
	if len(api.lineAnswers) != 1 || !strings.HasSuffix(api.lineAnswers[0], "Four") {
		t.Errorf("once it had: answers %q", api.lineAnswers)
	}
}

// A line that took the place of the one shown while its task's page was open, or while
// you typed an answer, is pointed out before a key answers it; and the wheel leaves
// what you type.
func TestAnswersNothingReplaced(t *testing.T) {
	for _, away := range []string{"g", "r"} {
		m, api := tasksModel(t, tasksFixture(), 120, 40, func(api *fakeAPI) { api.chief = sayingChief(false) })
		m = press(t, m, away)
		if m.wheelChief(keys.MoveDown); away == "r" && m.deck.reply == nil {
			t.Fatal("the wheel dropped the answer being typed")
		}
		again := sayingChief(false)
		again.Says[0].ID, again.Says[0].Text = 9, "Which branch should it go to?"
		api.chief = again
		m = press(t, settle(t, m, m.fetchCmd()), "esc")
		if next, cmd := pressCmd(t, m, "1"); cmd != nil || len(api.lineAnswers) != 0 || !hasToast(next, "the card here just changed: read it, then answer") {
			t.Errorf("after %s: answers %q, toasts %q", away, api.lineAnswers, toastTexts(next))
		}
	}
}

// Under the list: that a proposal was refused past a cap, and that they can't be read.
func TestCardsSayProposalsTrouble(t *testing.T) {
	m, _ := tasksModel(t, tasksFixture(), 120, 40)
	m.chief.Proposals = &model.ChiefProposals{Capped: &model.ProposalsCapped{At: testNow, Why: "40 in a turn"}}
	m.proposals.err = "database is locked"
	for _, want := range []string{"The chief was refused past a cap at ", "40 in a turn", "the chief's proposals can't be read: database is locked"} {
		if !strings.Contains(ansi.Strip(m.render()), want) {
			t.Errorf("the view doesn't say %q", want)
		}
	}
}

// Esc goes from the list to the first card for you, then to the board, and the view
// opens on that card; the count over the card says how many there are.
func TestCardsBack(t *testing.T) {
	m, _ := tasksModel(t, tasksFixture(), 120, 40)
	m = press(t, m, "G")
	if screen := ansi.Strip(m.render()); selectedItem(m) != "tidy the scripts" || !strings.Contains(screen, "◆ 2 for you  esc goes back") {
		t.Fatalf("G: on %q\n%s", selectedItem(m), screen)
	}
	if away := switchBy(t, m, "1", "4"); selectedItem(away) != "rotate the deploy keys" {
		t.Errorf("opened again on %q", selectedItem(away))
	}
	if m = press(t, m, "esc"); !m.chiefOpen || selectedItem(m) != "rotate the deploy keys" {
		t.Fatalf("esc: on %q, open %v", selectedItem(m), m.chiefOpen)
	}
	if m = press(t, m, "esc"); m.chiefOpen {
		t.Error("esc on a card for you stayed in the view")
	}
}

// g opens a task's page and Esc, or q, goes back to its card; the page is read again
// with the board, and closes with the view.
func TestTaskPageOpens(t *testing.T) {
	m, api := tasksModel(t, tasksFixture(), 80, 16, detailed)
	m = onItem(t, m, "audit the dependencies")
	m, cmd := pressCmd(t, m, "g")
	if m.chiefIn != chiefTask || cmd == nil {
		t.Fatalf("g: level %v", m.chiefIn)
	}
	if words := ruleWords(m); m.roomy() && !strings.HasPrefix(words, "chief › task audit the dependencies") {
		t.Errorf("the rule %q", words)
	}
	m = settle(t, m, cmd)
	setTask(t, api, "audit the dependencies", func(task *model.Task) { task.Stands = "three are out of date" })
	if m = settle(t, m, m.fetchCmd()); !strings.Contains(ansi.Strip(m.View().Content), "three are out of date") {
		t.Errorf("read again, the page:\n%s", ansi.Strip(m.View().Content))
	}
	for _, back := range []string{"esc", "q"} {
		if m := press(t, m, back); m.chiefIn != chiefCards || selectedItem(m) != "audit the dependencies" {
			t.Errorf("%s: level %v on %s", back, m.chiefIn, selectedItem(m))
		}
	}
	if m := switchBy(t, m, "4"); shownView(m) != viewChief || m.chiefIn != chiefCards {
		t.Errorf("4: %s, level %v", shownView(m), m.chiefIn)
	}
	if m := switchBy(t, m, "1", "4"); m.chiefIn != chiefCards {
		t.Errorf("1 then 4: level %v", m.chiefIn)
	}
}

// Enter goes to the task's agent as it does on the board, from its card and from its
// page; one that has ended opens in its own view, from which Esc comes back. A task with
// no agent to go to opens its page, on which Enter says why. g opens the page of any.
func TestEnterOnATask(t *testing.T) {
	m, _ := tasksModel(t, tasksFixture(), 120, 40)
	here := openerOf(m)
	leak := onItem(t, m, "find the importer's leak")
	if bar := statusRow(leak); !strings.Contains(bar, "⏎  open here") || !strings.Contains(bar, "g  its page →") {
		t.Errorf("the status bar %q", bar)
	}
	next, cmd := pressCmd(t, leak, "enter")
	if next.opening == nil || !strings.HasPrefix(next.opening.what, "Going to “find the importer's leak”") {
		t.Fatalf("Enter: opening %v", next.opening)
	}
	runAll(t, next, cmd)
	if len(here.handovers) != 1 {
		t.Errorf("Enter handed over %d times, opened %q", len(here.handovers), here.opened)
	}
	page, cmd := pressCmd(t, leak, "g")
	page = settle(t, page, cmd)
	if page.chiefIn != chiefTask || page.task.id != "t-000000000011" || page.opening != nil {
		t.Fatalf("g: level %v, the page of %q, opening %v", page.chiefIn, page.task.id, page.opening)
	}
	if same, cmd := pressCmd(t, page, "g"); cmd != nil || same.chiefIn != chiefTask || same.opening != nil {
		t.Errorf("g on its page: level %v, opening %v; want nothing", same.chiefIn, same.opening)
	}
	if page, _ = pressCmd(t, page, "enter"); page.opening == nil {
		t.Error("Enter on its page opened nothing")
	}

	ended := press(t, onItem(t, m, "dark mode for the docs"), "enter")
	if ended.open.id != "a-000000000018" || ended.open.tab != tabOverview {
		t.Errorf("Enter on one that ended: open %q", ended.open.id)
	}
	if back := press(t, ended, "esc"); back.open.id != "" || selectedItem(back) != "dark mode for the docs" {
		t.Errorf("Esc from it: open %q, on %s", back.open.id, selectedItem(back))
	}
	for title, why := range map[string]string{
		"bump protos in 4 repos": "has no agent yet", "publish the docs": "has no agent yet", "write the changelog": "has no agent yet",
		"upgrade the formatter": "never had an agent", "upgrade the test runner": "never had an agent",
	} {
		on := onItem(t, m, title)
		if bar := statusRow(on); !strings.Contains(bar, "⏎  its page →") || strings.Contains(bar, "g  its page") {
			t.Errorf("%s: the status bar %q", title, bar)
		}
		page, cmd := pressCmd(t, on, "enter")
		page = settle(t, page, cmd)
		if page.chiefIn != chiefTask || page.opening != nil || len(page.toasts) != 0 {
			t.Errorf("Enter on %s: level %v, opening %v, toasts %q; want its page", title, page.chiefIn, page.opening, toastTexts(page))
		}
		if bar := statusRow(page); strings.Contains(bar, "⏎") {
			t.Errorf("the page of %s: the status bar %q", title, bar)
		}
		if page = press(t, page, "enter"); page.opening != nil || !hasToast(page, "“"+title+"” "+why) {
			t.Errorf("Enter on the page of %s: opening %v, toasts %q", title, page.opening, toastTexts(page))
		}
	}
}

// X on a queued task asks, says what waits on it, and calls it off; what the daemon
// refuses it says; one that starts meanwhile is asked about no more.
func TestCallOffTask(t *testing.T) {
	m, api := tasksModel(t, tasksFixture(), 120, 40)
	setTask(t, api, "write the changelog", func(task *model.Task) {
		task.Phase, task.After, task.Waits = model.TaskQueued, "t-000000000014", "after bump protos in 4 repos"
	})
	m = settle(t, m, m.fetchCmd())
	bump := onItem(t, m, "bump protos in 4 repos")
	if bar := statusRow(bump); !strings.Contains(bar, "X  call off") || strings.Contains(bar, "g  ") {
		t.Errorf("the status bar %q", bar)
	}
	asked := press(t, bump, "X")
	screen := ansi.Strip(asked.View().Content)
	if asked.callingOff == nil || !strings.Contains(screen, "Call off “bump protos in 4 repos”?") || !strings.Contains(screen, "“write the changelog” comes after it") {
		t.Fatalf("X didn't ask:\n%s", screen)
	}
	golden(t, "task_call_off_120x40", asked)
	for _, k := range []string{"n", "q", "esc"} {
		if kept := press(t, asked, k); kept.callingOff != nil || kept.chiefIn != chiefCards || !kept.chiefOpen {
			t.Errorf("%s: asking %v", k, kept.callingOff)
		}
	}
	if len(api.calledOff) != 0 {
		t.Fatalf("called off %q before a yes", api.calledOff)
	}
	reads := api.taskReads
	done, cmd := pressCmd(t, asked, "y")
	done = settle(t, done, cmd)
	if !slices.Equal(api.calledOff, []string{"t-000000000014"}) || !hasToast(done, "“bump protos in 4 repos” → called off") || api.taskReads != reads+1 {
		t.Errorf("y: called off %q, toasts %q, %d reads", api.calledOff, toastTexts(done), api.taskReads-reads)
	}

	api.cancelErr = &client.APIError{Status: http.StatusConflict, Problem: model.Problem{Detail: "its agent is starting"}}
	refused, cmd := pressCmd(t, asked, "enter")
	if refused = settle(t, refused, cmd); !hasToast(refused, "Couldn't call off “bump protos in 4 repos”: "+cleanErr(api.cancelErr)) {
		t.Errorf("refused: toasts %q", toastTexts(refused))
	}

	setTask(t, api, "bump protos in 4 repos", func(task *model.Task) { task.Phase = model.TaskStarting })
	if gone := settle(t, asked, asked.fetchCmd()); gone.callingOff != nil || !hasToast(gone, "“bump protos in 4 repos” is no longer queued: it is starting") {
		t.Errorf("it started meanwhile: asking %v, toasts %q", gone.callingOff, toastTexts(gone))
	}
}

// A task whose Claude waits at something before it lists itself says so after a
// minute, and Enter opens its run.
func TestTaskUnseen(t *testing.T) {
	m, api := tasksModel(t, tasksFixture(), 200, 50)
	const run = "r-0123456789ab"
	setTask(t, api, "write the changelog", func(task *model.Task) { task.RunID, task.StartedAt = run, m.now.Add(-10*time.Minute) })
	on := onItem(t, settle(t, m, m.fetchCmd()), "write the changelog")
	if screen := ansi.Strip(on.render()); !strings.Contains(screen, "Claude waits at something before it opens, a sign-in say: attn attach r-") {
		t.Errorf("its line doesn't say why:\n%s", screen)
	}
	if bar := statusRow(on); !strings.Contains(bar, "g  its page →") || strings.Contains(bar, "⏎  its page") {
		t.Errorf("the status bar %q", bar)
	}
	if next, cmd := pressCmd(t, on, "enter"); next.opening == nil || cmd == nil || next.chiefIn != chiefCards {
		t.Error("Enter didn't open its run")
	}
	if next := press(t, on, "X"); !hasToast(next, "“write the changelog” hasn't opened yet: ⏎ opens it, to end it there") {
		t.Errorf("X: toasts %q", toastTexts(next))
	}
}

// X on a task with an agent drops the agent as X on the board does, asking first; one
// starting, and one that ended, have nothing to drop.
func TestDropTask(t *testing.T) {
	m, api := tasksModel(t, tasksFixture(), 120, 40)
	audit := onItem(t, m, "audit the dependencies")
	if bar := statusRow(audit); !strings.Contains(bar, "X  drop") {
		t.Errorf("the status bar %q", bar)
	}
	asked := press(t, audit, "X")
	if asked.form == nil || asked.form.action.Name != model.ActionDrop || asked.form.agent.ID != "a-000000000023" {
		t.Fatalf("X: the form %+v", asked.form)
	}
	api.result = model.ActionResult{Agent: archivedAs(asked.form.agent, model.ActionDrop), Change: 9}
	dropped, cmd := pressCmd(t, asked, "y")
	dropped = settle(t, dropped, cmd)
	if len(api.acts) != 1 || api.acts[0].id != "a-000000000023" || api.acts[0].action != model.ActionDrop {
		t.Errorf("y: acts %+v", api.acts)
	}
	if !dropped.chiefOpen {
		t.Error("dropping it left the chief's view")
	}
	if starting := press(t, onItem(t, m, "write the changelog"), "X"); starting.callingOff != nil || starting.form != nil || len(starting.toasts) != 1 {
		t.Errorf("X on one starting: %q", toastTexts(starting))
	}
	for _, title := range []string{"dark mode for the docs"} {
		on := onItem(t, m, title)
		if next := press(t, on, "X"); next.callingOff != nil || next.form != nil || strings.Contains(statusRow(on), "X  ") {
			t.Errorf("X on %q: asking %v, form %v, the status bar %q", title, next.callingOff, next.form, statusRow(on))
		}
	}
}

// The status bar names the keys that work on the line selected, at each level.
func TestTasksKeys(t *testing.T) {
	m, _ := tasksModel(t, tasksFixture(), 200, 50, detailed)
	const opens = "~ open the desk d desk details → esc "
	const moves = " j/k ↓/↑ ? keys z show less"
	yours, desk := opens+"board ←"+moves, opens+"for you ←"+moves
	for _, tt := range []struct{ on, want string }{
		{"rotate the deploy keys", "⏎ open here g its page → X drop " + yours},
		{"bump protos in 4 repos", "⏎ its page → X call off " + desk},
		{"write the changelog", "⏎ its page → " + desk},
		{"dark mode for the docs", "⏎ its agent → g its page → " + desk},
	} {
		if got := statusWords(onItem(t, m, tt.on)); got != tt.want {
			t.Errorf("on %q: %q, want %q", tt.on, got, tt.want)
		}
	}
	page, cmd := pressCmd(t, onItem(t, m, "find the importer's leak"), "g")
	page = settle(t, page, cmd)
	if got := statusWords(page); got != "⏎ open here X drop esc chief ← z show less" {
		t.Errorf("a task's page: %q", got)
	}
	if after, cmd := pressCmd(t, page, "n"); cmd != nil || after.opening != nil || after.chiefIn != chiefTask {
		t.Errorf("n on a task's page: opening %v, level %v; want nothing", after.opening, after.chiefIn)
	}
	if got := statusWords(press(t, m, "d")); got != "n new desk ~ open the desk esc chief ← ? keys z show less" {
		t.Errorf("the desk's page: %q", got)
	}
}

// The tasks are read with the board while the chief's view shows, and while an agent
// of the chief's does; the board alone reads none. A daemon that serves none shows
// the view without them; one that fails keeps those last read, saying so.
func TestTasksRead(t *testing.T) {
	desk := deskAgent(true)
	m, api, _ := chiefModel(t, chiefOf(&desk, true), 120, 32)
	api.tasks = tasksFixture()
	m = settle(t, m, m.fetchCmd())
	if api.taskReads != 0 || m.tasks.have {
		t.Fatalf("the board read the tasks %d times", api.taskReads)
	}
	m, cmd := pressCmd(t, m, "4")
	m = settle(t, m, cmd)
	if api.taskReads != 1 || len(m.tasks.list) != 6 {
		t.Fatalf("opening the view: %d reads, %d requests", api.taskReads, len(m.tasks.list))
	}
	api.tasksErr = errors.New("database is locked")
	m = settle(t, m, m.fetchCmd())
	if len(m.tasks.list) != 6 || !strings.Contains(ansi.Strip(m.View().Content), "couldn't read the tasks just now: database is locked") {
		t.Errorf("a read that failed:\n%s", ansi.Strip(m.View().Content))
	}
	api.tasksErr, api.noTasks = nil, true
	if m = settle(t, m, m.fetchCmd()); len(m.tasks.list) != 0 || !m.tasks.older || m.tasks.err != "" {
		t.Errorf("an older daemon: %+v", m.tasks)
	}
	api.noTasks = false
	if m = settle(t, m, m.fetchCmd()); len(m.tasks.list) != 6 || m.tasks.older {
		t.Errorf("a newer one: %d requests, older %v", len(m.tasks.list), m.tasks.older)
	}
	m = switchBy(t, m, "1")
	reads := api.taskReads
	if m = settle(t, m, m.fetchCmd()); api.taskReads != reads {
		t.Errorf("back on the board: %d more reads", api.taskReads-reads)
	}
}

// d opens the desk's page, on which the earlier desks are selected and the page
// scrolls to its end on a short screen; Esc goes back to the cards.
func TestDeskPage(t *testing.T) {
	desk := deskAgent(true)
	c := chiefOf(&desk, true)
	for i := range 6 {
		c.Desks = append(c.Desks, model.ChiefDeskPast{Agent: fmt.Sprintf("a-0000000000d%d", i), BeganAt: testNow.Add(-time.Duration(i+1) * 24 * time.Hour), Resumable: true})
	}
	for _, size := range [][2]int{{120, 40}, {80, 24}, {60, 14}, {40, 10}} {
		t.Run(sizeName(size), func(t *testing.T) {
			m, api, _ := chiefModel(t, c, size[0], size[1])
			m, _ = m.openChief()
			m = deskOpen(t, m)
			if m.chiefIn != chiefDesk || !strings.Contains(ansi.Strip(m.View().Content), "the desk") {
				t.Fatalf("d:\n%s", ansi.Strip(m.View().Content))
			}
			// seen has the desks that showed while selected; ended, that the page's
			// last line did.
			seen, ended := map[int]bool{}, false
			look := func() {
				screen := ansi.Strip(m.View().Content)
				page := m.deskLines()
				shows := func(line string) bool {
					return strings.Contains(screen, strings.TrimSpace(strings.TrimPrefix(ansi.Strip(line), "▌")))
				}
				if shows(page.lines[page.rows[m.desk.row]]) {
					seen[m.desk.row] = true
				}
				ended = ended || shows(page.lines[len(page.lines)-1])
			}
			look()
			for range 60 {
				m = press(t, m, "j")
				look()
			}
			if len(seen) != 6 || !ended {
				t.Errorf("down the page: desks %v selected in view, its end shown %v", seen, ended)
			}
			seen = map[int]bool{}
			look()
			for range 60 {
				m = press(t, m, "k")
				look()
			}
			if m.desk != (deskPage{}) || len(seen) != 6 {
				t.Errorf("back up: at %+v, desks %v selected in view", m.desk, seen)
			}
			if m = press(t, m, "G"); m.desk.row != 5 {
				t.Errorf("G: %+v", m.desk)
			}
			newer := c
			newer.Desks = slices.Insert(slices.Clone(c.Desks), 0, model.ChiefDeskPast{Agent: "a-0000000000d9", BeganAt: testNow, Resumable: true})
			api.chief = newer
			if m = settle(t, m, m.fetchCmd()); m.desk.row != 6 {
				t.Errorf("as a desk joined them: %+v, want the one it was on", m.desk)
			}
			if m = press(t, m, "home"); m.desk != (deskPage{}) {
				t.Errorf("home: %+v", m.desk)
			}
			if m = press(t, m, "esc"); m.chiefIn != chiefCards || !m.chiefOpen {
				t.Errorf("Esc: level %v", m.chiefIn)
			}
		})
	}
}

// With mouse: on, a click selects a row of the list, and on the one selected opens its
// task's page, as one on the board opens an agent's view; so it does on the earlier
// desks; the wheel moves.
func TestTasksMouse(t *testing.T) {
	m, api := tasksModel(t, tasksFixture(), 120, 40, detailed)
	withProposals(api, proposalsFor(m.board.Columns[0].Rows[1]))
	api.chief.Desks = []model.ChiefDeskPast{{Agent: "a-0000000000d1", BeganAt: testNow.Add(-24 * time.Hour), Resumable: true},
		{Agent: "a-0000000000d2", BeganAt: testNow.Add(-48 * time.Hour), Resumable: true}}
	m = withMouse(settle(t, m, m.fetchCmd()), model.MouseOn)
	m = click(t, m, "fix the flaky import test")
	if got := selectedItem(m); got != "fix the flaky import test" || m.chiefIn != chiefCards {
		t.Fatalf("a click: on %s, level %v", got, m.chiefIn)
	}
	if page := click(t, m, "● running    fix the flaky import test"); page.chiefIn != chiefTask {
		t.Errorf("a click on it: level %v", page.chiefIn)
	}
	wheel := func(m Model, b tea.MouseButton) Model { return send(t, m, tea.MouseWheelMsg{X: 10, Y: 20, Button: b}) }
	if down := wheel(m, tea.MouseWheelDown); selectedItem(down) != "audit the dependencies" || selectedItem(wheel(down, tea.MouseWheelUp)) != "fix the flaky import test" {
		t.Errorf("the wheel: on %s", selectedItem(down))
	}
	desk := click(t, press(t, m, "d"), "Sep 30")
	if desk.desk.row != 1 || desk.resuming != nil {
		t.Errorf("a click on an earlier desk: %+v", desk.desk)
	}
	if desk = click(t, desk, "Sep 30"); desk.resuming == nil {
		t.Error("a click on it asked nothing")
	}

	page, _ := taskOpen(t, "fix the flaky import test", 80, 24)
	page = withMouse(page, model.MouseOn)
	if down := wheel(page, tea.MouseWheelDown); down.task.scroll != wheelLines || wheel(down, tea.MouseWheelUp).task.scroll != 0 {
		t.Errorf("the wheel on a task's page: from line %d", down.task.scroll)
	}
	if clicked := click(t, page, "in review, round 2"); clicked.chiefIn != chiefTask {
		t.Errorf("a click on a task's page: level %v", clicked.chiefIn)
	}
}

// Paging the chief's view shows every card on the way down and back, however short the
// window.
func TestCardsPagesShowAll(t *testing.T) {
	for _, h := range []int{10, 14, 18, 24, 32, 50} {
		m, _ := tasksModel(t, tasksFixture(), 100, h, detailed, func(api *fakeAPI) { api.chief = sayingChief(true) })
		for _, key := range []string{"ctrl+f", "ctrl+b"} {
			seen := map[int]bool{}
			m = press(t, m, map[string]string{"ctrl+f": "home", "ctrl+b": "G"}[key])
			for range m.chiefRows() + 1 {
				seen[m.chiefRow] = true
				_, hits := m.cardsLines(m.bodySize())
				for _, hit := range hits {
					if hit.row >= 0 {
						seen[hit.row] = true
					}
				}
				m = press(t, m, key)
			}
			if want := map[string]int{"ctrl+f": m.chiefRows() - 1}[key]; len(seen) != m.chiefRows() || m.chiefRow != want {
				t.Errorf("%d rows, %s: %d of %d cards seen, on %d at its end", h, key, len(seen), m.chiefRows(), m.chiefRow)
			}
		}
	}
}

// Every line of the chief's view is as wide as the screen, at every level and size,
// with proposals or none, and the answers offered show.
func TestTasksFitEverySize(t *testing.T) {
	for _, zen := range []bool{false, true} {
		for w := 40; w <= 134; w += 3 {
			for _, h := range []int{10, 12, 16, 23, 24, 32} {
				m, api := tasksModel(t, tasksFixture(), w, h, detailed)
				if w%2 == 0 {
					api.chief = sayingChief(true)
					m = settle(t, m, m.fetchCmd())
				}
				if zen {
					m.view = model.ViewZen
					withProposals(api, proposalsFor(m.board.Columns[0].Rows[1]))
					m = settle(t, m, m.fetchCmd())
				}
				frames := map[string]Model{"the desk's page": press(t, m, "d")}
				for i, c := range m.cards() {
					m.chiefRow = i
					frames[fmt.Sprintf("on %d", i)] = m
					body := ansi.Strip(m.chiefBody(m.bodySize()))
					if c.line != nil {
						for _, choice := range c.line.Choices {
							if !strings.Contains(body, choice) {
								t.Errorf("%dx%d zen %v: the answer %q doesn't show:\n%s", w, h, zen, choice, body)
							}
						}
						frames[fmt.Sprintf("answering %d", i)] = press(t, m, "r", "o", "k")
					}
					if c.task != nil {
						page, cmd := pressCmd(t, m, "g")
						frames[fmt.Sprintf("the page of %d", i)] = settle(t, page, cmd)
					}
				}
				for name, f := range frames {
					lines := strings.Split(f.View().Content, "\n")
					if len(lines) != h {
						t.Errorf("%dx%d zen %v, %s: %d lines", w, h, zen, name, len(lines))
					}
					for i, l := range lines {
						// The line under the location bar is empty on every page.
						if lw := lipgloss.Width(l); lw != w && l != "" {
							t.Errorf("%dx%d zen %v, %s: line %d is %d cells: %q", w, h, zen, name, i, lw, ansi.Strip(l))
						}
					}
				}
			}
		}
	}
}

// How many sub-agents run is read from the card's own words, and of an agent at work
// alone; the rest of its words stay.
func TestSubagentsOf(t *testing.T) {
	for _, tt := range []struct {
		detail, busy string
		ended        bool
		n            int
		rest         string
	}{
		{detail: "2 subagents · 1 workflow", n: 2, rest: "1 workflow"},
		{detail: "1 subagent", n: 1},
		{detail: "turn done · 3 subagents running", n: 3, rest: "turn done"},
		{detail: "turn done", busy: "has 1 subagent · 1 shell command running", n: 1, rest: "turn done"},
		{detail: "Bash: go test", busy: "is working", rest: "Bash: go test"},
		{detail: "Bash: echo 2 subagents", rest: "Bash: echo 2 subagents"},
		{detail: "2 subagents", ended: true, rest: "2 subagents"},
	} {
		a := model.Agent{Detail: tt.detail, Busy: tt.busy, Activity: model.ActivityRunning}
		if tt.ended {
			a.Activity = model.ActivityEnded
		}
		if n, rest := subagentsOf(a); n != tt.n || rest != tt.rest {
			t.Errorf("%q, %q: %d and %q, want %d and %q", tt.detail, tt.busy, n, rest, tt.n, tt.rest)
		}
	}
}

// Control characters in what the daemon says of a task never reach the screen; what
// the chief said keeps its lines.
func TestTasksCleaned(t *testing.T) {
	const bad = "one\x1b[31m two\u202e\nthree"
	at := started(taskAgent("11", bad, model.StateNeedsYou, model.BecauseTurnDone, bad, time.Minute))
	at.DoneWhen, at.Stands, at.NextStep, at.Needs, at.Folder, at.Model = bad, bad, bad, bad, bad, bad
	queued := model.Task{ID: "t-2", Title: bad, Phase: model.TaskQueued, Waits: bad, CreatedAt: testNow}
	failed := endedTask("13", bad, model.TaskFailed, time.Hour)
	failed.Why, failed.Outcome = bad, bad
	tasks := model.Tasks{Requests: []model.TaskRequest{{ID: "q-1", Text: bad, At: testNow, Tasks: []model.Task{at, queued, failed}}}}
	m, _ := tasksModel(t, tasks, 120, 40, func(api *fakeAPI) {
		api.details = map[string]model.TaskDetail{at.ID: {Brief: bad, Messages: []model.TaskMessage{{At: testNow, Text: bad, Failed: bad}}}}
	})
	for i := range m.cards() {
		m.chiefRow = i
		page, cmd := pressCmd(t, m, "g")
		page = settle(t, page, cmd)
		for _, f := range []Model{m, page} {
			if screen := f.View().Content; strings.Contains(screen, "\x1b[31m") || strings.ContainsRune(screen, '\u202e') {
				t.Errorf("row %d: a control character reached the screen:\n%q", i, screen)
			}
		}
	}
	if d := cleanTaskDetail(model.TaskDetail{Brief: bad}); !strings.Contains(d.Brief, "\nthree") {
		t.Errorf("the brief lost its lines: %q", d.Brief)
	}
}

// ofChief is f with its first agents marked as the chief's: those of the first
// column, and the last of the second.
func ofChief(f fixture) fixture {
	for i := range f.Board.Columns[0].Rows {
		f.Board.Columns[0].Rows[i].Task = fmt.Sprintf("t-0000000000%02d", i)
	}
	return f
}

// ◇ follows the title of the agents the chief started, on every kind of card and in
// the tables, the title cut to keep it; the others' titles are as they were.
func TestChiefsMark(t *testing.T) {
	for _, tt := range []struct {
		name string
		w, h int
		view model.View
		open string
	}{
		{"chiefs_mark_120x32", 120, 32, model.ViewFull, ""},
		{"chiefs_mark_zen_120x32", 120, 32, model.ViewZen, ""},
		{"chiefs_mark_lines_120x14", 120, 14, model.ViewFull, ""},
		{"chiefs_mark_agents_100x24", 100, 24, model.ViewFull, "2"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, api := apiModel(t, ofChief(cardFixture(t)), tt.w, tt.h)
			api.view, m.view = tt.view, tt.view
			if tt.open != "" {
				m = switchBy(t, m, tt.open)
			}
			golden(t, tt.name, m)
		})
	}
	m := boardModel(t, cardFixture(t), 120, 32)
	st := m.pal.styles().text
	for _, title := range []string{"fix token refresh race", "読み込みを速くする ⚡", "x"} {
		a := model.Agent{Title: title, Display: model.DisplayFor(model.StateRunning, "")}
		if got := m.titleText(a, st, 4); ansi.Strip(got) != title {
			t.Errorf("not the chief's: %q", ansi.Strip(got))
		}
		a.Task = "t-1"
		for w := 3; w < 30; w++ {
			if got := ansi.Strip(m.titleText(a, st, w)); lipgloss.Width(got) > w || !strings.HasSuffix(got, " ◇") {
				t.Errorf("%q in %d: %q", title, w, got)
			}
		}
		for w := 20; w <= 60; w++ {
			for _, lines := range []int{1, zenCardLines, 3} {
				for _, l := range m.cardBody(a, w, lines, true) {
					if lw := lipgloss.Width(l); lw != w {
						t.Errorf("%q, a card of %d lines, %d wide: %d cells", title, lines, w, lw)
					}
				}
				if first := ansi.Strip(m.cardBody(a, w, lines, true)[0]); !strings.Contains(first, "◇") {
					t.Errorf("%q, a card of %d lines, %d wide, lost its mark: %q", title, lines, w, first)
				}
			}
		}
	}
}

// The Overview of an agent the chief started says what you asked for, read as it
// opens, and that the first message was the chief's.
func TestOverviewSaysTheRequest(t *testing.T) {
	f := cardFixture(t)
	f.Board.Columns[0].Rows[1].Task = "t-000000000011"
	m, api := apiModel(t, f, 120, 32)
	api.tasks = tasksFixture()
	m, cmd := pressCmd(t, press(t, m, "j"), "d")
	m = settle(t, m, cmd)
	if screen := ansi.Strip(m.View().Content); api.taskReads != 1 || !strings.Contains(screen, "you asked  “fix the flaky import test and look into the memory leak”") {
		t.Errorf("%d reads; the Overview:\n%s", api.taskReads, screen)
	}
	golden(t, "agent_chiefs_120x32", m)

	said := finishedFacts()
	said.First = said.Prompt
	m, _ = finishedModel(t, 120, 32, said)
	if s := stripped(m); !strings.Contains(s, "  you      ▌ run everything") {
		t.Errorf("your first message isn't yours:\n%s", s)
	}
	m.open.detail.Agent.Task = "t-000000000011"
	if s := stripped(m); !strings.Contains(s, "  the chief▌ run everything") {
		t.Errorf("its first message isn't the chief's:\n%s", s)
	}
	m.open.facts.First = finishedFacts().First
	if s := stripped(m); !strings.Contains(s, "  you      ▌ run everything") {
		t.Errorf("a later message isn't yours:\n%s", s)
	}
}

// The palette has the task's agent to act on in the chief's view, calls off a queued
// one, and opens the desk's page; an agent the selection left is acted on no more.
func TestTasksPalette(t *testing.T) {
	m, api := tasksModel(t, tasksFixture(), 120, 40, detailed)
	leak := press(t, onItem(t, m, "find the importer's leak"), ":")
	if a, on := leak.paletteActsOn(); !on || a.ID != "a-000000000011" {
		t.Errorf("the palette acts on %q, %v", a.ID, on)
	}
	setTask(t, api, "find the importer's leak", func(task *model.Task) { task.Agent = nil })
	if leak = settle(t, leak, leak.fetchCmd()); !strings.Contains(ansi.Strip(leak.View().Content), "it left the chief's tasks") {
		t.Errorf("once its agent is gone:\n%s", ansi.Strip(leak.View().Content))
	}
	bump := typePalette(t, press(t, onItem(t, m, "bump protos in 4 repos"), ":"), "call off")
	if got := paletteList(bump); len(got) == 0 || got[0] != "action Call off “bump protos in 4 repos” X" {
		t.Fatalf("the palette for call off: %q", got)
	}
	if bump = press(t, bump, "enter"); bump.callingOff == nil {
		t.Error("its row asked nothing")
	}
	page := typePalette(t, press(t, onItem(t, m, "find the importer's leak"), ":"), "task's page")
	if got := paletteList(page); len(got) == 0 || got[0] != "action The task's page g" {
		t.Fatalf("the palette for the task's page: %q", got)
	}
	if page = press(t, page, "enter"); page.chiefIn != chiefTask || page.task.id != "t-000000000011" {
		t.Errorf("its row: level %v, the page of %q", page.chiefIn, page.task.id)
	}
	desk := press(t, typePalette(t, press(t, m, ":"), "earlier desks"), "enter")
	if desk.chiefIn != chiefDesk {
		t.Errorf("the desk's row: level %v", desk.chiefIn)
	}
	if rows := paletteList(press(t, desk, ":")); !slices.Contains(rows, "view Chief 4") {
		t.Errorf("the palette on the desk's page has no way to the chief's view: %q", rows)
	}
}
