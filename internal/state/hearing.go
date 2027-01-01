package state

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/textutil"
)

// What the chief hears of its agents. attn tells its desk by typing a line at
// its prompt (a wake), made of ids, the chief's own titles and the words below,
// never of what an agent wrote. What there is to tell is read off each task as
// it is now, against what the desk was last told of it (store.Task's Told): so
// news its agent has moved on from is never told, a daemon started again
// repeats and loses nothing, and however long the desk can't be told, a task
// has one piece of news at most. A wake is typed as a reply is, and is told once
// the desk took it.

const (
	// NewsGathers is how long news waits for more to go with it.
	NewsGathers = 30 * time.Second
	// WakesApart is how long the desk is left between two wakes.
	WakesApart = time.Minute
	// wakesAgainAtMost bounds the wait after wakes that failed, or a desk that
	// didn't start, which doubles from WakesApart.
	wakesAgainAtMost = time.Hour
	// longTurn is how long one turn goes on before the desk is told, and told
	// again each time it has gone on for as long.
	longTurn = time.Hour
	// quietAfter is how long after the desk was told that an agent stopped it is
	// told that nothing came of it, and quietDoubles how many times each wait
	// after that is twice the one before.
	quietAfter, quietDoubles = 2 * time.Hour, 10
	// newsInWake is how many tasks a wake names; it counts the rest.
	newsInWake = 8
	// newsTitleRunes is how much of a task's title a wake gives.
	newsTitleRunes = 60
	// wakePrefix begins every wake.
	wakePrefix = model.WakePrefix
	// wakeKeyPrefix begins the idempotency key of a wake (a reply of attn's
	// own), and messageKeyPrefix that of the chief's message to an agent.
	wakeKeyPrefix, messageKeyPrefix = "wake:", "message:"
	// saysADay is how many lines the chief may have for you in a day.
	saysADay = 30
	// messagesAlone is how many messages the chief may send one task's agent
	// with no prompt of yours to its desk or that agent since: the two could
	// answer each other for ever.
	messagesAlone = 10
	// looksAgain is how soon a desk that can't be typed into is looked at
	// again, and looksLess how soon once it couldn't be for waitsLong.
	looksAgain, looksLess, waitsLong = 5 * time.Second, 30 * time.Second, 3 * time.Minute
)

// WaitsSent is what news waits for while something may be typed at the desk's
// prompt.
const WaitsSent = "you to send what may be typed at the desk's prompt"

// ErrSaysToday refuses a line of the chief's for you past the day's.
var ErrSaysToday = errors.New("past the day's lines")

// What a task is kept as told, besides how it ended (model.TaskEnd).
const (
	toldTurn     = "turn"
	toldError    = "error"
	toldApproval = "approval"
	toldQuestion = "question"
	toldDialog   = "dialog"
	toldExited   = "exited"
	toldLong     = "long"
	toldHeld     = "held"
	toldUnseen   = "unseen"
	toldBack     = "back"
)

// toldReview is the kind of news that is about no task: a week of what you typed in
// all your sessions is there to go through.
const toldReview = "review"

// quietMark parts a kind from how many times the desk was told since that nothing
// came of it: turn+2.
const quietMark = "+"

// toldOf is the kind that told keeps, and how many times the desk was told since
// that nothing came of it.
func toldOf(told string) (kind string, quiet int) {
	kind, times, _ := strings.Cut(told, quietMark)
	quiet, _ = strconv.Atoi(times)
	return kind, quiet
}

// stopped reports whether kind says that an agent stopped with nothing asked of
// the person: what comes next is the chief's to do.
func stopped(kind string) bool {
	return kind == toldTurn || kind == toldError || kind == toldExited
}

// hearing is what the state keeps of what the chief hears and says.
type hearing struct {
	// ended are the tasks that ended with nothing told of it to the desk.
	ended map[string]store.Task
	// wakes are the wakes not over, by operation id.
	wakes map[string]store.Wake
	// since is when the news that waits was first seen, zero for none; last
	// when the last wake was typed; and again until when attn leaves the desk
	// after failed wakes.
	since, last, again time.Time
	failed             int
	// starts counts attn's own starts of the desk since it took a wake;
	// startAgain is until when attn doesn't start it again, and unstarted why
	// the last didn't start it.
	starts     int
	startAgain time.Time
	unstarted  string
	// waits is why a wake can't be typed now, as the caller found it.
	waits newsWait
	// read is until when each run's prompts were looked at for yours, by run
	// key, and yours when the desk last took one of yours.
	read  map[string]time.Time
	yours time.Time
	// run is the desk's run, by key, that took a prompt at prompted, the newest
	// attn heard of; attached is whether a terminal showed the desk, unread
	// whether it had something for you when it last ran, and began says that attn
	// started it to tell it something.
	run              string
	prompted         time.Time
	attached, unread bool
	began            bool
	// says are the lines the chief has for you, the oldest first, those you
	// answered that the desk wasn't told of among them; lastSay is the id of the
	// newest of all.
	says    []store.ChiefSay
	lastSay int64
	// reviewed is when the chief last went through what you typed in all your
	// sessions, or was told to, zero for never; and review says that it is to be
	// told so now.
	reviewed time.Time
	review   bool
}

// newsWait is why a wake can't be typed, in words that follow "waits for", since
// when, and when to look again.
type newsWait struct {
	why          string
	since, again time.Time
}

// taskEnding is the chief's own end of a task: what came of it. A nil one is
// anybody else's.
type taskEnding struct{ outcome, checked, unchecked string }

// says reports whether t has what e says of it already.
func (e *taskEnding) says(t store.Task) bool {
	return t.Outcome == e.outcome && t.Checked == e.checked && t.Unchecked == e.unchecked
}

// on is t, just ended, with what e says of it, which the chief needn't be told.
func (e *taskEnding) on(t store.Task, now time.Time) store.Task {
	if e != nil && t.Phase == model.TaskEnded {
		t.Outcome, t.Checked, t.Unchecked = e.outcome, e.checked, e.unchecked
		t.Told, t.ToldAt = string(t.Ended), now
	}
	return t
}

// loadHeard takes up what the chief hadn't been told as a daemon before this
// one stopped, its wakes under way, and the lines it has for you. Callers own s.
func (s *State) loadHeard(ctx context.Context) error {
	ended, err := s.store.UntoldTasks(ctx)
	if err != nil {
		return err
	}
	for _, t := range ended {
		s.hears.ended[t.ID] = t
	}
	wakes, err := s.store.OpenWakes(ctx)
	if err != nil {
		return err
	}
	for _, w := range wakes {
		s.hears.wakes[w.ID] = w
		s.hears.last = w.At
	}
	switch p, err := s.store.DeskPrompt(ctx); {
	case err == nil:
		s.hears.run, s.hears.prompted, s.hears.yours = p.Run, p.At, p.Yours
	case !isNotFound(err):
		return err
	}
	if s.hears.says, err = s.store.OpenSays(ctx); err != nil {
		return err
	}
	if s.hears.lastSay, err = s.store.LastSay(ctx); err != nil {
		return err
	}
	s.hears.reviewed, err = s.store.ReviewedAt(ctx)
	return err
}

// writeHeard writes b's wakes, messages and lines, and the desk's last prompt.
func (b *batch) writeHeard(tx store.Tx) error {
	for _, w := range b.wakes {
		if err := tx.PutWake(w); err != nil {
			return err
		}
	}
	if b.prompted != nil {
		if err := tx.PutDeskPrompt(*b.prompted); err != nil {
			return err
		}
	}
	if b.reviewed != nil {
		if err := tx.PutReviewed(*b.reviewed); err != nil {
			return err
		}
	}
	for _, m := range b.messages {
		if err := tx.PutTaskMessage(m); err != nil {
			return err
		}
	}
	for _, id := range sortedKeys(b.unsent) {
		if err := tx.FailTaskMessage(id, b.unsent[id]); err != nil {
			return err
		}
	}
	for _, c := range b.says {
		if err := tx.PutChiefSay(c); err != nil {
			return err
		}
	}
	return nil
}

// keepHeard takes in what b wrote of what the chief hears and says. Callers
// hold mu.
func (s *State) keepHeard(b *batch) {
	for _, t := range b.tasks {
		if t.Phase == model.TaskEnded && t.Told != string(t.Ended) && !t.Quiet {
			t.Brief, t.Prompt = "", ""
			s.hears.ended[t.ID] = t
		} else {
			delete(s.hears.ended, t.ID)
		}
	}
	for _, w := range b.wakes {
		if w.OverAt.IsZero() {
			s.hears.wakes[w.ID] = w
		} else {
			delete(s.hears.wakes, w.ID)
		}
	}
	if b.reviewed != nil {
		s.hears.reviewed, s.hears.review = *b.reviewed, false
	}
	for _, c := range b.says {
		s.hears.says = slices.DeleteFunc(slices.Clone(s.hears.says), func(was store.ChiefSay) bool { return was.ID == c.ID })
		if c.SeenAt.IsZero() || !c.AnsweredAt.IsZero() && c.HeardAt.IsZero() {
			s.hears.says = append(s.hears.says, c)
		}
		s.hears.lastSay = max(s.hears.lastSay, c.ID)
	}
	slices.SortFunc(s.hears.says, func(a, b store.ChiefSay) int { return cmp.Compare(a.ID, b.ID) })
}

// closeSays adds to b that the open lines the chief has for you that over takes are
// over. Callers hold mu.
func (s *State) closeSays(b *batch, now time.Time, over func(store.ChiefSay) bool) {
	for _, c := range s.hears.says {
		if c.SeenAt.IsZero() && over(c) {
			c.SeenAt = now
			b.says = append(b.says, c)
		}
	}
}

// ofTask is what closes the lines about task id.
func ofTask(id string) func(store.ChiefSay) bool {
	return func(c store.ChiefSay) bool { return c.Task == id }
}

// sayOf is the line id of those the chief has for you. Callers hold mu.
func (s *State) sayOf(id int64) (store.ChiefSay, bool) {
	i := slices.IndexFunc(s.hears.says, func(c store.ChiefSay) bool { return c.ID == id })
	if i < 0 {
		return store.ChiefSay{}, false
	}
	return s.hears.says[i], true
}

// answersNow is what you answered that the desk wasn't told of, the oldest first.
// Callers hold mu.
func (s *State) answersNow() []store.ChiefSay {
	return slices.DeleteFunc(slices.Clone(s.hears.says), func(c store.ChiefSay) bool { return c.AnsweredAt.IsZero() })
}

// taskNews is one piece of news: a task, what it is kept as told once the desk was,
// when that began, and in words that follow the task's name.
type taskNews struct {
	task  store.Task
	kind  string
	since time.Time
	words string
}

// newsNow is what the desk hasn't been told, by task, in the order they were
// given. Callers hold mu.
func (s *State) newsNow(now time.Time) []taskNews {
	var out []taskNews
	for _, tasks := range []map[string]store.Task{s.tasks, s.hears.ended} {
		for _, t := range tasks {
			if n, ok := s.newsOf(t, now); ok && !t.Quiet {
				out = append(out, n)
			}
		}
	}
	slices.SortFunc(out, func(a, b taskNews) int { return cmp.Compare(a.task.Position, b.task.Position) })
	return out
}

// newsOf is what there is to tell of t now that the desk wasn't told: what t is
// at began since, or is something else. What the desk was told of an agent that a
// daemon started again finds at the same, with nothing to say since when, is no
// news: had it gone on meanwhile, movedOn would have noted that. Callers hold mu.
func (s *State) newsOf(t store.Task, now time.Time) (taskNews, bool) {
	n := taskNews{task: t}
	switch t.Phase {
	case model.TaskEnded:
		n.kind, n.words = string(t.Ended), s.endedNews(t)
		return n, t.Told != n.kind
	case model.TaskQueued:
		if t.After == "" {
			return n, false
		}
		before, err := s.task(t.After)
		if err != nil || before.Phase != model.TaskEnded || before.Ended == model.TaskDone {
			return n, false
		}
		n.kind, n.since, n.words = toldHeld, before.EndedAt, "won't start by itself: the task before it ended without being done"
	case model.TaskStarting:
		h := s.hosted[t.RunID]
		if h.Server == "" || now.Sub(h.CreatedAt) < model.UnseenAfter {
			return n, false
		}
		n.kind, n.since = toldUnseen, h.CreatedAt.Add(model.UnseenAfter)
		n.words = "hasn't opened: it waits at something in its terminal, a sign-in say, which is the person's to see to (g on it in attn's chief view opens it)"
	case model.TaskStarted:
		a, ok := s.agents[t.AgentID]
		if ok && s.comesBack(t.AgentID) {
			return n, false
		}
		n.kind, n.since, n.words = agentNews(a, now)
		if told := model.TaskEnd(t.Told); told == model.TaskDone || told == model.TaskDropped {
			// The desk took it for ended.
			n.kind, n.words = cmp.Or(n.kind, toldBack), "is back on the board, and isn't "+t.Told+" any more"
			return n, true
		}
	}
	told, quiet := toldOf(t.Told)
	switch {
	case n.kind == "":
		return n, false
	case n.kind != told:
		return n, true
	case n.since.After(t.ToldAt) && (n.kind == toldLong || !s.agents[t.AgentID].sighted):
		return n, true
	case t.Phase == model.TaskStarted && stopped(n.kind):
		return s.quietNews(t, n, quiet, now)
	}
	return n, false
}

// quietWait is how long after the desk was last told it is told again that nothing
// came of it, having been told so quiet times.
func quietWait(quiet int) time.Duration { return quietAfter << min(quiet, quietDoubles) }

// quietNews is n, what t's agent stopped at, as news once more: the desk was told of
// it, then quiet times that nothing came of it, and nothing has since. It counts
// from when the desk was last told, or you last set the agent's status, which a
// daemon started again still knows. What waits for you is no news: a card of the
// chief's about it, or an agent you set aside; nor is one whose card you answered,
// until the desk was told. Callers hold mu.
func (s *State) quietNews(t store.Task, n taskNews, quiet int, now time.Time) (taskNews, bool) {
	from, intent := t.ToldAt, s.recordOf(t.AgentID).Intent
	if intent.At.After(from) {
		from, quiet = intent.At, 0 // you set it going again
	}
	due := from.Add(quietWait(quiet))
	if now.Before(due) || held(intent.Kind) ||
		slices.ContainsFunc(s.hears.says, func(c store.ChiefSay) bool { return c.Task == t.ID }) {
		return n, false
	}
	still := now.Sub(t.ToldAt)
	if a := s.agents[t.AgentID]; !a.sighted && !a.since.IsZero() {
		still = max(still, now.Sub(a.since))
	}
	n.kind, n.since = n.kind+quietMark+strconv.Itoa(quiet+1), due
	n.words = fmt.Sprintf("hasn't moved in %d hours: it %s", still/time.Hour, n.words)
	return n, true
}

// movedOn notes, of each agent the desk was told something of, that it went back to
// work: the same again is news then. Callers hold mu.
func (s *State) movedOn(now time.Time) {
	b := newBatch()
	for _, id := range sortedKeys(s.tasks) {
		t := s.tasks[id]
		if t.Phase != model.TaskStarted || s.agents[t.AgentID].activity != model.ActivityRunning {
			continue
		}
		told, _ := toldOf(t.Told)
		asked := told == toldApproval || told == toldQuestion || told == toldDialog
		// What the chief asked of it was settled there, by you: you answered what its
		// agent asked, of which the chief told you since, or wrote to it. One that went
		// on by itself settles nothing.
		s.closeSays(b, now, func(c store.ChiefSay) bool {
			return c.Task == id && (asked && c.At.After(t.ToldAt) || t.YoursAt.After(c.At))
		})
		switch told {
		case toldTurn, toldApproval, toldQuestion, toldDialog, toldError, toldExited:
			t.Told = ""
			b.tasks = append(b.tasks, t)
		}
	}
	if !b.empty() {
		_ = s.commit(b, now) // said once by stored, and tried again at the next look
	}
}

// agentNews is what a, a task's agent, has for the desk: what it is kept as
// told, since when, and in words; "" for nothing. A zero a has left the board
// with its process.
func agentNews(a agent, now time.Time) (kind string, since time.Time, words string) {
	switch {
	case a.run == "" || a.activity == model.ActivityEnded:
		return toldExited, a.since, "exited, and is neither done nor dropped"
	case a.activity == model.ActivityRunning:
		hours := now.Sub(a.since) / longTurn
		if hours < 1 {
			return "", time.Time{}, ""
		}
		words = fmt.Sprintf("has been at one turn for %d hours", hours)
		if hours == 1 {
			words = "has been at one turn for an hour"
		}
		return toldLong, a.since.Add(hours * longTurn), words
	case a.activity != model.ActivityNeedsYou:
		return "", time.Time{}, ""
	}
	switch a.because {
	case model.BecauseApproval:
		return toldApproval, a.since, "needs an approval, which is the person's to give"
	case model.BecauseQuestion:
		return toldQuestion, a.since, "asks a question in its own session, which is the person's to answer there"
	case model.BecauseDialog:
		return toldDialog, a.since, "has a dialog open, which is the person's to answer"
	case model.BecauseTurnDone:
		return toldTurn, a.since, "ended its turn"
	case model.BecauseError:
		return toldError, a.since, "stopped on an error"
	case model.BecauseExited:
		return toldExited, a.since, "exited, and is neither done nor dropped"
	}
	return "", time.Time{}, ""
}

// endedNews says how t, which ended without the chief, did. Callers hold mu.
func (s *State) endedNews(t store.Task) string {
	switch t.Ended {
	case model.TaskDone:
		if t.AgentID != "" && s.recordOf(t.AgentID).Intent.By == store.SourceHook {
			return "is done: the person ended its session"
		}
		return "is done: the person marked it so"
	case model.TaskDropped:
		return "was dropped by the person"
	case model.TaskCanceled:
		return "was called off by the person"
	case model.TaskFailed:
	}
	return "didn't start"
}

// answersInWake is the most bytes of answers, and what they answer, in one wake: a
// harness cuts the middle out of a paste much longer.
const answersInWake = 6 << 10

// wakeLine is the line that tells answers, yours to what the chief asked, in your
// words, and ns; and what it tells of which tasks: every one, those past newsInWake
// counted.
func (s *State) wakeLine(answers []store.ChiefSay, ns []taskNews) (string, []store.WakeNews) {
	var (
		parts []string
		told  []store.WakeNews
	)
	size := 0
	for i, c := range answers {
		if size += len(c.Text) + len(c.Answer); i > 0 && size > answersInWake {
			break // the next wake has the rest
		}
		told = append(told, store.WakeNews{Task: c.Task, Say: c.ID})
		about := ""
		if c.Task != "" {
			about = " about " + c.Task
			if t, err := s.task(c.Task); err == nil {
				about = " about " + taskName(t)
			}
		}
		parts = append(parts, fmt.Sprintf("the person answered %q%s: %q", inQuotes(c.Text, 0), about, inQuotes(c.Answer, 0)))
	}
	for i, n := range ns {
		told = append(told, store.WakeNews{Task: n.task.ID, Kind: n.kind})
		if i >= newsInWake {
			continue
		}
		parts = append(parts, taskName(n.task)+" "+n.words)
	}
	if more := len(ns) - newsInWake; more > 0 {
		parts = append(parts, fmt.Sprintf("and there is news of %d more: tasks has them all", more))
	}
	return wakePrefix + strings.Join(parts, "; "), told
}

// taskName names t in a wake: its id, your chief's title and its agent.
func taskName(t store.Task) string {
	name := fmt.Sprintf("%s %q", t.ID, inQuotes(t.Title, newsTitleRunes))
	if t.AgentID != "" {
		name += " (agent " + t.AgentID + ")"
	}
	return name
}

// inQuotes is s on one line, most characters of it at most, to stand between
// double quotes.
func inQuotes(s string, most int) string {
	return strings.ReplaceAll(strings.ReplaceAll(textutil.Clean(s, most), `"`, "'"), `\`, "/")
}

// WakeStep is what there is to do for the news the desk hasn't been told.
type WakeStep struct {
	// Start: no desk runs, and one is to be started to be told.
	Start bool
	// Run is the desk's run, at its prompt and asking nothing, which is to be
	// told once the caller sees that nothing waits typed there; "" for nothing
	// to do now. Prompted is when it last took a prompt, as attn heard it.
	Run      string
	Prompted time.Time
	// Next is when to look again though nothing changed, zero for whenever.
	Next time.Time
}

// WakeStep returns what there is to do now for the desk to be told the news.
func (s *State) WakeStep(now time.Time) WakeStep {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	due, next := s.newsDue(now)
	if !due {
		return WakeStep{Next: next}
	}
	a, running := s.runningDesk()
	if !running {
		return WakeStep{Start: true}
	}
	if !s.wakeable(a) {
		return WakeStep{}
	}
	return WakeStep{Run: a.runID, Prompted: s.promptedAt(a)}
}

// newsDue reports whether there is news to tell now, else when there may be.
// Callers hold mu.
func (s *State) newsDue(now time.Time) (bool, time.Time) {
	h, answered := &s.hears, len(s.answersNow()) > 0
	if !s.polled || !answered && !s.reviewWaits() && len(s.newsNow(now)) == 0 {
		h.since, h.waits = time.Time{}, newsWait{}
		return false, time.Time{}
	}
	if h.since.IsZero() {
		h.since = now
	}
	at, waits := h.since.Add(NewsGathers), h.waits.again
	if _, running := s.runningDesk(); !running {
		waits = h.startAgain
	}
	apart := h.last.Add(WakesApart)
	if answered { // you wait for it
		at, apart = now, time.Time{}
	}
	for _, t := range []time.Time{apart, h.again, waits} {
		if t.After(at) {
			at = t
		}
	}
	return !now.Before(at), at
}

// wakeable reports whether desk agent a waits at its prompt with nothing asked
// or on its way, and no reload of it or new desk in its place is to come.
// Callers hold mu.
func (s *State) wakeable(a agent) bool {
	_, restarts := s.restarts[a.rec.ID]
	return !restarts && !s.newDeskComes() && s.safePointWaits(a, true) == ""
}

// newDeskComes reports whether a new desk you asked for is to begin. Callers hold
// mu.
func (s *State) newDeskComes() bool { return s.desk.newDesk != nil && s.desk.newDesk.failed == "" }

// promptedAt is when a, the desk, last took a prompt, as far as attn heard;
// zero for never. Callers hold mu.
func (s *State) promptedAt(a agent) time.Time {
	if s.hears.run != a.run {
		return time.Time{}
	}
	return s.hears.prompted
}

// BeginWake records the wake that tells the desk in run what there is to tell
// now, and returns it to type; false where there is nothing any more, or the
// desk can't be told now.
func (s *State) BeginWake(run string, now time.Time) (Begun, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	due, _ := s.newsDue(now)
	a, running := s.runningDesk()
	if !due || !running || a.runID != run || !s.wakeable(a) {
		return Begun{}, false
	}
	text, told := s.wakeLine(s.answersNow(), s.newsNow(now))
	if len(told) == 0 {
		text, told = reviewLine, []store.WakeNews{{Kind: toldReview}}
	}
	key := fmt.Sprintf("%s%s:%d", wakeKeyPrefix, a.runID, now.UnixMilli())
	op := store.Operation{
		ID: operationID(key), Key: key, Kind: model.OperationReply, AgentID: a.rec.ID, RunKey: a.run, RunID: a.runID,
		Hash: model.PromptHash(text), PromptHash: model.PromptHash(text), State: model.OperationTyping, CreatedAt: now,
	}
	b := newBatch()
	b.ops = append(b.ops, op)
	b.wakes = append(b.wakes, store.Wake{ID: op.ID, At: now, Text: text, Hash: op.PromptHash, News: told, Unread: unreadReply(a)})
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
		return Begun{}, false // said once by stored, and tried again
	}
	s.hears.last, s.hears.waits = now, newsWait{}
	s.replies[op.ID] = op
	s.opChanged()
	s.settle(true, now)
	return Begun{Op: opView(op), Text: text, New: true}, true
}

// unreadReply reports whether a, the desk, has something for you that you
// haven't seen: a reply or a question, not only that it began.
func unreadReply(a agent) bool {
	return a.rec.AttentionSeq > a.rec.SeenThrough && a.because != ""
}

// WakeWaits takes in why a wake can't be typed now, in words that follow "waits
// for", "" for its moment, and returns when to look again.
func (s *State) WakeWaits(why string, now time.Time) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	w := &s.hears.waits
	if changed := w.why != why; changed || w.since.IsZero() {
		w.why, w.since = why, now
		if changed {
			s.settle(true, now)
		}
	}
	w.again = now.Add(looksAgain)
	if now.Sub(w.since) >= waitsLong {
		w.again = now.Add(looksLess)
	}
	return w.again
}

// WakeHeld takes in that nothing is to be typed now, whatever the desk's prompt
// holds.
func (s *State) WakeHeld(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	was := s.hears.waits
	s.hears.waits = newsWait{}
	if was.why != "" {
		s.settle(true, stamp(now))
	}
}

// leaveDesk leaves the desk alone after a wake that came to nothing. Callers hold
// mu.
func (s *State) leaveDesk(now time.Time) {
	s.hears.again = now.Add(backOff(s.hears.failed))
	s.hears.failed++
}

// backOff is how long the desk is left alone after a wake or a start of it, with n
// before it that came to nothing.
func backOff(n int) time.Duration {
	return min(wakesAgainAtMost, WakesApart<<min(n, 6))
}

// StartsDesk reports whether attn is to start the desk now to tell it something,
// and counts that it does: each start leaves the desk alone for longer than the
// one before, until it takes a wake, so that one that ends before, or that you
// end, isn't started for ever. Your own start of it waits for none of this.
func (s *State) StartsDesk(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	due, _ := s.newsDue(now)
	if _, running := s.runningDesk(); !due || running {
		return false
	}
	s.hears.startAgain = now.Add(backOff(s.hears.starts))
	s.hears.starts++
	return true
}

// DeskStarted takes in how a start of the desk that StartsDesk counted went: why
// it didn't start, in words that follow "waits for"; "" where it did.
func (s *State) DeskStarted(why string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hears.unstarted != why {
		s.hears.unstarted = why
		s.settle(true, stamp(now))
	}
}

// DeskBegan takes in that attn is to start the desk to tell it something, which
// is nothing for you to look at, where nothing of it waits for you already.
func (s *State) DeskBegan() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hears.began = !s.hears.unread
}

// wakeEnded adds to b how op, a wake, ended: told, once the desk took a prompt
// or went to work since it was typed, else for another to tell. Callers hold mu.
func (s *State) wakeEnded(b *batch, op store.Operation, now time.Time) error {
	w, ok := s.hears.wakes[op.ID]
	if !ok {
		return nil
	}
	taken := s.hears.prompted
	if s.hears.run != op.RunKey || taken.Before(op.CreatedAt) {
		taken = time.Time{}
		if a := s.agents[op.AgentID]; op.State != model.OperationFailed && a.run == op.RunKey && a.changed.After(op.CreatedAt) {
			taken = a.changed
		}
	}
	if taken.IsZero() {
		s.leaveDesk(now)
		w.OverAt = now
		b.wakes = append(b.wakes, w)
		return nil
	}
	s.hears.starts, s.hears.startAgain = 0, time.Time{}
	w.TakenAt = taken
	if op.State != model.OperationDelivered {
		// It went in with words of yours, whose turn it is.
		w.OverAt, s.hears.failed = taken, 0
	}
	b.wakes = append(b.wakes, w)
	for _, n := range w.News {
		if n.Say != 0 {
			if c, ok := s.sayOf(n.Say); ok {
				c.HeardAt = w.At
				b.says = append(b.says, c)
			}
			if err := s.answeredTask(b, n.Task, w); err != nil {
				return err
			}
			continue
		}
		if n.Kind == toldReview {
			b.reviewed = new(w.At)
			continue
		}
		t, err := s.taskIn(b, n.Task)
		if err != nil {
			return err
		}
		if !t.ToldAt.Before(w.At) {
			continue // the chief ended it since
		}
		t.Told, t.ToldAt = n.Kind, w.At
		b.tasks = append(b.tasks, t)
	}
	return nil
}

// answeredTask has task id, which the desk was told your answer about in w, count as
// told then, so that what its agent stopped at is quiet from there. Callers hold mu.
func (s *State) answeredTask(b *batch, id string, w store.Wake) error {
	if id == "" || slices.ContainsFunc(w.News, func(n store.WakeNews) bool { return n.Say == 0 && n.Task == id }) {
		return nil
	}
	t, err := s.taskIn(b, id)
	if err != nil {
		return err
	}
	if told, _ := toldOf(t.Told); stopped(told) && t.ToldAt.Before(w.At) {
		t.Told, t.ToldAt = told, w.At
		b.tasks = append(b.tasks, t)
	}
	return nil
}

// heardPrompts takes in what the desk and the agents of its tasks took as prompts,
// as snap says: when the desk last took one, and when you last prompted each
// yourself. Callers hold mu.
func (s *State) heardPrompts(snap node.Snapshot, now time.Time) {
	b, h, read := newBatch(), &s.hears, map[string]time.Time{}
	was := h.yours
	if a, ok := s.runningDesk(); ok {
		at := lastPrompt(snap.Prompts[a.run])
		if !at.IsZero() && (h.run != a.run || at.After(h.prompted)) {
			h.run, h.prompted, h.waits.again = a.run, at, time.Time{}
			b.prompted = &store.DeskPrompt{}
		}
		if at := s.yourPrompt(a.run, snap, h.yours, read); !at.IsZero() {
			h.yours, b.prompted = at, &store.DeskPrompt{}
		}
		if h.yours.After(was) {
			// You said what you had to say, there.
			s.closeSays(b, now, func(c store.ChiefSay) bool { return c.Task == "" && c.At.Before(h.yours) })
		}
		if b.prompted != nil {
			*b.prompted = store.DeskPrompt{Run: h.run, At: h.prompted, Yours: h.yours}
		}
	}
	for _, id := range sortedKeys(s.tasks) {
		t := s.tasks[id]
		run := s.agents[t.AgentID].run
		if run == "" {
			continue
		}
		if at := s.yourPrompt(run, snap, t.YoursAt, read); !at.IsZero() {
			t.YoursAt = at
			b.tasks = append(b.tasks, t)
		}
	}
	h.read = read
	if !b.empty() {
		_ = s.commit(b, now) // said once by stored; the next prompt is kept then
	}
}

// lastPrompt is when the newest of prompts was taken, zero for none.
func lastPrompt(prompts []node.Prompt) time.Time {
	if len(prompts) == 0 {
		return time.Time{}
	}
	return stamp(prompts[len(prompts)-1].At)
}

// yourPrompt is when you last prompted run yourself after since, by its prompts in
// snap that weren't looked at yet, zero for never; read is then until when they
// were. Callers hold mu.
func (s *State) yourPrompt(run string, snap node.Snapshot, since time.Time, read map[string]time.Time) time.Time {
	prompts, was := snap.Prompts[run], s.hears.read[run]
	read[run] = lastPrompt(prompts)
	for _, p := range slices.Backward(prompts) {
		at := stamp(p.At)
		if !at.After(since) || !at.After(was) {
			break
		}
		if s.youTyped(p.Hash) {
			return at
		}
	}
	return time.Time{}
}

// youTyped reports whether a prompt of that hash was yours, by the board, attn
// reply or its terminal: not attn's line or the chief's message, and none its
// harness gave itself or that nobody can tell. Callers hold mu.
func (s *State) youTyped(hash string) bool {
	switch hash {
	case "", model.PromptUnreadable, model.PromptNotTyped:
		return false
	}
	ctx, cancel := storeCtx()
	defer cancel()
	typed, err := s.store.AttnTyped(ctx, hash)
	if err != nil {
		s.log.Error("tell your prompts from the chief's", "err", err)
	}
	return err == nil && !typed
}

// AttnTyped reports whether attn typed text at an agent's prompt itself: a line for the
// desk, the chief's message, or what asks an agent to save before a restart. Where
// attn can't tell, it did.
func (s *State) AttnTyped(text string) bool {
	if strings.HasPrefix(text, wakePrefix) || strings.HasPrefix(text, MessagePrefix) || strings.HasPrefix(text, saveOpening) {
		return true
	}
	ctx, cancel := storeCtx()
	defer cancel()
	typed, err := s.store.AttnTyped(ctx, model.PromptHash(text))
	return err != nil || typed
}

// AnswersAbout is your answers to what the chief asked you of task id, oldest first.
func (s *State) AnswersAbout(id string) ([]model.PersonSaid, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	says, err := s.store.SaysAnswered(ctx, id)
	out := make([]model.PersonSaid, 0, len(says))
	for _, c := range says {
		out = append(out, model.PersonSaid{At: c.AnsweredAt, Text: c.Answer, Asked: c.Text,
			Picked: slices.ContainsFunc(c.Choices, func(s string) bool { return strings.EqualFold(s, c.Answer) })})
	}
	return out, err
}

// heardDesk takes in the desk as it shows now: that you went to it, which closes
// the lines it has for you that offer no answers, and that the turn of a wake is over, which lights
// nothing by itself. It reports whether that changed anything. Callers hold mu.
func (s *State) heardDesk(now time.Time) bool {
	a, ok := s.runningDesk()
	if !ok {
		s.hears.attached = false
		return false
	}
	changed := false
	if a.attached != s.hears.attached {
		s.hears.attached, s.hears.waits.again = a.attached, time.Time{}
		changed = s.wentToDesk(now)
	}
	changed = s.wakesOver(a, now) || changed
	if a, ok = s.runningDesk(); ok && a.run != "" && a.because != model.BecauseExited {
		s.hears.unread = unreadReply(a)
	}
	return changed
}

// WentToDesk takes in that you asked for the desk, which closes the lines the
// chief has for you that offer no answers.
func (s *State) WentToDesk(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	if s.wentToDesk(now) {
		s.settle(true, now)
	}
}

func (s *State) wentToDesk(now time.Time) bool {
	b := newBatch()
	s.closeSays(b, now, func(c store.ChiefSay) bool { return len(c.Choices) == 0 })
	for _, c := range b.says {
		t, ok := s.tasks[c.Task]
		if told, _ := toldOf(t.Told); ok && stopped(told) {
			if _, news := s.newsOf(t, now); !news {
				t.Told, t.ToldAt = told, now // it waited for you until now
				b.tasks = append(b.tasks, t)
			}
		}
	}
	if b.empty() {
		return false
	}
	return s.commit(b, now) == nil // said once by stored; they stay, for the next time
}

// wakesOver ends the wakes whose turn a, the desk, has ended, and marks it read
// where that turn is all there is to look at: one that ended as turns do, after
// which it was prompted by nobody, with no reply waiting for you before it. A
// question of its, an approval or an error lights as ever; and what a wake told
// whose turn stopped on an error, a usage limit say, is told again later. Callers
// hold mu.
func (s *State) wakesOver(a agent, now time.Time) bool {
	atRest := a.activity == model.ActivityNeedsYou && s.safePointWaits(a, true) == ""
	b := newBatch()
	read, over, lost := s.hears.began && atRest, false, false
	for _, id := range sortedKeys(s.hears.wakes) {
		w := s.hears.wakes[id]
		moved := a.since
		if a.changed.After(moved) {
			moved = a.changed
		}
		if w.TakenAt.IsZero() || !atRest || !moved.After(w.TakenAt) {
			continue
		}
		w.OverAt = now
		b.wakes = append(b.wakes, w)
		alone := !s.promptedAt(a).After(w.TakenAt)
		read = a.because == model.BecauseTurnDone && !w.Unread && alone
		over = true
		if a.because == model.BecauseError && alone {
			lost = true
			if err := s.untell(b, w); err != nil {
				s.log.Error("tell the chief's desk again what its turn failed on", "err", err)
				return false
			}
		}
	}
	if atRest {
		s.hears.began = false
	}
	if read && a.rec.AttentionSeq > a.rec.SeenThrough {
		rec, err := markRead(b, a.rec, true, store.SourceAttn, now)
		if err != nil {
			s.log.Error("mark the chief's desk read", "err", err)
			return false
		}
		a.rec = rec
	}
	if b.empty() {
		return false
	}
	if err := s.commit(b, now); err != nil {
		return false // said once by stored, and tried again
	}
	switch {
	case lost:
		s.leaveDesk(now)
	case over:
		s.hears.failed = 0
	}
	if rec, ok := b.agents[a.rec.ID]; ok {
		a.rec = rec
		s.agents[a.rec.ID] = a
	}
	return true
}

// untell adds to b that the desk wasn't told what w told it, where it was told
// nothing of the task since. Callers hold mu.
func (s *State) untell(b *batch, w store.Wake) error {
	for _, n := range w.News {
		if n.Say != 0 {
			ctx, cancel := storeCtx()
			c, err := s.store.Say(ctx, n.Say)
			cancel()
			if err != nil {
				return err
			}
			c.HeardAt = time.Time{}
			b.says = append(b.says, c)
			continue
		}
		if n.Kind == toldReview {
			b.reviewed = new(w.At.Add(-reviewEvery)) // due again: that turn learned nothing
			continue
		}
		t, err := s.taskIn(b, n.Task)
		if err != nil {
			return err
		}
		if t.Told == n.Kind && t.ToldAt.Equal(w.At) {
			t.Told, t.ToldAt = "", time.Time{}
			if kind, quiet := toldOf(n.Kind); quiet > 0 {
				// It was told before that the agent stopped: this time's word is due again.
				t.Told, t.ToldAt = kind, w.At.Add(-quietWait(quiet-1))
				if quiet > 1 {
					t.Told += quietMark + strconv.Itoa(quiet-1)
				}
			}
			b.tasks = append(b.tasks, t)
		}
	}
	return nil
}

// DeskTyping is what tells whether something is typed at the desk's prompt that
// wasn't sent: its run, when it last took a prompt, and, while it asks something
// (Asks), or since, when that began.
type DeskTyping struct {
	Run      string
	Prompted time.Time
	Asks     bool
	Since    time.Time
}

// DeskTyping returns the running desk's; false while none runs or attn can't
// tell what it does.
func (s *State) DeskTyping() (DeskTyping, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	a, ok := s.runningDesk()
	if !ok || a.activity == model.ActivityUnknown {
		return DeskTyping{}, false
	}
	asks := a.pending != (model.Pending{}) || a.because == model.BecauseApproval || a.because == model.BecauseQuestion || a.because == model.BecauseDialog
	return DeskTyping{Run: a.runID, Prompted: s.promptedAt(a), Asks: asks, Since: a.since}, true
}

// ChiefNews is the news that waits to be told, nil for none: of how many tasks,
// and answers of yours, why it can't be now, and since when something may be typed at the desk's prompt,
// where that is why.
func (s *State) ChiefNews(now time.Time) *model.ChiefNews {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n, answers := len(s.newsNow(stamp(now))), len(s.answersNow())
	if n+answers == 0 {
		return nil
	}
	news := &model.ChiefNews{Tasks: n, Answers: answers, Waits: s.newsWaits(now)}
	if news.Waits == WaitsSent {
		news.TypedSince = new(s.hears.waits.since)
	}
	return news
}

// newsWaits is what the news waits for, in words that follow "waits for"; "" for
// its moment, a turn of the desk's to end among them, or what the desk asks you,
// which its view says. Callers hold mu.
func (s *State) newsWaits(now time.Time) string {
	a, running := s.runningDesk()
	if !running {
		if _, opens := s.openDesk(); s.hears.unstarted == "" && !opens && now.Before(s.hears.startAgain) {
			return "the desk, which ended before it was told: attn chief starts it, or attn does after a while"
		}
		return s.hears.unstarted
	}
	if s.wakeable(a) {
		return s.hears.waits.why
	}
	_, restarts := s.restarts[a.rec.ID]
	switch waits := s.safePointWaits(a, true); {
	case restarts:
		return "attn to restart the desk first"
	case s.newDeskComes():
		return "the new desk you asked for to begin"
	case waits == waitsTurn, waits == waitsYou, s.inFlight(a.rec.ID):
		return ""
	default:
		return waits
	}
}

// chiefAsked parts your answer from what the chief asked, in a request of yours that
// was one.
const chiefAsked = " (the chief asked: “"

// WholeRequest reports whether text, a request of yours, is all your own words: not
// an answer to what the chief asked, which has the chief's in it.
func WholeRequest(text string) bool { return !strings.Contains(text, chiefAsked) }

// WokenBy returns the request of the task a wake of that text was first about,
// and your words in it, which what the desk does in the turn it began goes on
// with. An answer of yours about no task begins a request of its own, with no id
// yet. False where asked is no wake.
func (s *State) WokenBy(asked string) (model.TaskRequest, bool) {
	asked = textutil.Clean(asked, 0)
	if !strings.HasPrefix(asked, wakePrefix) {
		return model.TaskRequest{}, false
	}
	ctx, cancel := storeCtx()
	defer cancel()
	w, err := s.store.WakeWith(ctx, asked)
	if err != nil || len(w.News) == 0 {
		return model.TaskRequest{}, false
	}
	first := w.News[0]
	if first.Kind == toldReview {
		return model.TaskRequest{}, false // IsReviewLine's
	}
	if first.Task == "" {
		c, err := s.store.Say(ctx, first.Say)
		return model.TaskRequest{Text: c.Answer + chiefAsked + c.Text + "”)", At: c.AnsweredAt}, err == nil
	}
	t, err := s.store.Task(ctx, first.Task)
	if err != nil {
		return model.TaskRequest{}, false
	}
	r, err := s.store.TaskRequest(ctx, t.RequestID)
	return model.TaskRequest{ID: r.ID, Text: r.Text, At: r.At}, err == nil
}

// TaskTold takes in that the desk knows how task id ended: attn answered it so.
func (s *State) TaskTold(id string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	t, ok := s.hears.ended[id]
	if !ok {
		return
	}
	t.Told, t.ToldAt = string(t.Ended), now
	b := newBatch()
	b.tasks = append(b.tasks, t)
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
	}
}
