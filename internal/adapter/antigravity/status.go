package antigravity

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

// What an agy is doing is read from the steps of the conversation it holds.
// The steps are written as they change; the summaries, up to a second later,
// say only whether a turn runs, which a finished step can leave open: agy goes
// on after a tool's, and ends the turn after a reply's.

const (
	detailBusy        = "busy"
	detailTurnDone    = "turn done"
	detailInterrupted = "turn done · interrupted"
	detailError       = "error"
	detailQuestion    = "question"
	// detailWaiting is a step that waits on you without saying what for.
	detailWaiting    = "waiting for you"
	detailBackground = "working in the background"
)

// The reasons a status is unknown, each a run's detail.
const (
	unknownServer = "unknown: it may run in agy's shared server, where attn can't tell which terminal shows it"
	unknownShared = "unknown: it may be waiting for you in its window; another agy has this conversation open too"
	unknownSecond = "unknown: it may be waiting for you in its window; another agy may have this conversation open too, and attn can't look at it"
	// unknownUnheld is an agy without the lock of the conversation it was
	// started with, which agy gives only the first to open it.
	unknownUnheld   = "unknown: it doesn't hold the conversation it was started with, as when another agy has it open, so attn can't tell what it is doing"
	unknownLeft     = "unknown: it may be waiting for you in its window; another agy used this conversation"
	unknownMaybe    = "unknown: it may be waiting for you in its window; another agy may have used this conversation"
	unknownMarked   = "unknown: its last step is canceled, and attn can't tell whether another agy did that"
	unknownOlder    = "unknown: its last step was left unfinished before this agy came to the conversation"
	unknownWhose    = "unknown: attn can't tell whether this agy left its last step unfinished, or one that had the conversation before it"
	unknownShape    = "unknown: its steps are written in a way attn doesn't know"
	unknownMany     = "unknown: it holds more than one conversation"
	unknownLock     = "unknown: attn no longer finds the conversation it held"
	unknownFiles    = "unknown: attn can't look at the files it holds open, which say which conversation it is on"
	unknownMaking   = "unknown: agy hasn't written this conversation yet, or it is gone"
	unknownLocked   = "unknown: agy's database is locked"
	unknownRead     = "unknown: agy's database can't be read"
	unknownList     = "unknown: agy's list of conversations can't be read, and it says whether a turn or a subagent runs"
	unknownUnlisted = "unknown: agy's list of conversations doesn't have this one, and it says whether a turn runs"
	unknownAgents   = "unknown: it has more subagents at work than attn reads"
	unknownAgent    = "unknown: attn can't tell what one of its subagents is doing"
	unknownRetry    = "unknown: it may be waiting for you in its window; its last reply failed, and agy has written nothing since"
	unknownLog      = "unknown: attn can't read its log, which says whether it has a conversation yet, as when it keeps its files in a folder of its own"
	// unknownOpening is an agy told to go on with its last conversation (-c).
	unknownOpening = "unknown: it is opening its last conversation"
	unknownWord    = "unknown: agy says something of this conversation that attn doesn't know"
)

const (
	// summaryLag is how long after a step the summaries may not show it yet.
	// They took a second at most.
	summaryLag = 3 * time.Second
	// retryLag is how long after a failed reply agy may be about to try again. It
	// writes nothing before the model answers. That rests on two examples: a blocked
	// reply, where it took 2.4 s at most, and a model that failed 9 times in some
	// 140 s, so that no wait was longer than that.
	retryLag  = 3 * time.Minute
	maxDetail = 200
	maxTitle  = 200
)

// doing is what a conversation, or a run, is doing, timed by agy's own clock:
// zero where nothing says since when.
type doing struct {
	activity model.Activity
	because  model.Because
	detail   string
	pending  model.Pending
	since    time.Time
}

func unknown(detail string) doing { return doing{activity: model.ActivityUnknown, detail: detail} }

func unknownStatus(s step) doing {
	return unknown(fmt.Sprintf("unknown: a step with status %d, which attn doesn't know", s.status))
}

// waits reports whether d waits on you for an answer.
func (d doing) waits() bool {
	return d.because == model.BecauseApproval || d.because == model.BecauseQuestion || d.because == model.BecauseDialog
}

// conversation is one look at a conversation: its steps, or why they couldn't
// be read, and its row in the summaries, nil where it has none.
type conversation struct {
	id    string
	steps steps
	err   error
	row   *summary
}

// judge says what the agy that holds c, in it since came and alone, is doing there
// as of now. It is pure, so the table test pins every rule.
//
// An unfinished step counts only if it got its status while that agy was there:
// a kill leaves it as it was for good. Those that are over are taken out (past.live).
func judge(c conversation, came stay, now time.Time) doing {
	if c.err != nil {
		return unknown(unread(c.err))
	}
	s := c.steps
	if s.last == nil {
		if c.row != nil && c.row.status == summaryIdle && !c.row.busy {
			// Made by a /clear, and waiting for its first prompt.
			return doing{activity: model.ActivityNeedsYou, because: model.BecauseTurnDone, detail: detailTurnDone}
		}
		return unknown(unknownMaking)
	}

	// A wait since this agy came is its own, whatever else is unfinished there, as
	// what a killed one left: any agy that opened the conversation later would have
	// marked it. One whose time can't be read counts as from before.
	var wait *step
	for i, o := range s.open {
		if o.waits() && !came.before(o.at) && !came.maybeBefore(o.at) && (wait == nil || o.idx < wait.idx) {
			wait = &s.open[i]
		}
	}
	if wait != nil {
		return waiting(c.id, *wait)
	}
	if s.last.at.IsZero() || slices.ContainsFunc(s.open, func(o step) bool { return o.at.IsZero() }) {
		return unknown(unknownShape)
	}
	for _, o := range s.open {
		switch {
		case !o.known():
			return unknownStatus(o)
		case came.before(o.at):
			return unknown(unknownOlder)
		case came.maybeBefore(o.at):
			return unknown(unknownWhose)
		}
	}
	switch {
	case slices.ContainsFunc(s.canceled, func(o step) bool { return o.said == 0 && o.idx == s.last.idx && !came.before(o.at) }):
		return unknown(unknownMarked)
	case len(s.open) > 0:
		return doing{activity: model.ActivityRunning, detail: detailBusy, since: since(s, came)}
	}
	return between(c, came, now)
}

// waiting is a step at status 9: a question or an approval by the tool it
// calls, or, where the step doesn't name one, only that it waits on you.
func waiting(id string, s step) doing {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s/%d", id, s.idx))
	d := doing{
		activity: model.ActivityNeedsYou, because: model.BecauseApproval, since: s.at,
		pending: model.Pending{ID: "r-" + hex.EncodeToString(sum[:6]), Kind: model.PendingApproval, Tool: s.tool, Since: s.at},
	}
	switch s.tool {
	case "":
		d.because, d.detail, d.pending = model.BecauseDialog, detailWaiting, model.Pending{}
	case toolQuestion:
		d.because, d.detail, d.pending.Kind = model.BecauseQuestion, detailQuestion, model.PendingQuestion
	default:
		d.detail = textutil.Clean("approve "+s.tool, maxDetail)
	}
	return d
}

// between is what a conversation with no unfinished step is doing: its turn is
// over, or agy is about to write its next step. The last step says which, but
// for a reply that calls a tool, whose step follows it by some milliseconds.
// The summaries say so of that one at once, and correct the rest once they have
// had time to follow.
func between(c conversation, came stay, now time.Time) doing {
	last := *c.steps.last
	over := doing{activity: model.ActivityNeedsYou, because: model.BecauseTurnDone, detail: detailTurnDone, since: last.at}
	goesOn, failed := false, last.failed()
	switch {
	case !last.known():
		return unknownStatus(last)
	case last.status == statusCanceled, last.status == statusInterrupted:
		over.detail = detailInterrupted
	case failed:
		over.because, over.detail = model.BecauseError, detailError
		if last.final {
			return over
		}
		goesOn = true // it tries again
	default:
		goesOn = last.kind != stepReply
	}
	if came.before(last.at) {
		// This agy has begun nothing yet.
		if goesOn && !failed {
			over.detail = detailInterrupted
		}
		return over
	}
	switch late := now.Sub(last.at) > summaryLag; {
	case c.row == nil:
		if late {
			return unknown(unknownUnlisted)
		}
	case c.row.status == summaryRunning, c.row.status == summaryBusy, c.row.status == summaryCanceling:
		goesOn = goesOn || late || last.kind == stepReply && last.status == statusDone
	case c.row.status != summaryIdle:
		return unknown(unknownWord)
	case late && goesOn:
		// It ended after the last step with none to say so, so nothing says when.
		over.since, goesOn = time.Time{}, false
	}
	switch {
	case !goesOn:
		return over
	case came.maybeBefore(last.at):
		return unknown(unknownWhose)
	case failed && now.Sub(last.at) > retryLag:
		return unknown(unknownRetry)
	}
	return doing{activity: model.ActivityRunning, detail: detailBusy, since: since(c.steps, came)}
}

// judgeAgent is judge for a subagent's conversation c, whose agent's agy has
// been in its own since came, and whether that is at work, or was, under this
// agy: one an earlier agy left says nothing of it.
func judgeAgent(c conversation, came stay, now time.Time) (d doing, its bool) {
	switch {
	case c.noSteps():
		// It is about to begin, if agy has listed it as at work since this agy came:
		// a killed one's row stays as it was.
		switch {
		case c.row == nil, c.row.status == summaryIdle:
			return doing{}, false
		case c.row.changed.IsZero():
			return unknown(unknownWhose), true
		case came.before(c.row.changed):
			return doing{}, false
		case came.maybeBefore(c.row.changed):
			return unknown(unknownWhose), true
		}
		return doing{activity: model.ActivityRunning, detail: detailBusy}, true
	case c.err == nil && !c.steps.last.at.IsZero() && came.before(c.steps.last.at):
		return doing{}, false
	}
	return judge(c, came, now), true
}

// noSteps reports whether c is known to have no step yet.
func (c conversation) noSteps() bool {
	return errors.Is(c.err, errNoDatabase) || c.err == nil && c.steps.last == nil
}

// leftWork reports whether something a finished turn of c started still runs: a
// command, where none of its subagents does.
func (c conversation) leftWork(came stay, now time.Time) bool {
	last := c.steps.last
	return c.row != nil && c.row.busy && last != nil && !came.maybeBefore(last.at) && now.Sub(last.at) > summaryLag
}

// since is when the turn that runs in s began: with its first step, or as the
// agy came where that is later.
func since(s steps, came stay) time.Time {
	at := s.last.at
	if s.turn != nil {
		at = s.turn.at
	}
	if came.before(at) {
		return came.after
	}
	return at
}

// unread is why a conversation's steps couldn't be read, in a run's words. It
// says nothing of err's own, which can name the conversation.
func unread(err error) string {
	switch {
	case errors.Is(err, errNoDatabase):
		return unknownMaking
	case errors.Is(err, node.ErrLocked):
		return unknownLocked
	case errors.Is(err, errFormat):
		return textutil.Clean("unknown: "+err.Error(), maxDetail)
	}
	return unknownRead
}
