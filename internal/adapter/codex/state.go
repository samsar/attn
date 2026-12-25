package codex

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// The card's words for what a Codex session is doing.
const (
	detailBusy        = "busy"
	detailCompacting  = "compacting"
	detailTurnDone    = "turn done"
	detailInterrupted = "turn done · interrupted"
	detailError       = "error"
	detailPlan        = "approve the plan"
	detailQuestion    = "question"
	maxDetailRunes    = 200
)

// errorWords words Codex's error codes (CodexErrorInfo in its protocol); any
// other is "error" alone.
var errorWords = map[string]string{
	"context_window_exceeded":           "out of context",
	"session_budget_exceeded":           "out of the session's budget",
	"usage_limit_exceeded":              "usage limit reached",
	"api_key_spend_limit_exceeded":      "spend limit reached",
	"project_spend_limit_exceeded":      "spend limit reached",
	"organization_spend_limit_exceeded": "spend limit reached",
	"gateway_spend_limit_exceeded":      "spend limit reached",
	"rate_limit_exceeded":               "rate limited",
	"server_overloaded":                 "overloaded",
	"model_not_found":                   "model not found",
	"cyber_policy":                      "refused by policy",
	"bio_policy":                        "refused by policy",
	"misalignment_policy_violation":     "refused by policy",
	"too_many_denials":                  "too many requests denied",
	"http_connection_failed":            "OpenAI couldn't be reached",
	"response_stream_connection_failed": "OpenAI couldn't be reached",
	"response_stream_disconnected":      "the connection was lost",
	"response_too_many_failed_attempts": "too many failed attempts",
	"internal_server_error":             "server error",
	"unauthorized":                      "authentication failed",
	"bad_request":                       "invalid request",
	"invalid_prompt":                    "invalid prompt",
	"sandbox_error":                     "the sandbox failed",
}

func errorDetail(code string) string {
	if w, ok := errorWords[code]; ok {
		return detailError + ": " + w
	}
	return detailError
}

// The signals every source of a session's state shares.
var (
	busy        = harness.Signal{Activity: model.ActivityRunning, Detail: detailBusy}
	turnDone    = harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: detailTurnDone}
	interrupted = harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: detailInterrupted}
)

func failedWith(code string) harness.Signal {
	return harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseError, Detail: errorDetail(code)}
}

// asks is the signal of a session waiting for your answer to question, ""
// when its words aren't known.
func asks(question string) harness.Signal {
	detail := detailQuestion
	if question != "" {
		detail += ": " + question
	}
	return harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseQuestion, Detail: textutil.Clean(detail, maxDetailRunes)}
}

// Status is what a thread is doing, as its rollout says.
type Status struct {
	// Signal is what the thread is doing, since Since, which is zero for a
	// turn begun too far back to read. A turn that a process left unfinished
	// as it died still reads as running, and one that waits for an approval
	// always does: its rollout says nothing of either.
	Signal harness.Signal
	Since  time.Time
	// Slept is when it began to sleep on the question in Signal; zero for any
	// other.
	Slept time.Time
	// Leaves: the turn goes on, and would leave a question open if it ended now.
	Leaves bool
	// Turn is the thread's last turn; the zero Turn before the first.
	Turn Turn
	// Model is the last turn's, and Reviewer who answers its permission
	// requests (ReviewerYou or ReviewerCodex).
	Model    string
	Reviewer string
	Context  *model.Context
	// Missing means the thread has no rollout, as before its first prompt.
	Missing bool
}

// sleepsOn reports whether the thread does nothing but wait for your answer to
// a question that its turn didn't stop for.
func (s Status) sleepsOn() bool { return !s.Slept.IsZero() }

// open reports whether the thread's last turn has no end yet.
func (s Status) open() bool {
	return s.Turn.Ended.IsZero() && s.Signal.Because != model.BecauseTurnDone
}

// Turn is one turn of a thread: Ended is zero, and Outcome empty, while it
// runs.
type Turn struct {
	Began, Ended time.Time
	Outcome      Outcome
}

// Outcome is how a turn ended.
type Outcome string

const (
	OutcomeDone        Outcome = "done"
	OutcomeFailed      Outcome = "failed"
	OutcomeInterrupted Outcome = "interrupted"
)

// Who answers a turn's permission requests: you, or Codex's own reviewer,
// which asks you nothing.
const (
	ReviewerYou   = "user"
	ReviewerCodex = "auto_review"
)

// Status reads thread's state from its rollout's end.
func (r *Reader) Status(ctx context.Context, thread string) (Status, error) {
	all, err := r.rollouts()
	if err != nil {
		return Status{}, err
	}
	return all.status(ctx, thread)
}

func (all rollouts) status(ctx context.Context, thread string) (_ Status, err error) {
	h, err := all.open(thread)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNoMeta) {
		return Status{Missing: true}, nil
	}
	if err != nil {
		return Status{}, pathless(err)
	}
	defer func() { err = errors.Join(err, h.close()) }()
	var t tail
	_, begun, err := h.back(ctx, h.newest(), t.take)
	if err != nil {
		return Status{}, pathless(err)
	}
	// A turn longer than the read is still running: its end would be there.
	t.unprompted = t.unprompted || (begun && t.started == nil && t.ended == nil)
	s := t.status()
	if t.unprompted {
		s.Since = parseTime(h.own().meta.Began)
	}
	return s, nil
}

// tail is the end of a thread's history, taken in from its last line back:
// its last turn, and the last word on its model and tokens.
type tail struct {
	started, ended *line
	// unprompted: the thread has had no turn of its own.
	unprompted bool

	// Within the last turn: when each call seen returned, whether a question
	// was answered or a prompt came, the plan it proposed, and the last
	// question still open. blocks tells one the turn waits on, by its own
	// call, and closed one you typed something after. didntWait are those that
	// didn't wait, and replies your answers to them, both the newest first.
	// sleep is a call to toolSleep that is still open or the last thing done
	// (called: a later call or message of yours was seen), and works tells
	// that another tool's is open.
	returned  map[string]time.Time
	answered  bool
	prompted  bool
	typed     bool // one that is no reply
	plan      *line
	question  *line
	asked     string
	blocks    bool
	closed    bool
	didntWait []asyncQuestion
	replies   []reply
	sleep     *line
	called    bool
	works     bool

	context *line // its last turn_context
	tokens  *tokenInfo
}

// asyncQuestion is one that didn't wait for your answer: whether you typed
// something after it, and how many replies came.
type asyncQuestion struct {
	line    line
	title   string
	typed   bool
	replies int
}

// take takes in l, the line before the last taken, and reports whether
// there is more to learn.
func (t *tail) take(l line) bool {
	switch l.kind {
	case typeTurnContext:
		if t.context == nil {
			t.context = &l
		}
	case typeTokens:
		if t.tokens == nil {
			t.tokens = l.payload.Info
		}
	}
	if l.inherited && t.started == nil && t.ended == nil {
		t.unprompted = true
	}
	if t.started == nil && !t.unprompted {
		t.turn(l)
	}
	return t.context == nil || t.tokens == nil || (t.started == nil && !t.unprompted)
}

// turn takes in a line of the last turn.
func (t *tail) turn(l line) {
	switch l.kind {
	case typeTurnStarted:
		t.started = &l
	case typeTurnComplete, typeTurnAborted:
		if t.ended == nil {
			t.ended = &l
		}
	case typeAnswer:
		t.answered = true
	case typeCallOutput, typeScriptOutput:
		if t.returned == nil {
			t.returned = map[string]time.Time{}
		}
		t.returned[l.payload.CallID] = l.at
	case typeCall, typeScript:
		_, returned := t.returned[l.payload.CallID]
		if question, ok := blockingQuestion(l.payload); ok && !t.answered && !returned && t.question == nil {
			t.question, t.asked, t.blocks = &l, question, true
		}
		switch {
		case l.payload.Name != toolSleep:
			t.works = t.works || !returned
		case t.sleep == nil && (!returned || !t.called):
			t.sleep = &l
		}
		t.called = true
	case typeItem:
		t.item(l)
	}
}

func (t *tail) item(l line) {
	switch it := l.payload.Item; {
	case it.Type == itemPrompt:
		t.prompted, t.called = true, true
		if answers := answersOf(it); len(answers) > 0 {
			t.replies = append(t.replies, replyOf(answers))
		} else {
			t.typed = true
		}
	case it.Type == itemPlan && !t.prompted && t.plan == nil:
		t.plan = &l
	case it.Type == itemWords && len(it.Questions) > 0:
		t.didntWait = append(t.didntWait, asyncQuestion{line: l, title: it.Questions[0].Title, typed: t.typed, replies: len(t.replies)})
	}
}

// findOpen finds the last question that didn't wait and that no reply after it
// answers. A reply answers those it names, and all before it when it names one
// this turn didn't ask, since then it can't be told which it meant.
func (t *tail) findOpen() {
	for i := range t.replies {
		r := &t.replies[i]
		r.all = r.all || slices.ContainsFunc(r.to, func(id string) bool {
			return !slices.ContainsFunc(t.didntWait, func(q asyncQuestion) bool { return q.replies > i && q.line.payload.Item.ID == id })
		})
	}
	for _, q := range t.didntWait {
		if !slices.ContainsFunc(t.replies[:q.replies], func(r reply) bool { return r.answers(q.line.payload.Item.ID) }) {
			t.question, t.asked, t.closed = &q.line, q.title, q.typed
			return
		}
	}
}

func (t *tail) status() Status {
	s := Status{Signal: busy}
	if t.context != nil {
		s.Model = textutil.Clean(t.context.payload.Model, nameRunes)
		s.Reviewer = t.context.payload.Reviewer
	}
	if t.tokens != nil {
		s.Context = model.ContextOf(t.tokens.Last.Total, t.tokens.Window)
	}
	if !t.blocks {
		t.findOpen()
	}
	if t.started != nil {
		s.Turn.Began, s.Since = t.started.at, t.started.at
	}
	switch {
	case t.unprompted:
		s.Signal = turnDone
	case t.ended != nil:
		s.Turn.Ended, s.Since = t.ended.at, t.ended.at
		s.Signal, s.Turn.Outcome = t.end()
	case t.blocks:
		s.Since = t.question.at
		s.Signal = t.asking()
	case t.question != nil && t.sleep != nil && !t.works:
		// A sleep that ran out changes nothing: it is about to sleep again. Dated
		// by the sleep, not the question: between the two its hooks said that the
		// turn goes on, and the newer word counts.
		s.Since = latest(t.sleep.at, t.returned[t.sleep.payload.CallID])
		s.Signal, s.Slept = t.asking(), t.sleep.at
	}
	s.Leaves = t.ended == nil && t.leaves()
	return s
}

// leaves reports whether a question that didn't wait is open at the turn's end.
// Codex takes its form away once you type anything, an answer or not, and a turn
// that ended since took it for one.
func (t *tail) leaves() bool { return t.question != nil && !t.blocks && !t.closed }

// end is what a turn that ended leaves for you.
func (t *tail) end() (harness.Signal, Outcome) {
	switch {
	case t.ended.kind == typeTurnAborted:
		return interrupted, OutcomeInterrupted
	case t.ended.payload.Error != nil:
		return failedWith(t.ended.payload.Error.code()), OutcomeFailed
	case t.plan != nil:
		s := harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseApproval, Detail: detailPlan}
		s.Pending = model.Pending{ID: pendingID(t.plan.payload.Item.ID), Kind: model.PendingApproval, Tool: itemPlan, Since: t.plan.at, AfterTurn: true}
		return s, OutcomeDone
	case t.leaves():
		s := t.asking()
		s.Pending.AfterTurn = true
		return s, OutcomeDone
	}
	return turnDone, OutcomeDone
}

func (t *tail) asking() harness.Signal {
	s := asks(t.asked)
	id, tool := t.question.payload.CallID, toolQuestion
	if !t.blocks {
		id, tool = t.question.payload.Item.ID, toolAsyncQuestion
	}
	s.Pending = model.Pending{ID: pendingID(id), Kind: model.PendingQuestion, Tool: tool, Wants: textutil.Clean(t.asked, maxWantsRunes), Since: t.question.at}
	return s
}

// Codex's models call tools from a script given to one tool, scriptTool,
// as tools.<name>({…}); what it calls is written once it returns, so until
// then the script alone says it was called.
const (
	scriptTool = "exec"
	scriptCall = "tools."
)

// scriptQuestion is a script's use of the question tool, which it knows by
// its namespace too: called as a field of tools, or looked up by its name,
// as an index of tools or in a comparison. The name in any other string is
// only a mention, as in a command that searches for it.
var scriptQuestion = regexp.MustCompile(`(?:\btools\.(?:message_user__)?` + toolQuestion + `\s*\(` +
	`|(?:\btools\[|[=!]=)\s*["'` + "`" + `](?:message_user__)?` + toolQuestion + `["'` + "`" + `])`)

// blockingQuestion reports whether a call asks you something and waits for
// the answer, and what.
func blockingQuestion(p payload) (string, bool) {
	switch p.Name {
	case toolQuestion:
		var args struct {
			Questions []struct {
				Question string `json:"question"`
			} `json:"questions"`
		}
		if !decode([]byte(p.Arguments), &args) || len(args.Questions) == 0 {
			return "", true
		}
		return args.Questions[0].Question, true
	case scriptTool:
		at := scriptQuestion.FindStringIndex(p.Input)
		if at == nil {
			return "", false
		}
		question, _ := literal(p.Input[at[1]:], questionKey)
		return question, true
	}
	return "", false
}

// The keys whose values attn reads in a script.
var (
	questionKey = regexp.MustCompile(`\bquestion["']?\s*:\s*`)
	commandKey  = regexp.MustCompile(`\bcmd["']?\s*:\s*`)
)

// literal is the value of key's first use in script, a piece of JavaScript,
// when it is a string written out; false for any other expression, one that
// begins with such a string included.
func literal(script string, key *regexp.Regexp) (string, bool) {
	at := key.FindStringIndex(script)
	if at == nil || at[1] == len(script) {
		return "", false
	}
	quote, body := script[at[1]], script[at[1]+1:]
	if quote != '"' && quote != '\'' && quote != '`' {
		return "", false
	}
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(body); i++ {
		switch c := body[i]; {
		case c == quote:
			if after := strings.TrimLeft(body[i+1:], " \t\r\n"); after == "" || strings.IndexByte(",})", after[0]) < 0 {
				return "", false
			}
			b.WriteByte('"')
			var s string
			err := json.Unmarshal([]byte(b.String()), &s)
			return s, err == nil
		case c == '\\' && i+1 < len(body):
			i++
			if strings.IndexByte("'`$", body[i]) < 0 { // escapes JSON lacks
				b.WriteByte('\\')
			}
			b.WriteByte(body[i])
		case c == '$' && quote == '`' && strings.HasPrefix(body[i:], "${"):
			return "", false
		case c == '"':
			b.WriteString(`\"`)
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\t':
			b.WriteString(`\t`)
		default:
			b.WriteByte(c)
		}
	}
	return "", false
}
