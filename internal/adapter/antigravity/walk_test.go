package antigravity

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
)

// The walks go through the whole adapter: made-up agys come to conversations,
// ask, run, reply, go back, quit and are killed at random, while attn looks, fails
// to look and starts anew. What they do to a conversation's steps is what agy was
// seen to do (1.6.4):
//   - one that opens a conversation marks what is unfinished there canceled;
//   - each numbers its steps by its own memory of the conversation, and writes a new
//     step over whatever has that number. One that it changes keeps the type the row
//     has by then;
//   - going back deletes the steps from there on at once, whoever's they are;
//   - a reply that fails has status 7, and an error step after it. It tries again, and says
//     that it works until then. One that gives up, or fails for good, says that it is idle.
//
// What a subagent does is made up from what an agy does: it ends with the turn of an agy
// that quits or goes elsewhere, and stays as it is where that is killed.

var (
	walks     = flag.Int("agy.walks", 160, "how many random walks TestAtRandom makes")
	walkSeed  = flag.Uint64("agy.seed", 1, "the seed of TestAtRandom's walks")
	walkShown = flag.Int("agy.shown", 12, "how many of the walks that went wrong in one way TestAtRandom shows")
	walkLen   = flag.Int("agy.moves", 12, "how many moves each of TestAtRandom's walks has that isn't aimed")
)

// life is some agys on one home, and the attn that looks at them.
type life struct {
	w     *world
	agys  []*being
	talks map[string]*talk
	// changed is what agy's list says of each conversation not written out since
	// it changed, and listed what it last said.
	changed, listed map[string]row
	// subs are the subagents there have been.
	subs []*being
	// alone keeps an agy off a conversation another is on.
	alone bool
	// last is what each run said at the last look, by pid.
	last map[int]node.Run
	// passed are the limits that something attn said wrong was let pass by, and forged is
	// what it is taken to say of an agy instead, by name, in a test of the judge.
	passed map[string]bool
	forged map[byte]node.Run
	// had is what happened that is counted.
	had map[string]bool
	// waits are those that a look came to, and how each fared.
	waits map[wait]fate
	// partly says that the last look didn't read all the logs, wasPartly the same of the one
	// before, and looking that one goes on.
	partly, wasPartly, looking bool
	// named says that a look has read the log of one that names a conversation in the words
	// attn knows: until then one that names none can be anywhere.
	named bool
	// noFolder says that the last look couldn't read the log folder.
	noFolder bool
	// until is up to when the clock ran before it was set back.
	until time.Time
}

// wait is a step that waited, and since when.
type wait struct {
	step  *deed
	since time.Time
}

// fate is how a wait fared at the worst look at it. hidden says that no card showed it, and by is
// the limit that lets that pass, "" for none, which is worst; misplaced that only the card of
// another on its conversation did, which had none of its own.
type fate struct {
	hidden, misplaced bool
	by                string
}

// being is an agy: what it does, and what of it attn can know.
type being struct {
	name byte
	p    *proc
	// on is the conversation it has open, or is started with and hasn't opened,
	// and came is when it came to it.
	on           string
	came         time.Time
	opened, gone bool
	// letGo says it has let go of its files and lives on, and listed that it was
	// killed and the process table has it still.
	letGo, listed bool
	// died is where it was killed, and again when its log last named the conversation it
	// was on already.
	died  string
	again time.Time
	// been are those it has left, the last one last, and dateless is when its log got a
	// line with no time.
	been     []string
	dateless time.Time
	// told is when a look last read its log, by the real clock.
	told time.Time
	// mute says its log doesn't tell attn which conversation it is on, and logCame when
	// one that was late came, zero for none. during says that it came to where it is as
	// this look went on.
	mute    bool
	logCame time.Time
	during  bool
	// coy says that it has said nothing yet in words attn knows, and stale that its log
	// names no conversation it begins, and it is on such a one.
	coy, stale bool
	// knows is the conversation as it remembers it.
	knows []*deed
	// at is the step it is at, nil at rest, and left are its commands that run on.
	at   *deed
	left []*deed
	// tried is when its last reply failed, by the real clock, while it is to try again.
	tried time.Time
	// subs are its subagents, and parent is the conversation of the agy whose subagent it
	// is, "" for an agy.
	subs   []*being
	parent string
	// visits are the others that have been where it is, since it came there.
	visits []*stop

	// The rest is what this attn has seen. older says that it began before that did,
	// looked that a look at its files has worked, last where it was then, locked that
	// it had the lock there, fails how many looks since haven't, missing that a look has
	// found it gone, nowMissing that the last did, and ended that two in a row have.
	// unlisted says that this look finds it so, though it is there,
	// wasUnlisted the same of the one before, wentBack that it has gone back since its
	// steps were last read, moved that it has come to where it is since the last look with
	// time for the logs, and unsure that this look can't tell what it does, though the
	// next may. fresh is what moved was at this look, and roams says that it was nowhere at the
	// one before. bare is 1 where the last look was the first without its lock, and 2 later.
	older, looked, locked                   bool
	missing, nowMissing, ended              bool
	unlisted, wasUnlisted, wentBack, unsure bool
	moved, fresh, roams                     bool
	last                                    string
	fails, bare                             int
	// hadLock says that it had a lock at the look before this one, and was is where that
	// found it.
	hadLock bool
	was     string
	// missedAt is when a look last missed it, and gap says that the last one had no time for
	// the logs as it had left where another was.
	missedAt time.Time
	gap      bool
	// nowhere says that this look found it with neither a lock nor a conversation's file,
	// and the one before with no lock either; showed that one has found such a file in it
	// since any found a lock; begins that attn is to take it to be on its way to the
	// conversation it was told to open; and logless that the last look at it that worked
	// found no log. adrift says that it found neither in one that had another's lock before.
	nowhere, showed, begins, logless, adrift bool
	// back says that this look is the first to work since one that failed.
	back bool
	// wrote is when it last wrote in its log, as this attn has read, and setBack says that
	// attn can tell by that that the clock was set back since b came: it was then written to
	// at an earlier time than before, or than b came by more than a log's times can be off.
	wrote   time.Time
	setBack bool
	// doubted says that attn couldn't know what it does at the last look.
	doubted bool
	// read is the newest reply of its own that attn has read, and owes what that has to
	// be later than, by the limit that says so, beside the end of each visit, for attn to
	// know what it does. until
	// is up to when the clock ran before it was set back, and before the same where that
	// was before it came.
	read, until, before time.Time
	owes                map[string]time.Time
}

// deed is a step as the agy whose it is knows it.
type deed struct {
	by              *being
	idx, kind, said int
	at              time.Time
	// waited is when it last came to wait, zero for never.
	waited time.Time
	// final marks an error after which it doesn't try again.
	final bool
}

// failed reports whether d is a reply that failed, or the error after one.
func (d *deed) failed() bool {
	return d.kind == stepError || d.kind == stepReply && d.said == statusError
}

// talk is a conversation's database: its rows, by place.
type talk struct {
	rows map[int]*line
	lock *being
	// had says that an agy has been there.
	had bool
}

// line is a row: its own type and status, and the step whose payload it has.
type line struct {
	kind, status int
	step         deed
}

// stop is the time another agy has a conversation open while one is on it: until left,
// zero while it does, and killed says that it was killed there, wrote being when it
// last wrote in its log. past says that the one visited has replied since. seen is the
// last look that found it there, and found the first that didn't any more.
type stop struct {
	who                      *being
	left, wrote, seen, found time.Time
	killed, past             bool
	// over is left by the real clock, and slipped when the last look before the one that
	// was killed there had missed it, zero for never.
	over, slipped time.Time
	// blind says that this attn had not looked at the one visited before it was over,
	// failed that a look at that one failed meanwhile, and spoke that it has replied there.
	blind, failed, spoke bool
	// lost says that a look at the other failed as it came, and the next found nothing open: attn
	// takes it to be where it was for that look, and for one more that fails.
	lost bool
}

// ended is when attn takes v to have been over, at the latest: now where it doesn't
// know, and zero where it knows nothing of v.
func (v *stop) ended(now time.Time) time.Time {
	end := v.left
	switch {
	case v.left.IsZero():
		return now
	case v.who.mute && v.seen.IsZero():
		return time.Time{}
	case v.who.mute && v.found.IsZero():
		return now
	case v.who.mute:
		return v.found
	case v.killed:
		if end = v.found; end.IsZero() {
			end = now
		}
		if last := v.wrote.Add(lastSteps); last.Before(end) {
			end = last
		}
	}
	return latest(end, v.seen)
}

// The limits: what attn can't know, or not yet, by any rule. Whether one holds follows from
// what the agys did and what the looks were given, never from what attn said.
const (
	noWord      = "no look found another there, and its log doesn't tell"
	failedThen  = "the look at another failed as it came, the next one found nothing open, and its log doesn't tell"
	noName      = "it has closed its conversation's file, and its log names none in words attn knows"
	noAgent     = "it was started with -p, which attn shows no card of"
	takenForIts = "one that no look found there, and whose log doesn't tell, replied in a doubt that another had left"
	killedThen  = "another was killed there within 5 s after it came"
	onlyTimes   = "another was there before the clock was set back, and attn has only the time"
	firstFailed = "the clock was set back, another was there, and the first look at it failed meanwhile"
	cameAsRead  = "the clock was set back, and another came during this look"
	overlooked  = "this look missed another there, or was the first at it and failed"
	noTime      = "a look had no time for the logs"
	andBack     = "another was there between two looks, and is back with a lock of its own, and this look had no time for the logs"
	wentUnseen  = "it has gone to another conversation, and its log doesn't tell"
	keptWord    = "this look missed it, so it says what it said"
	aboutToGet  = "it had the lock a look ago"
	gapCame     = "another went from where it is, as a look had no time for the logs"
	gapLeft     = "it went from where another then was, as a look had no time for the logs"
	datelessed  = "one that was there has a log that ends in a line with no time, and the first look at it failed"
	justBegan   = "another that began less than 5 s ago was there between two looks, and has no log yet, or one that doesn't tell"
	idleThen    = "another did nothing there for a minute before it was killed, or missed by this look, and by its log it was gone when the agent replied"
	unheard     = "another came and went between two looks, none of which found it alive, and this one couldn't read the log folder"
	backUnread  = "it is back on a conversation it has been on, had the lock of another a look ago, and this look couldn't read the log folder"
	leftAhead   = "another left a step before the clock was set back, and the time that it says has come since"
	leftRunning = "another left a command running before the clock was set back, and attn has only the time of both"
	slipped     = "a look missed another there, which was killed before the next, and it replied between the two"
	lateLog     = "a log has only just come, and attn can't tell how old what it says is"

	wentBackThen = "a step is gone, and another can have taken it"
	startedWith  = "another was started with the conversation, and no look at it worked"
	stillListed  = "another was killed there, and is listed still"
	listedAsCame = "one killed there was listed still, as the first look at it since it came failed"
	anywhere     = "another's log doesn't tell where it is"
	cantRead     = "no look at another worked"
	noList       = "the processes couldn't be listed"
	notOver      = "by its log another can have been there up to a minute after its last line, or to the look that found it gone"
	ownUndated   = "its own log got a line with no time, and the first two looks at it failed"
	ownWord      = "its own log doesn't tell where it is"
	ownLook      = "this look at it failed"
	noneAsked    = "the system didn't say whether one that has ended there lives"
	noSteps      = "its steps couldn't be read"
	oddDate      = "the clock was set back, and by its date what it does can be from before it came"

	othersError = "the clock was set back, and another's longer turn before that ended in an error"
	othersLast  = "the clock was set back, and another's longer turn before that ended in a reply"
	idledBy     = "another opened the conversation during this look, and by agy's list nothing runs there since"
	failedOdd   = "its last reply failed, by its date before it came, as the clock was set back"
	triedAgain  = "the clock was set back, and has come to the time of a failed reply again"
	othersSub   = "another left a subagent there that was at work, or was to try again"
	ownSub      = "a subagent of its own has been at the same step since before another had gone"
	subBefore   = "a subagent of its own is at a step that is by its date from before it came, as the clock was set back"
)

// mayHide are the limits by which a wait of the agent's can be hidden, or an approval shown that
// isn't one of its own. No other lets either pass.
var mayHide = []string{noWord, failedThen, noName, noAgent, takenForIts, killedThen, onlyTimes, cameAsRead, firstFailed, overlooked, andBack, unheard, backUnread, leftAhead, justBegan, wentUnseen, keptWord}

// mayBesides are the limits that let one graver kind pass each, and none of the others.
var mayBesides = map[string][]string{falseError: {othersError, failedOdd, idledBy}, hidesAWait: {subBefore}, hidesATry: {subBefore}, tooLong: {othersLast, triedAgain}}

// missed is the limit by which attn can't know of v, a visit to b, "" for none.
func (v *stop) missed(b *being) string {
	switch {
	case !v.slipped.IsZero() && slices.ContainsFunc(b.knows, func(d *deed) bool { return d.by == b && d.kind == stepReply && d.at.After(v.slipped) }):
		return slipped
	case v.blind && v.failed && !v.who.mute && !b.until.Before(b.came):
		return firstFailed // though it can have found the other there: it didn't know where b was
	case !v.seen.IsZero():
	case v.overlooked(b):
		return overlooked
	case v.who.mute && (!v.left.IsZero() || v.who.fails == 1 || v.who.adrift && v.who.fails == 0):
		if v.lost {
			return failedThen
		}
		return noWord
	case !v.who.mute && v.left.IsZero() && v.who.during && !b.until.Before(b.came):
		return cameAsRead
	case v.who.mute && v.who.begins:
		return justBegan
	case v.who.mute, v.left.IsZero():
	case v.killed && v.who.came.Before(b.came) && !v.wrote.Add(-lateSlack).After(b.came):
		return killedThen
	case v.blind && !b.until.Before(b.came):
		return onlyTimes
	}
	return ""
}

// overlooked reports whether this look can't have found v, a visit to b that lasts, by
// the processes or by a log: it missed that agy, or was the first at its files and failed,
// and its log has nothing from since b came. The next one knows.
func (v *stop) overlooked(b *being) bool {
	missed := v.who.unlisted || !v.who.looked && v.who.fails == 1
	return v.left.IsZero() && missed && (v.who.mute || !v.who.p.wrote.After(b.came))
}

// unheardOf reports whether nothing this look had tells of v, a visit that is over: it
// couldn't read the log folder, which the one before could, no look has found that agy alive, and
// each other that attn knows of has a lock of its own.
func (l *life) unheardOf(b *being, v *stop) bool {
	if !l.noFolder || l.wasPartly || !v.seen.IsZero() || v.left.IsZero() || !v.who.gone && !v.who.listed || v.who.looked || v.who.fails > 1 {
		return false
	}
	return !slices.ContainsFunc(l.agys, func(o *being) bool {
		listed := o.looked && !o.ended || !o.gone && o.fails > 0
		return o != b && o != v.who && listed && (o.gone || o.fails > 0 || !o.locked)
	})
}

// ahead reports whether another left a step unfinished where b is that by its date is from
// after b came, as the clock was set back since, and by now that time has come, and no doubt
// is left. b does nothing of its own, which would tell.
func (l *life) ahead(b *being, now time.Time) bool {
	return b.at == nil && !b.until.IsZero() && b.known(now) && slices.ContainsFunc(slices.Collect(maps.Values(l.talk(b.on).rows)), func(row *line) bool {
		d := row.step
		return d.by != b && (step{status: row.status}).unfinished() && d.at.After(b.came) && !d.at.After(b.until) && !d.at.After(now)
	})
}

// runsOn reports whether another left a command running where b is before the clock was set
// back, and was gone when this attn first looked at b, which has replied only since.
func (l *life) runsOn(b *being) bool {
	return b.at == nil && slices.ContainsFunc(b.visits, func(v *stop) bool {
		if !v.blind || !b.until.After(b.came) || v.found.IsZero() || !b.read.After(v.found) {
			return false
		}
		return slices.ContainsFunc(slices.Collect(maps.Values(l.talk(b.on).rows)), func(row *line) bool {
			return row.step.by == v.who && row.status == statusRunning && !row.step.at.After(b.until)
		})
	})
}

// known reports whether attn can know what b does: no other has been there, or b has
// replied since the last had gone, as far as attn can tell, and attn has read that.
func (b *being) known(now time.Time) bool {
	last, _ := b.owed()
	due := latest(last, b.before)
	for _, v := range b.visits {
		due = latest(due, v.ended(now))
	}
	return due.IsZero() || b.read.After(latest(due, b.until))
}

// untied reports whether attn has no log of b's that tells where it is: that is elsewhere, or
// in other words, or came only after the last look at b that worked.
func (b *being) untied() bool {
	return b.mute || b.coy || b.stale || (b.logless || b.unsaid()) && b.fails > 0
}

// unsaid reports whether it has no conversation, and is of a version whose log could name one
// in words that attn doesn't know: that it has none holds only as of the last look that worked.
func (b *being) unsaid() bool { return b.on == "" && b.p.other.names }

// predates reports whether d is by its date from before b came, as attn knows that: from its
// start, where its log doesn't tell, and where attn can't tell that the clock was set back.
func (b *being) predates(d *deed) bool {
	return !b.setBack && d.at.Before(b.came) || (b.mute || b.stale) && d.at.Before(b.p.Start)
}

// owe notes that by limit attn can't know what b does until b has replied after at.
func (b *being) owe(limit string, at time.Time) {
	if b.owes == nil {
		b.owes = map[string]time.Time{}
	}
	b.owes[limit] = latest(b.owes[limit], at)
}

// owed is the last that a reply of b's has to be later than, and by which limit.
func (b *being) owed() (last time.Time, limit string) {
	for _, by := range slices.Sorted(maps.Keys(b.owes)) {
		if at := b.owes[by]; at.After(last) {
			last, limit = at, by
		}
	}
	return last, limit
}

func (b *being) there() bool { return !b.gone && !b.letGo && !b.listed && b.on != "" }

// idle reports whether it is at its start screen, with no conversation yet.
func (b *being) idle() bool { return !b.gone && !b.letGo && !b.listed && b.on == "" }

func (b *being) waits() bool { return b.at != nil && b.at.said == statusWaiting }

// asks reports whether it waits for you, or a subagent of its.
func (b *being) asks() bool { return b.waits() || slices.ContainsFunc(b.subs, (*being).waits) }

// tries reports whether its last reply failed and it is to try again, and overdue whether
// that was so long ago at asOf, by the real clock, that nobody can tell any more.
func (b *being) tries() bool { return !b.tried.IsZero() }

func (b *being) overdue(asOf time.Time) bool { return b.tries() && asOf.Sub(b.tried) > retryLag }

// twice reports whether now, by the clock as it was set back, is no more than 3 minutes after
// a failed reply of its or of a subagent's from before that.
func (b *being) twice(now time.Time) bool {
	return slices.ContainsFunc(append(slices.Clone(b.subs), b), func(o *being) bool {
		if !o.tries() {
			return false
		}
		ago := now.Sub(o.knows[len(o.knows)-1].at)
		return !b.until.IsZero() && -summaryLag <= ago && ago <= retryLag
	})
}

// spoke is when it last replied itself, zero for never.
func (b *being) spoke() (at time.Time) {
	for _, d := range b.knows {
		if d.by == b && d.kind == stepReply {
			at = latest(at, d.at)
		}
	}
	return at
}

// erred is the error it is at rest after, nil for none.
func (b *being) erred() *deed {
	if n := len(b.knows); n > 0 && b.at == nil && !b.tries() && b.knows[n-1].failed() {
		return b.knows[n-1]
	}
	return nil
}

func newLife(w *world, alone bool) *life {
	if strings.ContainsAny(w.home, "?#") {
		w.t.Fatalf("no steps can be read under %s", w.home)
	}
	l := &life{w: w, talks: map[string]*talk{}, changed: map[string]row{}, listed: map[string]row{}, alone: alone, last: map[int]node.Run{}, passed: map[string]bool{}, had: map[string]bool{}, waits: map[wait]fate{}}
	l.start(convA, true).p.redraws("")
	l.open(l.agys[0])
	return l
}

func (l *life) talk(id string) *talk {
	if l.talks[id] == nil {
		l.talks[id] = &talk{rows: map[int]*line{}}
	}
	return l.talks[id]
}

// others are the agys that have b's conversation open but b.
func (l *life) others(b *being) []*being {
	return slices.DeleteFunc(slices.Clone(l.agys), func(o *being) bool { return o == b || !o.there() || !o.opened || o.on != b.on })
}

// start starts an agy with conversation id, which it doesn't open yet, "" for none.
func (l *life) start(id string, tty bool) *being {
	n := len(l.agys)
	p := l.w.agy(100*(n+1), "--conversation", id)
	if id == "" {
		p.argv = p.argv[:1]
	}
	if !tty {
		p.argv, p.TTY = append(p.argv, "-p", "go on"), ""
	}
	b := &being{name: byte('a' + n), p: p, on: id}
	l.agys = append(l.agys, b)
	return b
}

// open has b open the conversation it is on, more than a second after what was done
// there last: agy's steps don't say which of two agys one from closer by is of.
func (l *life) open(b *being) {
	l.w.pass(openSlack + 100*time.Millisecond)
	t := l.talk(b.on)
	b.opened, b.came, b.knows, b.at, b.left, b.moved, b.during = true, l.w.now, nil, nil, nil, true, l.looking
	if t.had {
		b.before = l.until // by the clock those before it can have been there until then
	}
	t.had = true
	for _, idx := range slices.Sorted(maps.Keys(t.rows)) {
		row := t.rows[idx]
		if (step{status: row.status}).unfinished() {
			row.status = statusCanceled
		}
		known := row.step
		b.knows = append(b.knows, &known)
	}
	for _, o := range l.others(b) {
		o.visits, b.visits = append(o.visits, &stop{who: b}), append(b.visits, &stop{who: o})
	}
	if t.lock == nil {
		t.lock = b
		b.p.holds(b.on)
	} else {
		b.p.reopens()
		b.p.opens(b.on).shows(b.on)
	}
	begun := strings.HasPrefix(b.on, begunHere)
	if !begun {
		b.p.redraws(b.on)
	}
	b.coy, b.stale, b.setBack = false, begun && b.p.other.names, false
	l.change(b)
}

// leave has b leave its conversation, which it does no more with, and returns the
// visits that ends.
func (l *life) leave(b *being) (over []*stop) {
	if b.on == "" {
		return nil
	}
	for _, o := range l.agys {
		for _, v := range o.visits {
			if v.left.IsZero() && (o == b || v.who == b) {
				v.left, v.over, v.wrote, v.blind = l.w.now, l.w.real(), v.who.p.wrote, !o.looked
				over = append(over, v)
			}
		}
	}
	if t := l.talk(b.on); t.lock == b {
		t.lock = nil
	}
	late := b.owes[lateLog]
	b.been = append(b.been, b.on)
	b.on, b.opened, b.visits, b.knows, b.at, b.left, b.tried, b.subs = "", false, nil, nil, nil, nil, time.Time{}, nil
	b.read, b.owes, b.before, b.doubted = time.Time{}, nil, time.Time{}, false
	if b.fails > 0 && !late.IsZero() { // where it was before, it can seem to be another
		b.owe(lateLog, late)
	}
	return over
}

// dismisses has b's subagents end, as b quits or goes elsewhere.
func (l *life) dismisses(b *being) {
	for _, sub := range b.subs {
		if sub.at != nil {
			l.turns(sub, sub.at, statusCanceled)
		}
		sub.at, sub.tried = nil, time.Time{}
		l.change(sub)
	}
}

// next is the place of b's next step.
func (b *being) next() int {
	if len(b.knows) == 0 {
		return 0
	}
	return b.knows[len(b.knows)-1].idx + 1
}

// writes has b write its step d.
func (l *life) writes(b *being, d *deed) {
	rows := l.talk(b.on).rows
	if rows[d.idx] == nil {
		rows[d.idx] = &line{kind: d.kind}
	}
	rows[d.idx].status, rows[d.idx].step = d.said, *d
	b.p.logs("step.go:1", "a step")
	for _, v := range b.visits {
		v.past = v.past || !v.left.IsZero() && d.kind == stepReply
		for _, o := range v.who.visits {
			o.spoke = o.spoke || o.who == b && o.left.IsZero() && d.kind == stepReply
		}
	}
}

func (l *life) adds(b *being, kind, status int) *deed {
	d := &deed{by: b, idx: b.next(), kind: kind}
	b.knows, b.tried = append(b.knows, d), time.Time{}
	delete(l.talk(b.on).rows, d.idx)
	l.turns(b, d, status)
	return d
}

// turns has d, a step of b's, become status.
func (l *life) turns(b *being, d *deed, status int) {
	if d.said, d.at = status, l.w.now; status == statusWaiting {
		d.waited = d.at
	}
	l.writes(b, d)
	l.w.pass(5 * time.Millisecond)
}

// save writes out what has changed since the last time: conversations' steps, and
// what agy's list says of them.
func (l *life) save() {
	for _, id := range slices.Sorted(maps.Keys(l.changed)) {
		var steps []written
		for idx, row := range l.talk(id).rows {
			s := at(row.step.at, idx, row.step.kind, row.step.said)
			if s.kind == stepTool {
				s = s.calls("run_command")
			}
			s.final = row.step.final
			if s.at != row.step.waited {
				s.waited = row.step.waited
			}
			s.raw, s.kind, s.status = s.payload(), row.kind, row.status
			steps = append(steps, s)
		}
		l.w.steps(id, steps...)
		if was, ok := l.listed[id]; !ok || was != l.changed[id] {
			l.w.summary(id, l.changed[id])
		}
		l.listed[id] = l.changed[id]
	}
	clear(l.changed)
}

// change notes that b's conversation has changed, by b.
func (l *life) change(b *being) {
	r := row{busy: b.at != nil || b.tries() || len(b.left) > 0, parent: b.parent}
	if b.at != nil || b.tries() {
		r.status = summaryRunning
	}
	l.changed[b.on] = r
}

// The moves there are, attn's, an agy's and those by which one comes. A walk has
// all of the first of each and some of the rest, so that a long order of a few of
// them comes up too. An agy's begin with its name, and are of five sorts: what it
// does in a turn, to go back, to leave the conversation, the odd ones, and to open the
// one it was started with.
var (
	attnsMoves = [2][]string{
		{"look", "look", "look soon"},
		{"look late", "look minutes later", "look minutes later", "attn restarts", "look, with no list", "look, with no steps", "look, none can be asked for", "look, with no time for the logs", "look, the logs can't be read", "look after a sleep", "attn's clock is set back"},
	}
	agysMoves = [5][2][]string{
		{{"asks", "runs", "replies", "asks past it"}, {"fails", "fails", "fails with no reply", "gives up", "fails for good", "starts a subagent", itsSub + "fails", itsSub + "asks next", itsSub + "goes on", itsSub + "gives up", itsSub + "fails for good", "goes on", "asks next", "is answered", "stops", "leaves it", "'s command ends", "cancels many"}},
		{{"goes back"}, {"goes back far"}},
		{{"ends", "goes to A", "goes to B"}, {"clears", "clears and keeps the file", "lets go", "is killed but listed"}},
		{{cantBeRead}, {"is reaped", "closes the file", "names it again", "logs a line with no time", isMissed, logComes}},
		{{"opens"}, {"opens as attn looks"}},
	}
	newMoves = [2][]string{{"comes to A", "comes to B", "starts on A", "starts"}, {"starts" + renames, "starts" + redrawsNew, "starts" + reworded, "starts" + elsewhere, "comes to A" + renames, "comes to A" + redrawsNew, "prints on A", startsInALook, "comes to A" + goingOn, "comes to A" + reworded, "comes to A" + elsewhere, "comes to B" + elsewhere, "starts on B" + elsewhere, "starts on B" + late, "starts on B" + reworded}}
)

const (
	cantBeRead    = "can't be read as attn looks"
	isMissed      = "is missed as attn looks"
	startsInALook = "starts on A as attn looks"
	// Ways to come: told to go on with its last conversation, and with a log that
	// doesn't tell attn where it is.
	goingOn   = ", its last"
	reworded  = ", its log in other words"
	elsewhere = ", its log elsewhere"
	late      = ", its log late"
	logComes  = "'s log comes"
	// itsSub begins what its newest subagent does.
	itsSub = "'s subagent "
	// With one of the two lines that name a conversation in other words, or with both but
	// where it has none.
	renames    = ", its naming line in other words"
	redrawsNew = ", its redraw line in other words"
	idlesOnly  = ", naming none in the words there were"

	// begunHere begins the id of each conversation that one begins in a walk.
	begunHere = "000000ff-"
	// subHere the same of each subagent's.
	subHere = "000000fe-"
)

// What is counted: whether the walks come to what an agy can do before attn has a word of it.
const (
	seenBeginning = "a look found one that had only just begun, and nowhere yet"
	wentSilent    = "one went on to another's conversation within 5 s of its start, its log elsewhere"
	wentLate      = "one went on to another's conversation within 5 s of its start, its log late"
)

// mix is the moves one walk is made of, and what comes next in it: a move of
// attn's, an agy's or a new one's, asked for until one can happen.
type mix struct {
	*rand.Rand
	attns, news       []string
	agys              [len(agysMoves)][]string
	next, tries, done int
	// looks is how many moves of 20 are attn's, and most how many agys there are at
	// once.
	looks, most int
	// unread is the agy whose files can't be read for some looks on end, 0 for none.
	unread byte
}

func newMix(r *rand.Rand) *mix {
	some := func(from [2][]string) []string {
		return append(slices.DeleteFunc(slices.Clone(from[1]), func(string) bool { return r.IntN(3) > 0 }), from[0]...)
	}
	m := &mix{Rand: r, attns: some(attnsMoves), news: some(newMoves), done: -1, looks: 3 + r.IntN(6), most: 2 + r.IntN(2)}
	for i, sort := range agysMoves {
		m.agys[i] = some(sort)
	}
	return m
}

func (m *mix) of(from ...string) string { return from[m.IntN(len(from))] }

// some is a move that may be possible, done of m's having happened.
func (l *life) some(m *mix, done int) string {
	if m.tries++; done != m.done || m.tries > 30 {
		m.next, m.tries, m.done = m.IntN(20), 0, done
	}
	there := slices.DeleteFunc(slices.Clone(l.agys), func(b *being) bool { return b.gone })
	switch {
	case m.next < m.looks:
		if m.unread != 0 && m.IntN(4) == 0 {
			m.unread = 0
		}
		if move := m.of(m.attns...); m.unread == 0 || !strings.HasPrefix(move, "look") {
			return move
		}
		return string(rune(m.unread)) + " " + cantBeRead
	case len(there) == 0 || m.next < m.looks+3 && len(there) < m.most:
		b := byte('a' + len(l.agys))
		if m.IntN(4) == 0 {
			m.unread = b
		}
		return string(rune(b)) + " " + m.of(m.news...)
	}
	b := there[m.IntN(len(there))]
	if b.waits() && m.IntN(4) > 0 { // you take your time
		b = there[m.IntN(len(there))]
	}
	sorts := []int{0, 0, 0, 0, 0, 1, 2, 3}
	if !b.there() || !b.opened {
		sorts = []int{2, 3, 4}
	}
	what := m.of(m.agys[sorts[m.IntN(len(sorts))]]...)
	if what == cantBeRead {
		m.unread = b.name
	}
	return strings.Replace(string(rune(b.name))+" "+what, " '", "'", 1)
}

// visits are the moves of a walk aimed at what one agy can do to another: the first
// asks, runs a command or rests, while another comes to its conversation, does
// something there and leaves, or two do, in turn or one during the other's visit. For
// a time no look at one of them works, and now and then something odd happens too.
func visits(r *rand.Rand) []string {
	of := func(from ...string) string { return from[r.IntN(len(from))] }
	type event struct {
		at   float64
		move string
	}
	type span struct{ from, to float64 }
	var events []event
	unread := map[byte]span{}
	// does has the agy called name make moves, in order, in the time when.
	does := func(name byte, when span, moves ...string) {
		at := make([]float64, len(moves))
		for i := range at {
			at[i] = when.from + (when.to-when.from)*r.Float64()
		}
		slices.Sort(at)
		for i, move := range moves {
			if !strings.HasPrefix(move, "look") && !strings.HasPrefix(move, "attn") {
				move = string(rune(name)) + " " + move
			}
			events = append(events, event{at[i], move})
		}
	}
	deed := func() string {
		return of("goes back", "goes back", "goes back", "replies", "replies", "replies", "asks", "asks", "runs", "cancels many")
	}
	// visit is one of b's, which comes in one of ways and does something in each of
	// the times.
	ways := [][]string{{startsInALook, "opens"}, {"comes to A"}, {"comes to B", "look", "goes to A"}, {"starts on A", "opens"}, {"prints on A"}, {"starts", "look", "goes to A"}}
	visit := func(b byte, when span, ways [][]string, deeds ...span) {
		comes := slices.Clone(ways[r.IntN(len(ways))])
		if way := comes[0]; r.IntN(6) == 0 && way == "comes to A" {
			comes[0] += of(goingOn, reworded, elsewhere, renames, redrawsNew)
		} else if r.IntN(6) == 0 && way == "comes to B" {
			comes[0] += elsewhere
		} else if r.IntN(3) == 0 && way == "starts" {
			comes[0] += of(renames, renames, redrawsNew, redrawsNew, reworded, elsewhere)
		}
		n := len(comes) - 1
		does(b, span{when.from, when.from}, comes[:max(n, 1)]...)
		does(b, span{when.from + .02, when.from + .02}, comes[max(n, 1):]...)
		leaves := of("ends", "ends", "lets go", "goes to B", "clears", "is killed but listed")
		for _, in := range deeds {
			does(b, in, deed())
			if last := events[len(events)-1].move[2:]; last == "asks" || last == "runs" {
				if r.IntN(2) == 0 {
					does(b, span{in.to, in.to}, "asks past it")
				}
				leaves = of("ends", "lets go", "lets go", "is killed but listed")
			}
		}
		if r.IntN(8) > 0 {
			does(b, span{when.to, when.to}, leaves)
		}
	}

	own := [][]string{{"asks"}, {"asks"}, {"asks"}, {"runs", "asks past it"}, {"replies"}, {"replies", "asks"}, {}}
	does('a', span{0, []float64{.2, .2, .8}[r.IntN(3)]}, own[r.IntN(len(own))]...)
	looks := r.IntN(4) // of 4 moves are followed by one
	switch r.IntN(8) {
	case 0, 1:
		visit('b', span{.2, .9}, ways, span{.3, .8}, span{.3, .8})
		unread['b'] = span{.21, .9}
	case 2, 3, 4: // in turn, the second at times as a look learns of the first
		visit('b', span{.2, .5}, ways, span{.3, .5})
		visit('c', span{.5, .9}, ways[:1+r.IntN(len(ways))], span{.6, .9}, span{.6, .9})
		does('c', span{.6, .9}, "look")
		unread['c'] = span{.51, .9}
		looks *= r.IntN(2)
	default: // the second while the first is there, which attn at times saw elsewhere
		visit('b', span{.2, .9}, ways[r.IntN(3):3], span{.3, .5}, span{.8, .9})
		visit('c', span{.5, .6}, ways)
		does('c', span{.55, .55}, "look")
		does('c', span{.7, .7}, "look")
		unread['b'] = span{.21, .9}
	}
	switch at := r.Float64(); r.IntN(8) {
	case 0, 1:
		unread = map[byte]span{'a': {at, at + .4}}
	case 2:
		clear(unread)
	}
	for range max(0, r.IntN(6)-3) { // and at times something odd
		switch when := (span{r.Float64(), 1}); r.IntN(4) {
		case 0:
			does('b', when, "logs a line with no time")
		case 1:
			does('a', when, "names it again")
		default:
			does('a', when, of("attn restarts", "look after a sleep", "attn's clock is set back", "look, with no list", "look, with no time for the logs", "look, the logs can't be read"))
		}
	}
	does('a', span{1, 1}, "look")

	slices.SortStableFunc(events, func(a, b event) int { return cmp.Compare(a.at, b.at) })
	var moves []string
	for _, e := range events {
		if e.move != "look" {
			moves = append(moves, e.move)
			if r.IntN(4) >= looks {
				continue
			}
		}
		look := of("look", "look", "look soon")
		for _, name := range slices.Sorted(maps.Keys(unread)) {
			if when := unread[name]; when.from < e.at && e.at < when.to {
				if look = string(rune(name)) + " " + cantBeRead; r.IntN(8) == 0 {
					look = string(rune(name)) + " " + isMissed
				}
			}
		}
		moves = append(moves, look)
	}
	return moves
}

// do has move happen, and reports whether it can. wrong is what attn then says
// that it must not, if move is a look.
func (l *life) do(move string) (can bool, wrong string) {
	if strings.HasPrefix(move, "look") || strings.HasPrefix(move, "attn") {
		return true, l.attn(move, nil)
	}
	name, what := move[0], strings.TrimSpace(move[1:])
	if what == startsInALook {
		if int(name-'a') != len(l.agys) || l.alone && len(l.agys) > 0 {
			return false, ""
		}
		l.w.onListed = func() {
			l.w.pass(5 * time.Millisecond)
			l.start(convA, true).p.redraws("")
			l.w.pass(5 * time.Millisecond)
		}
		return true, l.attn("look", nil)
	}
	if slices.Contains(newMoves[0], what) || slices.Contains(newMoves[1], what) || strings.HasSuffix(what, idlesOnly) {
		what, how, _ := strings.Cut(what, ",")
		id := convA
		switch {
		case what == "starts":
			id = ""
		case strings.HasSuffix(what, "B"):
			id = convB
		}
		if int(name-'a') != len(l.agys) || l.alone && slices.ContainsFunc(l.agys, func(o *being) bool { return o.there() && o.on == id }) {
			return false, ""
		}
		b := l.start(id, !strings.HasPrefix(what, "prints"))
		switch "," + how {
		case goingOn:
			b.p.argv = []string{"agy", "-c"}
		case reworded, elsewhere:
			b.mute = true
			b.p.saysNothing(","+how == elsewhere)
		case late:
			b.mute = true
			b.p.logsLate()
		case renames:
			b.p.rewords(true, false, false)
			b.coy = id != "" // for one told to open one, having none so far says nothing
		case redrawsNew:
			b.p.rewords(false, true, true)
			b.coy = true
		case idlesOnly:
			b.p.rewords(true, true, false)
			b.mute = true
		}
		b.p.redraws("")
		if !strings.HasPrefix(what, "starts") {
			l.w.pass(50 * time.Millisecond)
			l.open(b)
		}
		return true, ""
	}
	if int(name-'a') >= len(l.agys) {
		return false, ""
	}
	b := l.agys[name-'a']
	switch what {
	case cantBeRead:
		if b.gone || b.listed {
			return false, ""
		}
		b.p.openErr = errors.New("made up")
		wrong = l.attn("look", b)
		b.p.openErr = nil
		return true, wrong
	case isMissed:
		if b.gone || b.listed || !b.looked || b.wasUnlisted {
			return false, ""
		}
		delete(l.w.procs, b.p.PID)
		b.unlisted = true
		wrong = l.attn("look", nil)
		b.unlisted, l.w.procs[b.p.PID], b.missedAt = false, b.p, l.w.now
		return true, wrong
	case "opens as attn looks":
		if !b.there() || b.opened {
			return false, ""
		}
		l.w.onRead = func() {
			l.open(b)
			l.save()
		}
		wrong = l.attn("look", nil)
		if do := l.w.onRead; do != nil { // it read nothing
			l.w.onRead = nil
			do()
		}
		return true, wrong
	}
	if sub, ok := strings.CutPrefix(what, itsSub); ok {
		if len(b.subs) == 0 || !l.acts(b.subs[len(b.subs)-1], sub) {
			return false, ""
		}
		l.change(b.subs[len(b.subs)-1])
		return true, ""
	}
	if can = l.acts(b, what); can && b.there() && b.opened {
		l.change(b)
	}
	return can, ""
}

// acts has b do what, and reports whether it can.
func (l *life) acts(b *being, what string) bool {
	rest, running := b.there() && b.opened && b.at == nil && !b.tries(), b.there() && b.at != nil && b.at.said == statusRunning
	l.w.pass(400 * time.Millisecond)
	switch what {
	case "opens":
		if !b.there() || b.opened {
			return false
		}
		l.open(b)
	case "asks", "runs", "replies", "cancels many":
		if !rest {
			return false
		}
		l.adds(b, stepPrompt, statusDone)
		switch what {
		case "asks":
			b.at = l.adds(b, stepTool, statusWaiting)
		case "runs":
			b.at = l.adds(b, stepTool, statusRunning)
		case "cancels many":
			for range 64 {
				l.adds(b, stepTool, statusCanceled)
			}
			l.adds(b, stepReply, statusDone)
		default:
			l.adds(b, stepReply, statusDone)
		}
	case "fails", "fails with no reply", "fails for good":
		switch {
		case rest:
			l.adds(b, stepPrompt, statusDone)
		case b.at != nil:
			l.turns(b, b.at, statusDone)
			b.at = nil
		case !b.tries():
			return false
		}
		if what == "fails" {
			l.adds(b, stepReply, statusError)
		}
		d := l.adds(b, stepError, statusDone)
		if d.final = what == "fails for good"; d.final {
			l.writes(b, d)
			break
		}
		b.tried = l.w.real()
	case "gives up":
		if !b.tries() {
			return false
		}
		b.tried = time.Time{}
	case "starts a subagent":
		if !rest || slices.ContainsFunc(b.subs, func(sub *being) bool { return sub.at != nil || sub.tries() }) {
			return false
		}
		for _, kind := range []int{stepPrompt, stepTool, stepReply} {
			l.adds(b, kind, statusDone)
		}
		sub := &being{name: b.name, p: b.p, on: fmt.Sprintf(subHere+"0000-4000-8000-%012d", len(l.subs)), parent: b.on, opened: true, came: l.w.now}
		b.subs, l.subs = append(b.subs, sub), append(l.subs, sub)
		l.adds(sub, stepSystem, statusDone)
		sub.at = l.adds(sub, stepTool, statusRunning)
		l.change(sub)
	case "asks next", "goes on", "stops":
		if b.tries() && what != "stops" {
			if what == "goes on" {
				l.adds(b, stepReply, statusDone)
			} else {
				b.at = l.adds(b, stepTool, statusWaiting)
			}
			break
		}
		if b.at == nil {
			return false
		}
		if what == "stops" {
			l.turns(b, b.at, statusCanceled)
			b.at = nil
			break
		}
		l.turns(b, b.at, statusDone)
		if b.at = nil; what == "goes on" {
			l.adds(b, stepReply, statusDone)
		} else {
			b.at = l.adds(b, stepTool, statusWaiting)
		}
	case "is answered":
		if !b.waits() {
			return false
		}
		l.turns(b, b.at, statusRunning)
	case "asks past it", "leaves it":
		if !running {
			return false
		}
		b.left, b.at = append(b.left, b.at), nil
		if what == "leaves it" {
			l.adds(b, stepReply, statusDone)
		} else {
			b.at = l.adds(b, stepTool, statusWaiting)
		}
	case "'s command ends":
		if !b.there() || len(b.left) == 0 {
			return false
		}
		l.turns(b, b.left[0], statusDone)
		b.left = b.left[1:]
	case "goes back", "goes back far":
		prompts := slices.DeleteFunc(slices.Clone(b.knows), func(d *deed) bool { return d.kind != stepPrompt })
		if !rest || len(prompts) == 0 {
			return false
		}
		cut := prompts[len(prompts)-1].idx
		if what == "goes back far" {
			cut = prompts[0].idx
		}
		before := func(d *deed) bool { return d.idx >= cut }
		b.knows, b.left = slices.DeleteFunc(b.knows, before), slices.DeleteFunc(b.left, before)
		maps.DeleteFunc(l.talk(b.on).rows, func(idx int, _ *line) bool { return idx >= cut })
		b.p.logs("step.go:1", "back")
		b.wentBack = true
		if slices.ContainsFunc(l.agys, func(o *being) bool { return o != b && (o.mute || !o.looked) }) {
			// attn can't tell who took away what it waited at.
			b.owe(wentBackThen, l.w.now.Add(nextLook))
		}
	case "clears", "clears and keeps the file", "goes to A", "goes to B":
		id := map[string]string{"goes to A": convA, "goes to B": convB}[what]
		if id == "" {
			id = fmt.Sprintf(begunHere+"0000-4000-8000-%012d", len(l.talks))
		}
		if !rest && !b.idle() || b.idle() && what == "clears and keeps the file" || id == b.on || b.mute && what == "clears and keeps the file" || l.alone && slices.ContainsFunc(l.agys, func(o *being) bool { return o.there() && o.on == id }) {
			return false
		}
		l.dismisses(b)
		was, over := b.on, l.leave(b)
		b.on = id
		l.open(b)
		for _, v := range over { // which its log says as it opens the next
			v.left, v.over = l.w.now, l.w.real()
		}
		if b.p.log == "" && b.soon(l.w.now) && len(l.others(b)) > 0 {
			l.had[map[bool]string{true: wentLate, false: wentSilent}[b.p.to != ""]] = true
		}
		if what == "clears and keeps the file" {
			b.p.opens(was)
		}
	case "lets go":
		if !b.there() {
			return false
		}
		l.dismisses(b)
		l.leave(b)
		b.letGo = true
		b.p.reopens()
		b.p.ends()
	case "ends", "is killed but listed":
		if b.gone || b.listed || what != "ends" && b.letGo {
			return false
		}
		if !b.letGo {
			b.died = b.on
			for _, v := range l.leave(b) {
				if v.killed = v.who == b; v.killed && b.wasUnlisted {
					v.slipped = b.missedAt
				}
			}
		}
		if b.gone = what == "ends"; b.gone {
			l.w.end(b.p.PID)
			break
		}
		b.listed = true
		b.p.openErr, b.p.argsErr = platform.ErrNoProcess, platform.ErrNoProcess
	case "is reaped":
		if !b.listed || b.gone {
			return false
		}
		b.gone = true
		l.w.end(b.p.PID)
	case "closes the file":
		if !b.there() || !b.opened {
			return false
		}
		b.p.closes(stepsEnd)
	case "names it again":
		if !rest {
			return false
		}
		b.p.shows(b.on)
		b.again = l.w.now
	case logComes:
		if b.p.to == "" || b.gone || b.listed {
			return false
		}
		b.p.logComes()
		b.logCame = l.w.now
	case "logs a line with no time":
		if !b.there() || !b.opened || b.p.log == "" {
			return false
		}
		l.w.pass(zoneSlack + time.Second)
		l.w.write(b.p.log, "words with no time of their own\n")
		b.dateless, b.p.news = l.w.now, l.w.real()
	default:
		panic("no such move: " + what)
	}
	return true
}

// soon reports whether b began less than 5 s ago, told to open a conversation and no more,
// with no log yet, or told nothing. By the clock that is so of the last until that has come
// to its start again, once it is set back.
func (b *being) soon(now time.Time) bool {
	age := now.Sub(b.p.Start)
	return len(b.p.argv) == 3 && b.p.log == "" && age.Abs() < opensWithin || len(b.p.argv) == 1 && age < opensWithin
}

// nextLook is longer than any two looks are apart.
const nextLook = 3 * time.Hour

// attn is a move of attn's, at which the files of unread, if any, can't be read.
func (l *life) attn(move string, unread *being) (wrong string) {
	l.save()
	noSteps, silent, partly, noFolder := false, false, false, false
	switch move {
	case "attn restarts":
		l.w.pass(10 * time.Millisecond) // that one starts in the very instant an agy does isn't looked at
		l.w.restart()
		clear(l.last)
		for _, b := range l.agys {
			l.named = false
			b.older, b.looked, b.locked, b.missing, b.last, b.fails = true, false, false, b.gone, "", 0
			b.read, b.owes, b.told, b.showed, b.doubted = time.Time{}, nil, time.Time{}, false, false
			b.wrote, b.setBack = time.Time{}, false
			for _, v := range b.visits {
				v.seen, v.found, v.blind, v.failed = time.Time{}, time.Time{}, !v.left.IsZero(), false
			}
		}
		return ""
	case "attn's clock is set back":
		for _, b := range l.agys {
			b.until = latest(b.until, l.w.now)
		}
		l.until = latest(l.until, l.w.now)
		l.w.setBack(10 * time.Minute)
		return ""
	case "look soon":
		l.w.pass(250 * time.Millisecond)
	case "look late":
		l.w.pass(15 * time.Second)
	case "look minutes later": // two of them are longer than a try takes
		l.w.pass(100 * time.Second)
	case "look after a sleep":
		l.w.pass(2 * time.Hour)
	default:
		l.w.pass(2 * time.Second)
	}
	switch move {
	case "look, with no list":
		l.w.listErr = errors.New("made up")
		defer func() { l.w.listErr = nil }()
	case "look, none can be asked for":
		silent, l.w.infoErr = true, errors.New("made up")
		defer func() { l.w.infoErr = nil }()
	case "look, with no time for the logs":
		was := l.w.a.cfg.searchLimit
		partly, l.w.a.cfg.searchLimit = true, -1
		defer func() { l.w.a.cfg.searchLimit = was }()
		// Of those with news it reads the newest, whatever the time.
		var newest *being
		for _, b := range l.agys {
			if b.p.log != "" && b.p.news.After(b.told) && (newest == nil || b.p.log > newest.p.log) {
				newest = b
			}
		}
		if newest != nil {
			newest.told = l.w.real()
		}
	case "look, the logs can't be read":
		partly, noFolder = true, true
		back := l.w.noLogs()
		defer back()
	case "look, with no steps":
		noSteps = true
		l.rename("steps", "other")
		defer l.rename("other", "steps")
	}
	began, asOf, there, locked, open := l.w.now, l.w.real(), map[*being]bool{}, map[*being]bool{}, map[*being]bool{}
	for _, b := range l.agys {
		b.during, b.fresh = false, b.moved
		there[b], locked[b] = b.there() && b.opened, b.on != "" && l.talk(b.on).lock == b
		open[b] = slices.ContainsFunc(b.p.open, func(f platform.OpenFile) bool { return strings.HasSuffix(f.Path, stepsEnd) })
	}
	l.looking = true
	obs, err := l.w.a.Observe(l.w.t.Context())
	l.looking = false
	synctest.Wait()
	now := l.w.now
	if err != nil {
		for _, b := range l.agys {
			if !b.known(now) {
				b.owe(noList, now)
			}
		}
		return ""
	}
	for b := range there {
		if b.unlisted {
			continue
		}
		if b.gone || b.listed || b == unread {
			b.fails++
		} else {
			if b.bare = 0; !locked[b] && there[b] && b.last == b.on { // it can be about to have it again
				b.bare = map[bool]int{true: 1, false: 2}[b.locked]
			}
			b.roams = b.looked && b.nowhere
			b.adrift = !locked[b] && !open[b] && b.locked && b.last != b.on
			b.nowhere, b.showed, b.logless = !locked[b] && !open[b] && !b.locked, !locked[b] && (b.showed || open[b]), b.p.log == ""
			b.back = b.fails > 0
			b.looked, b.hadLock, b.locked, b.was, b.last, b.fails = true, b.locked, locked[b], b.last, "", 0
			if there[b] {
				b.last = b.on
			}
		}
		b.begins = b.soon(now) && (b.fails == 0 && b.nowhere && !b.showed && !b.older || b.fails > 0 && len(b.p.argv) == 1)
		if b.begins {
			l.had[seenBeginning] = true
		}
	}
	l.named = l.named || slices.ContainsFunc(l.agys, func(o *being) bool {
		return there[o] && o.looked && !o.mute && !o.coy && !o.p.other.names && !o.p.other.redraws && (!partly || o.told.Equal(asOf))
	})
	for _, o := range l.agys {
		if o.mute && !o.logCame.IsZero() && (!partly || o.told.Equal(asOf)) {
			o.mute = false
			for _, b := range l.agys {
				// Of its own, it is when it came that attn can't tell, and so who had left by then.
				after := b == o && slices.ContainsFunc(l.agys, func(x *being) bool { return x != o && slices.Contains(x.been, o.on) })
				if there[b] && (after || b == o && b.fails > 0 || slices.Contains(o.been, b.on)) {
					b.owe(lateLog, now)
				}
			}
		}
	}
	for _, b := range l.agys {
		if !there[b] {
			continue
		}
		untold := slices.ContainsFunc(l.agys, func(o *being) bool { return o != b && !o.missing && (o.mute || !o.looked) })
		if partly && !b.known(now) {
			b.owe(noTime, now)
		}
		if b.gap && !partly { // only now attn reads that it had left by then
			b.owe(gapLeft, now)
			b.gap = false
		}
		if partly && b.moved && len(b.been) > 0 && slices.ContainsFunc(l.agys, func(o *being) bool {
			if o != b && (o.gone || o.listed) && !o.ended && o.died == b.been[len(b.been)-1] {
				return true
			}
			return o != b && there[o] && (o.on == b.been[len(b.been)-1] || o.on == b.was && b.fails == 0 || o.moved && slices.Contains(o.been, b.been[len(b.been)-1]))
		}) {
			b.owe(gapLeft, now)
			b.gap = true
		}
		if partly && slices.ContainsFunc(l.agys, func(o *being) bool {
			was := o.was
			if was == "" && o.moved && len(o.been) > 0 { // no look at it has worked, but one at its log has
				was = o.been[len(o.been)-1]
			}
			return o != b && !o.gone && o.on != b.on && (o.fails == 0 && was == b.on || o.fails > 0 && o.last == b.on)
		}) {
			b.owe(gapCame, now)
		}
		if !b.looked && b.fails == 2 && b.dateless.After(b.came) {
			b.owe(ownUndated, now)
		}
		if b.wentBack && (partly || l.partly || untold) {
			b.owe(wentBackThen, now) // whose it is that is gone, it can't tell without the logs
		}
		b.wentBack, b.moved = b.wentBack && noSteps, b.moved && partly
		l.sees(b, there, now, silent, partly)
	}
	l.noFolder = noFolder
	if l.partly, l.wasPartly = partly, l.partly; !partly {
		for _, b := range l.agys {
			b.told = asOf
		}
	}
	for _, b := range l.agys {
		found := b.gone && !silent
		b.ended, b.missing, b.wasUnlisted = b.ended || found && b.nowMissing, b.missing || found, b.unlisted
		b.nowMissing = found
	}
	for _, b := range l.agys {
		if b.told.Equal(asOf) && b.fails == 0 && !b.mute && !b.stale {
			b.setBack, b.wrote = b.setBack || b.p.wrote.Before(b.wrote.Add(-openSlack)) || b.p.wrote.Before(b.came.Add(-clockSlack)), b.p.wrote
		}
	}
	if l.until.IsZero() && slices.ContainsFunc(slices.Collect(maps.Values(l.w.a.logs)), func(r logRead) bool { return !r.back.IsZero() }) {
		wrong = "is told that the clock was set back, which it never was"
	}
	runs := map[int]node.Run{}
	for _, r := range obs.Runs {
		runs[r.PID] = r
	}
	for _, b := range l.agys {
		if _, ok := runs[b.p.PID]; ok && there[b] {
			if f, forged := l.forged[b.name]; forged {
				runs[b.p.PID] = f
			}
		}
	}
	for _, b := range l.agys {
		// One with no card says nothing wrong, unless it waits.
		if r, ok := runs[b.p.PID]; there[b] && (ok || b.asks()) {
			says, limit := l.judges(b, r, began, now, noSteps)
			wrong = cmp.Or(wrong, says, l.follow(b, runs, limit))
		}
	}
	l.last = runs
	return wrong
}

// rename renames a table of each conversation's database.
func (l *life) rename(from, to string) {
	for name := range l.w.dbs {
		if name != summaries {
			l.w.exec(name, "ALTER TABLE "+from+" RENAME TO "+to)
		}
	}
}

// sees notes what a look, that ended at now, can have found of others where b is, there
// being those that were on a conversation as it began. silent says that it could ask after
// no process, and unread that not all the logs were read.
func (l *life) sees(b *being, there map[*being]bool, now time.Time, silent, unread bool) {
	known := b.known(now)
	for _, v := range b.visits {
		v.failed = v.failed || v.left.IsZero() && there[v.who] && b.fails > 0
		v.lost = v.lost || v.left.IsZero() && there[v.who] && v.who.adrift && v.who.back
		switch {
		case v.left.IsZero() && (!there[v.who] || v.who.during): // it has only just come
		case unread && v.killed && !v.who.mute: // attn finds that by its log
		case v.seen.IsZero() && (v.overlooked(b) || v.who.mute && (v.who.unlisted || !b.looked || v.who.adrift && v.who.fails < 2 || v.who.nowhere && v.who.fails < 2)):
		case v.left.IsZero() && (!v.who.mute || v.who.fails == 0 || v.who.last == b.on), v.killed && v.who.listed && v.who.looked && (!v.who.mute || v.who.last == b.on),
			!v.left.IsZero() && v.who.mute && !v.seen.IsZero() && !v.who.gone && v.who.fails > 0:
			v.seen = now
		case !v.left.IsZero() && v.found.IsZero() && (!v.who.gone || !silent):
			if v.who.mute && v.who.gone && !v.who.missing && !v.seen.IsZero() {
				v.seen = now // this look can just have missed it
				break
			}
			v.found = now
		}
	}
	b.unsure = !l.named && slices.ContainsFunc(l.agys, func(o *being) bool { return o != b && !o.gone && !o.opened && len(o.been) == 0 })
	for _, o := range l.agys {
		started := !o.looked && slices.Contains(o.p.argv, b.on)
		// While attn can't place o it ends no doubt, and one look can miss that o is there.
		visited := slices.ContainsFunc(b.visits, func(v *stop) bool { return v.who == o })
		if o.untied() && o.looked && (o.fails > 0 || o.unlisted) && (!o.gone || !o.ended) && (visited || b.doubted) {
			b.owe(anywhere, now)
		}
		if silent && o != b && o.gone && !o.ended && (visited || o.last == b.on || o.died == b.on || o.untied() && !o.locked) {
			b.owe(noneAsked, now)
		}
		switch {
		case o == b, o.gone && o.missing && (o.ended || o.looked):
		case o.stale && slices.Contains(o.been, b.on): // by its log it is there still
			b.owe(anywhere, now)
		case started && o.gone && !o.p.Start.Before(b.came): // it can have been there
			b.owe(startedWith, now)
		case o.listed && o.last == b.on && !o.locked, o.listed && o.last != b.on && o.died == b.on:
			b.owe(stillListed, now)
		case o.listed && o.last == b.on && b.looked && b.fails == 1 && b.last != b.on:
			b.owe(listedAsCame, now)
		case o.untied() && (!known || !o.gone && (!o.locked && !o.unsaid() || o.fails > 1) && (!o.begins || slices.Contains(o.p.argv, b.on) || o.p.Start.Before(l.w.a.began))):
			b.owe(anywhere, now)
		case o.untied() && o.roams && o.fresh && b.fresh: // it can have come by where b is
			b.owe(anywhere, now)
		case !o.looked && o.fails > 1: // it can be anywhere
			if b.unsure = true; !known || o.gone || o.unlisted {
				b.owe(cantRead, now)
			}
		case started && !o.gone && !known:
			b.owe(startedWith, now)
		case !o.looked && !o.gone && o.fails == 1 && !known: // while it can be anywhere it ends no doubt
			b.owe(cantRead, now)
		case !o.looked && o.fails > 0 && o.dateless.After(o.p.wrote) && slices.Contains(o.been, b.on):
			b.owe(datelessed, now)
		}
	}
	for limit, at := range b.owes {
		if at.After(now) {
			b.owes[limit] = now
		}
	}
	b.doubted = !b.known(now)
}

// judges is what r, of b, says that it must not, at a look from began to now, "" for
// nothing: what it says wrong, unless a limit lets that pass, which it notes and returns.
func (l *life) judges(b *being, r node.Run, began, now time.Time, unread bool) (wrong, limit string) {
	started := slices.ContainsFunc(l.agys, func(o *being) bool {
		return o != b && !o.gone && !o.looked && slices.Contains(o.p.argv, b.on)
	})
	there := slices.ContainsFunc(b.visits, func(v *stop) bool { return v.left.IsZero() })
	if l.talk(b.on).lock == b && !there && !started && !unread && !l.partly && !b.unlisted && b.fails < 2 {
		for _, row := range l.talk(b.on).rows {
			if d := row.step; d.by == b && d.kind == stepReply && !d.at.After(began) {
				b.read = latest(b.read, d.at)
			}
		}
	}
	wrong, limit = l.wrong(b, r, began, now, unread, started)
	if wrong != "" && limit == "" {
		limit = l.limit(b, r, now, unread, wrong)
	}
	for kind, words := range graver {
		switch {
		case !strings.HasPrefix(wrong, kind):
		case slices.Contains(mayHide, limit), slices.Contains(mayBesides[kind], limit):
			l.had[words+", let pass: "+limit] = true
		default:
			limit = ""
		}
	}
	if limit != "" {
		l.passed[limit] = true
		return "", limit
	}
	return wrong, ""
}

// follow notes how the waits of b fare at a look, limit being the one that lets pass that its
// card doesn't say so. runs is what attn shows: b can have no card at all. It returns what is
// wrong where neither a card nor a limit has a word of one.
func (l *life) follow(b *being, runs map[int]node.Run, limit string) (wrong string) {
	r, shown := runs[b.p.PID]
	hidden := !strings.HasPrefix(said(r), saysApproval) && (!shown || r.Activity != model.ActivityUnknown)
	misplaced := hidden && slices.ContainsFunc(l.agys, func(o *being) bool {
		r := runs[o.p.PID]
		return o != b && !o.asks() && r.Conversation.SessionID == b.on && strings.HasPrefix(said(r), saysApproval)
	})
	for _, of := range append([]*being{b}, b.subs...) {
		if !of.waits() {
			continue
		}
		at := wait{of.at, of.at.waited}
		switch was := l.waits[at]; {
		case misplaced:
			was.misplaced = true
			l.waits[at] = was
		case hidden && (!was.hidden || limit == ""):
			l.waits[at] = fate{hidden: true, by: limit}
		default:
			l.waits[at] = was
		}
		if hidden && limit == "" {
			wrong = hidesAWait + said(r)
		}
	}
	return wrong
}

// These are let pass only where nothing that the looks were given tells of another
// that was there, or of where it is itself.
const (
	hidesAWait    = "waits, and reads: "
	falseApproval = "doesn't wait, and reads: "
	falseError    = "hasn't failed, and reads: "
	hidesATry     = "is to try again, and reads: "
	tooLong       = "was to try again more than 3 minutes ago, and reads: "
)

// graver are those, and how each is counted where it is let pass.
var graver = map[string]string{
	hidesAWait: "a wait was hidden", falseApproval: "an approval was shown for nothing", falseError: "an error was shown for nothing",
	hidesATry: "a try was hidden", tooLong: "a try was shown for longer than 3 minutes",
}

// does is what b does at asOf, by the real clock, as attn would say it: that it can't know
// where a failed reply of its, or of a subagent's, was to be tried again long before.
func (b *being) does(asOf time.Time) string {
	switch {
	case b.asks():
		return saysApproval
	case b.erred() != nil:
		return saysFailed
	case b.overdue(asOf):
		return "unknown | " + unknownRetry
	case slices.ContainsFunc(b.subs, func(sub *being) bool { return sub.overdue(asOf) }):
		return "unknown | " + unknownAgent
	case b.at != nil, b.tries():
		return saysBusy
	case slices.ContainsFunc(b.subs, func(sub *being) bool { return sub.at != nil || sub.tries() }):
		return "running | " + detailBackground
	}
	return saysDone
}

// wrong is what r says wrong of b: anything but unknown while b hasn't replied since
// another was there, whatever attn saw of that; and anything but what b does once attn
// can know it. For unknown where it needn't be, limit is why it may.
func (l *life) wrong(b *being, r node.Run, began, now time.Time, unread, started bool) (wrong, limit string) {
	asOf := l.w.real()
	reads, is, locked := said(r), b.does(asOf), l.talk(b.on).lock == b
	isUnknown := r.Activity == model.ActivityUnknown
	// agy's list is given some seconds to say that it doesn't try again.
	settles := b.erred() != nil && !b.erred().final && now.Sub(b.erred().at) <= summaryLag
	untold := strings.HasPrefix(is, "unknown")
	overdue := slices.ContainsFunc(b.subs, func(sub *being) bool { return sub.overdue(asOf) })
	same := strings.HasPrefix(reads, is) || settles && overdue && reads == "unknown | "+unknownAgent || strings.HasPrefix(reads, b.does(asOf.Add(began.Sub(now)))) ||
		(len(b.left) > 0 || settles) && reads == saysBusy || untold && isUnknown
	shared := false
	for _, v := range b.visits {
		if !v.past && v.left.IsZero() && v.who.during {
			isUnknown = isUnknown || same // attn may have read b's steps before that
		} else if !v.past {
			shared = true
		}
	}
	// By its date this step can be from before b came.
	odd := func(d *deed) bool { return d != nil && (!d.at.After(b.until) || !d.at.After(b.again)) }
	newest := func(b *being) *deed {
		if len(b.knows) == 0 {
			return nil
		}
		return b.knows[len(b.knows)-1]
	}
	idle := r.Because == model.BecauseTurnDone
	switch {
	case (shared || !locked || b.last != b.on) && isUnknown:
		return "", ""
	case b.asks() && !strings.HasPrefix(reads, saysApproval) && !isUnknown:
		return hidesAWait + reads, ""
	case (b.tries() || slices.ContainsFunc(b.subs, (*being).tries)) && b.erred() == nil && idle:
		return hidesATry + reads, ""
	case untold && !same && r.Activity == model.ActivityRunning:
		return tooLong + reads, ""
	case r.Because == model.BecauseError && is != saysFailed:
		return falseError + reads, ""
	case !b.asks() && r.Because != "" && !idle && r.Because != model.BecauseError && !isUnknown:
		return falseApproval + reads, ""
	case shared, !locked, b.last != b.on:
		return "was with another and hasn't replied since, is: " + is + ", and reads: " + reads, ""
	case same:
		return "", ""
	}
	wrong = "attn can know, is: " + is + ", and reads: " + reads
	if !isUnknown {
		return wrong, ""
	}
	last, by := b.owed()
	switch {
	case !last.IsZero() && !b.read.After(latest(last, b.until)):
		return wrong, by
	case !b.known(now):
		return wrong, notOver
	case odd(b.at), slices.ContainsFunc(b.left, odd), b.until.After(now), (b.tries() || b.erred() != nil) && odd(newest(b)),
		slices.ContainsFunc(b.subs, func(sub *being) bool { return odd(newest(sub)) }):
		return wrong, oddDate
	case started:
		return wrong, startedWith
	case b.mute, b.stale:
		return wrong, ownWord
	case b.fails > 0:
		return wrong, ownLook
	case unread:
		return wrong, noSteps
	case b.unsure:
		return wrong, cantRead
	case l.partly:
		return wrong, noTime
	case l.strays(b):
		return wrong, othersSub
	case b.lingers(now):
		return wrong, ownSub
	case l.lastIsAnothers(b, true):
		return wrong, othersError
	}
	return wrong, ""
}

// limit is the limit that lets what r says wrong of b pass, "" for none.
func (l *life) limit(b *being, r node.Run, now time.Time, unread bool, wrong string) string {
	reads, is, locked := said(r), b.does(l.w.real()), l.talk(b.on).lock == b
	kept := reads == said(l.last[b.p.PID])
	missed, seen, spoke, idle := "", false, false, false
	for _, v := range b.visits {
		slept := v.left.IsZero() && v.who.unlisted && b.spoke().After(v.who.p.wrote.Add(lastSteps))
		if !v.past && !v.who.mute && (slept || v.killed && b.read.After(v.ended(now))) {
			idle = true
			continue
		}
		by := v.missed(b)
		if by == "" && l.partly && !l.wasPartly && v.seen.IsZero() && !v.left.IsZero() && v.who.locked && v.who.fails == 0 && v.who.told.Before(v.over) {
			by = andBack
		}
		if by == "" && l.unheardOf(b, v) {
			by = unheard
		}
		// A look that finds it nowhere says so, but for the first since one that failed. One
		// that misses it takes it to have gone.
		if by == noWord && v.who.nowhere && !v.who.back && v.who.fails == 0 && !v.who.gone && !v.who.unlisted {
			if by = ""; v.who.begins {
				by = justBegan
			}
		}
		// What one that attn can't know of left there stays, whatever b did since, and so
		// does the error that its longer turn ended in.
		stays := (v.killed || by == noWord) && slices.ContainsFunc(slices.Collect(maps.Values(l.talk(b.on).rows)), func(row *line) bool {
			return row.step.by == v.who && (step{status: row.status}).unfinished()
		})
		stays = stays || strings.HasPrefix(wrong, falseError) && l.erredLast(b.on) == v.who
		switch {
		case v.past && (by == "" || !stays), v.left.IsZero() && v.who.during && by == "":
		case by != "":
			missed, spoke = by, spoke || v.spoke
		default:
			seen = true
		}
	}
	switch {
	case b.p.TTY == "":
		return noAgent
	case strings.HasPrefix(wrong, falseError) && l.lastIsAnothers(b, true):
		return othersError
	case strings.HasPrefix(wrong, tooLong) && l.lastIsAnothers(b, false):
		return othersLast
	case strings.HasPrefix(wrong, tooLong) && b.twice(now):
		return triedAgain
	case strings.HasPrefix(wrong, falseError) && b.tries() && b.predates(b.knows[len(b.knows)-1]):
		return failedOdd
	case strings.HasPrefix(wrong, falseError) && b.tries() && slices.ContainsFunc(b.visits, func(v *stop) bool { return v.left.IsZero() && v.who.during }):
		return idledBy
	case reads == "running | "+detailBackground && l.strays(b) && !strings.HasPrefix(wrong, hidesAWait):
		return othersSub
	case (reads == saysDone || reads == saysFailed && b.erred() != nil) && !b.waits() && slices.ContainsFunc(b.subs, func(sub *being) bool { return b.predates(sub.knows[len(sub.knows)-1]) }):
		return subBefore
	case idle && missed == "" && !seen && strings.HasPrefix(reads, is):
		return idleThen
	case !strings.HasPrefix(wrong, hidesAWait) && l.ahead(b, now):
		return leftAhead
	case reads == saysBusy && l.runsOn(b):
		return leftRunning
	case (b.mute || b.stale) && (b.last != b.on || b.adrift && b.fails < 2):
		return wentUnseen
	case b.mute && b.p.log != "" && b.nowhere && b.fails < 2:
		return noName
	case l.noFolder && b.hadLock && !locked && b.fails == 0 && b.moved && slices.Contains(b.been, b.on):
		return backUnread
	case b.unlisted && kept:
		return keptWord
	case missed == noWord && seen && spoke && locked && b.last == b.on:
		return takenForIts
	case missed != "" && (!seen || spoke) && locked && b.last == b.on:
		return missed
	case !locked && b.bare == 1 && !seen && strings.HasPrefix(reads, is):
		return aboutToGet
	case slices.ContainsFunc(slices.Collect(maps.Keys(graver)), func(kind string) bool { return strings.HasPrefix(wrong, kind) }):
	case unread && kept:
		return keptWord
	case reads == saysBusy && l.lastIsAnothers(b, true):
		return othersError
	case (reads == saysBusy || reads == saysDone && is == saysFailed) && l.lastIsAnothers(b, false):
		return othersLast
	}
	return ""
}

// lastIsAnothers reports whether the last step where b is, or the last reply where another left
// that unfinished, is another's from before b replied last, one of a reply that failed or not, as
// failed says, and the clock was set back since: else b's own is known by its time.
func (l *life) lastIsAnothers(b *being, failed bool) bool {
	var last, reply *line
	for _, row := range l.talk(b.on).rows {
		if last == nil || row.step.idx > last.step.idx {
			last = row
		}
		if row.kind == stepReply && (reply == nil || row.step.idx > reply.step.idx) {
			reply = row
		}
	}
	if last != nil && reply != nil && last.step.by != b && (step{status: last.status}).unfinished() {
		last = reply
	}
	return last != nil && !last.step.at.After(b.until) && last.step.by != b && last.step.failed() == failed && latest(b.spoke(), b.read).After(last.step.at)
}

// erredLast is whose step the last one of the conversation id is, if that is an error, or a
// reply that failed.
func (l *life) erredLast(id string) *being {
	var last *line
	for _, row := range l.talk(id).rows {
		if last == nil || row.step.idx > last.step.idx {
			last = row
		}
	}
	if last == nil || !last.step.failed() {
		return nil
	}
	return last.step.by
}

// strays reports whether another left a subagent where b is that hadn't ended.
func (l *life) strays(b *being) bool {
	return slices.ContainsFunc(l.subs, func(sub *being) bool {
		return sub.parent == b.on && !slices.Contains(b.subs, sub) && (sub.at != nil || sub.tries())
	})
}

// lingers reports whether a subagent of b's is at a step from before another had gone.
func (b *being) lingers(now time.Time) bool {
	due, _ := b.owed()
	for _, v := range b.visits {
		due = latest(due, v.ended(now))
	}
	return slices.ContainsFunc(b.subs, func(sub *being) bool {
		return sub.at != nil && !sub.at.at.After(due)
	})
}

// play makes the moves next gives in w, emptied first, "" at the end, last being the
// one before if it could happen. It returns those that did, with how many of them it
// took to each thing attn said that it must not, and ends early at until.
func play(w *world, alone bool, until string, next func(l *life, last string) string) (moves []string, wrong map[string]int) {
	w.t.Helper()
	w.clear()
	wrong = map[string]int{}
	l := newLife(w, alone)
	for move := next(l, ""); move != "" && wrong[until] == 0; {
		can, says := l.do(move)
		if can {
			moves = append(moves, move)
		} else {
			move = ""
		}
		if says != "" && wrong[says] == 0 {
			wrong[says] = len(moves)
		}
		move = next(l, move)
	}
	return moves, wrong
}

// replay plays moves, but for those that can't happen, and reports whether they
// come to wrong.
func replay(w *world, moves []string, wrong string) (played []string, does bool) {
	i := -1
	played, says := play(w, false, wrong, func(*life, string) string {
		if i++; i < len(moves) {
			return moves[i]
		}
		return ""
	})
	return played, says[wrong] > 0
}

// shorter is the fewest of moves found that still come to wrong, with as few agys
// as that takes.
func shorter(w *world, moves []string, wrong string) []string {
	try := func(less []string) bool {
		played, does := replay(w, less, wrong)
		if !does || len(played) >= len(moves) {
			return false
		}
		moves = played
		return true
	}
	for again := true; again; {
		again = false
		for name := byte('b'); name <= 'z'; name++ {
			again = try(without(moves, name)) || again
		}
		for i := range slices.Backward(moves) {
			if i < len(moves) {
				again = try(slices.Delete(slices.Clone(moves), i, i+1)) || again
			}
		}
	}
	return moves
}

// without is moves without the agy called name, those that came later called by
// the name before theirs.
func without(moves []string, name byte) []string {
	out := make([]string, 0, len(moves))
	for _, move := range moves {
		switch ofAgy := move[1] == ' ' || move[1] == '\''; {
		case ofAgy && move[0] == name:
			continue
		case ofAgy && move[0] > name:
			move = string(rune(move[0]-1)) + move[1:]
		}
		out = append(out, move)
	}
	return out
}

// writtenOver are the moves of a walk in which the first replies in an earlier place
// than the second did, and goes on over that: an old reply is then the last there is.
// At the end one of them asks.
func writtenOver(r *rand.Rand) []string {
	of := func(from ...string) string { return from[r.IntN(len(from))] }
	moves := strings.Split(of("b starts on A as attn looks; b opens", "b comes to A", "b comes to B; look; b goes to A", "b starts on A; b opens"), "; ")
	add := func(more ...string) { moves = append(moves, more...) }
	for range 1 + r.IntN(3) {
		add("b replies")
	}
	add(of("a replies", "a replies", "a asks", "a runs"))
	if r.IntN(2) == 0 {
		add("b " + of("replies", "goes back", "asks", "runs"))
	}
	add("b "+of("clears", "goes to B", "lets go", "ends", "is killed but listed"), "look", "look")
	for range 1 + r.IntN(5) {
		add("a " + of("runs", "replies", "goes back", "asks", "goes on", "stops", "asks past it"))
		if r.IntN(3) > 0 {
			add(of("look", "look", "a "+cantBeRead, "b "+cantBeRead))
		}
	}
	switch r.IntN(4) {
	case 0:
		add("b goes to A", "b "+of("asks", "goes back", "replies"))
	case 1:
		add("c comes to A", "c "+of("asks", "goes back", "replies"), "c "+of("ends", "lets go", "clears"))
	}
	add("a asks", "a asks past it", "look", "look")
	return moves
}

// beginnings are the moves of a walk in which one is told to open a conversation of its
// own, most often with its log late or elsewhere, and goes on to the first's within 5 s,
// while attn looks often. At times yet another was there before.
func beginnings(r *rand.Rand) []string {
	of := func(from ...string) string { return from[r.IntN(len(from))] }
	var moves []string
	add := func(more ...string) { moves = append(moves, more...) }
	own := func() { add("a " + of("asks", "asks", "asks", "runs", "replies", "goes on")) }
	n := "b"
	if r.IntN(3) == 0 {
		n = "c"
		add("b comes to A"+of("", "", elsewhere), "b "+of("replies", "goes back", "asks"), "look", "b "+of("ends", "goes to B", "lets go"), "look")
	}
	looks := func() {
		if r.IntN(3) == 0 {
			add(of("look soon", "look soon", "look soon", "look", n+" "+cantBeRead, "look, with no time for the logs", "attn restarts"))
		}
	}
	if r.IntN(4) > 0 {
		own()
	}
	looks()
	how := of(elsewhere, elsewhere, late, late, late, reworded)
	add(n + " starts on B" + how)
	if looks(); r.IntN(4) == 0 {
		own()
	}
	add(n + " opens")
	looks()
	add(n + " goes to A")
	for range r.IntN(3) {
		looks()
		add(n + " " + of("goes back", "goes back", "replies", "asks", "runs"))
	}
	looks()
	add(n+" "+of("lets go", "lets go", "lets go", "goes to B", "clears", "ends", "is killed but listed"), of("look soon", "look soon", "look"))
	if how == late {
		moves = slices.Insert(moves, len(moves)-r.IntN(4), n+logComes)
	}
	for range r.IntN(4) {
		if own(); r.IntN(2) == 0 {
			add("look")
		}
	}
	add("look", "look")
	return moves
}

// failures are the moves of a walk in which replies fail, the first's, those of a second that
// comes and goes, or a subagent's, and are tried again, given up or not, as minutes pass.
func failures(r *rand.Rand) []string {
	of := func(from ...string) string { return from[r.IntN(len(from))] }
	var moves []string
	add := func(more ...string) { moves = append(moves, more...) }
	looks := func() {
		for range r.IntN(3) {
			add(of("look", "look", "look soon", "look late", "look minutes later", "look minutes later"))
		}
	}
	// fails has the agy called n, or its subagent, fail, and what comes of that.
	fails := func(n string) {
		of := func(from ...string) string { return n + of(from...) }
		if n += " "; r.IntN(4) == 0 {
			add(n + "starts a subagent")
			looks()
			n = strings.TrimSpace(n) + itsSub
		}
		for range 1 + r.IntN(3) {
			add(of("fails", "fails", "fails with no reply"))
			looks()
		}
		if r.IntN(2) == 0 {
			add(of("goes on", "goes on", "asks next", "gives up", "fails for good"))
			looks()
		}
	}
	if r.IntN(3) == 0 {
		fails("a")
	}
	for _, n := range []string{"b", "c"}[:r.IntN(3)] {
		add(strings.Split(of("? comes to A", "? comes to A", "? comes to B; look; ? goes to A", "? starts on A; ? opens", "? comes to A"+elsewhere), "; ")...)
		looks()
		if r.IntN(3) == 0 {
			add("a " + of("asks", "replies", "fails", "goes on"))
		}
		for range r.IntN(3) {
			add("? " + of("replies", "goes back", "asks", "runs"))
		}
		if r.IntN(3) > 0 {
			fails("?")
		}
		add("? " + of("ends", "ends", "lets go", "goes to B", "is killed but listed"))
		looks()
		for i := range moves {
			moves[i] = strings.ReplaceAll(moves[i], "?", n)
		}
		if r.IntN(2) == 0 {
			add("a " + of("replies", "asks", "goes on", "runs"))
			looks()
		}
	}
	fails("a")
	switch r.IntN(8) {
	case 0:
		moves = slices.Insert(moves, r.IntN(len(moves)), of("attn restarts", "attn's clock is set back", "look, with no time for the logs", "look, with no steps", "look, with no list"))
	case 1:
		add("a " + of("replies", "asks", "goes back"))
	}
	add("look", "look minutes later", "look minutes later")
	return moves
}

// hunt makes walks, each from a mix of its own, or aimed.
type hunt struct {
	*rand.Rand
	alone bool
	// aim makes the moves of an aimed walk.
	aim func(*rand.Rand) []string
	// passed counts the walks in which each limit let something pass, and had those in
	// which what is counted happened.
	passed, had map[string]int
	// waits counts the waits by how they fared, and asked are all of them.
	waits map[fate]int
	asked int
}

// walk makes one, and returns its moves and what went wrong, as play does.
func (h *hunt) walk(w *world) ([]string, map[string]int) {
	var aimed, calm []string
	done, passed, had, waits := 0, map[string]bool{}, map[string]bool{}, map[wait]fate{}
	of, most := newMix(h.Rand), *walkLen
	if !h.alone && h.IntN(8) > 0 {
		aimed, most = h.aim(h.Rand), 0
	}
	moves, wrong := play(w, h.alone, "", func(l *life, last string) string {
		if last != "" {
			done++
		}
		passed, had, waits = l.passed, l.had, l.waits
		switch {
		case len(aimed) > 0 && h.IntN(16) > 0:
			next := aimed[0]
			aimed = aimed[1:]
			return next
		case len(aimed) > 0 || done < most && len(l.agys) <= 'z'-'a':
			return l.some(of, done)
		case calm == nil: // what stays so to the end is seen, and then each has a turn
			calm = []string{"look", "look", "look late"}
			for _, b := range l.agys {
				if n := string(rune(b.name)); b.there() {
					calm = append(calm, n+" stops", n+" runs", "look", "look", n+" goes on", "look")
				}
			}
			calm = append(calm, "")
		}
		next := calm[0]
		calm = calm[1:]
		return next
	})
	for limit := range passed {
		h.passed[limit]++
	}
	for what := range had {
		h.had[what]++
	}
	for _, f := range waits {
		h.waits[fate{f.hidden, f.misplaced && !f.hidden, f.by}]++
		h.asked++
	}
	return moves, wrong
}

// Orders that a walk seldom comes to, each with what the last look says.
func TestOrders(t *testing.T) { inWorld(t, testOrders) }

func testOrders(t *testing.T, w *world) {
	const left, maybe = "unknown | " + unknownLeft, "unknown | " + unknownMaybe
	for _, tt := range []struct {
		name, moves string
		want        map[byte]string
	}{
		{"its command goes to the background, and the second goes back over what it then asks",
			"a runs; look; b comes to A; look; b replies; a asks past it; b goes back; b ends; look; look", map[byte]string{'a': left}},
		{"a second goes back over what it asks, and lives on elsewhere",
			"look; a runs; a asks past it; b comes to A; b goes back; b goes to B; look; look", map[byte]string{'a': left, 'b': saysDone}},
		{"its step is written in the place of one of the second's, and marked",
			"a runs; b comes to A; b runs; b goes on; a asks next; b clears; b goes to A; b clears; look; look", map[byte]string{'a': left, 'b': saysDone}},
		{"a second goes back over what it asks, and can't be looked at",
			"a asks; look; b comes to A; b goes back; b can't be read as attn looks", map[byte]string{'a': "unknown | " + unknownSecond}},
		{"the same, and ends",
			"a asks; look; b comes to A; b goes back; b can't be read as attn looks; b ends; look; look", map[byte]string{'a': left}},
		{"a second is found before it opens it, goes back over what it asks, and replies unseen",
			"a runs; b starts on A; a asks past it; b opens as attn looks; b goes back; b can't be read as attn looks; b replies; b can't be read as attn looks; b goes to B; look; look",
			map[byte]string{'a': left, 'b': saysDone}},
		{"the one before goes back over what it asks, and goes elsewhere",
			"a replies; b comes to A; a ends; c comes to A; c asks; b goes back; b goes to B; look; look", map[byte]string{'b': saysDone, 'c': left}},
		{"one without the lock asks as another comes, quits and lives on",
			"b comes to A; b asks; a ends; c comes to A; b is answered; b asks past it; b lets go; look; look", map[byte]string{'c': left}},
		{"the second's approval, and then no steps to be read for once",
			"a replies; look; b comes to A; look; b asks; b ends; look; look, with no steps; look; look", map[byte]string{'a': left}},
		{"it replies in the place of the second's reply, before the command that one left",
			"a replies; b comes to A; look; b replies; b runs; b ends; look; a replies; look; look", map[byte]string{'a': saysDone}},
		{"a second came and went, it has replied since, and attn starts anew",
			"b comes to A; look; b goes to B; look; a runs; look; look; a goes on; look; attn restarts; look; look", map[byte]string{'a': saysDone, 'b': saysDone}},
		{"a second visits while it can't be looked at, and a third at once",
			"a asks; b comes to B; look; b goes to A; b goes back; c comes to A; b can't be read as attn looks; c ends; b can't be read as attn looks; b replies; b can't be read as attn looks; b goes to B; look; look",
			map[byte]string{'a': left, 'b': saysDone}},
		{"it waits as one it knows of only by its start ends, that began while attn looked",
			"b starts on A; a runs; b opens as attn looks; a asks past it; b goes back; b lets go; look; c prints on A; c cancels many; c can't be read as attn looks; c ends; look",
			map[byte]string{'a': left}},
		{"it waits as the second comes back, marks that and replies, and can't be looked at",
			"a asks; b comes to B; look; b goes to A; b can't be read as attn looks; b goes back; b can't be read as attn looks; b replies; b ends; look",
			map[byte]string{'a': left}},
		{"it rests as the second comes back and asks, and can't be looked at",
			"b starts on A; b opens; b clears; look soon; b goes to A; b asks; b can't be read as attn looks; b lets go; look",
			map[byte]string{'a': left}},
		{"it rests as the second asks and goes, and it can't be looked at itself",
			"look; b comes to A; b runs; b asks past it; b lets go; a can't be read as attn looks; look",
			map[byte]string{'a': left}},
		{"it replies after one that was killed at an approval, and goes back over that",
			"b comes to A; look; b asks; b ends; look; look; a runs; look; look; a goes on; look; a goes back; look",
			map[byte]string{'a': saysDone}},
		{"one whose log is elsewhere is missed by a look, replies and goes elsewhere",
			"b comes to A, its log elsewhere; a asks; look; b is missed as attn looks; b replies; b clears; look; look", map[byte]string{'a': left}},
		{"one whose log doesn't tell can't be placed, replies and goes elsewhere",
			"a asks; b comes to A, its log in other words; c comes to A, its log elsewhere; b can't be read as attn looks; c goes to B; b can't be read as attn looks; b replies; b goes to B; look soon; look", map[byte]string{'a': left}},
		{"one whose log is elsewhere replies, and can't be looked at",
			"a asks; b starts on A; b opens; b ends; c comes to B, its log elsewhere; look; c goes to A; c replies; c can't be read as attn looks; look", map[byte]string{'a': saysShared}},
		{"one whose log is elsewhere goes back over what it asks and ends, after a failed look at each",
			"a asks; b comes to A, its log elsewhere; b goes back; a can't be read as attn looks; b can't be read as attn looks; b ends; look; look", map[byte]string{'a': left}},
		{"one whose log is elsewhere asks and ends, after a failed look at each",
			"b comes to A, its log elsewhere; b asks; a can't be read as attn looks; b can't be read as attn looks; b ends; look; look", map[byte]string{'a': left}},
		{"the same, and it replies",
			"b comes to A, its log elsewhere; b asks; a can't be read as attn looks; b can't be read as attn looks; b ends; look; look; a replies; look", map[byte]string{'a': saysDone}},
		{"another comes once the doubt over the one before is over, and the clock is set back",
			"b comes to A; look; b ends; look; look; a replies; look; a asks; look; attn's clock is set back; c comes to A; look; c goes back; c ends; look; look", map[byte]string{'a': left}},
		{"another goes on once the clock is set back, and leaves",
			"b comes to A; attn's clock is set back; b cancels many; b can't be read as attn looks; a asks; b replies; b lets go; look soon; look", map[byte]string{'a': left}},
		{"one is killed, the clock is set back, and another comes, replies and ends",
			"a asks; b prints on A; b goes back; b ends; attn's clock is set back; c starts on A; c opens; c can't be read as attn looks; c replies; c ends; look; look", map[byte]string{'a': left}},
		{"one that no look worked at ends, and it is resumed at once",
			"a can't be read as attn looks; a can't be read as attn looks; a ends; b starts on A; b opens as attn looks; b asks; look; look", map[byte]string{'b': saysApproval}},
		{"it asks at an earlier time than its last reply, as the clock is set back",
			"b comes to A; look; b ends; look; look; a replies; look; attn's clock is set back; a asks; look; look", map[byte]string{'a': "unknown | " + unknownWhose}},
		{"another waited there while it was elsewhere",
			"a clears and keeps the file; b comes to A; b asks; b ends; a goes to A; look; look", map[byte]string{'a': saysDone}},
		{"it was in doubt, goes elsewhere and comes back",
			"b comes to A; look; b ends; look; a goes to B; look; a goes to A; look; look", map[byte]string{'a': saysDone}},
		{"it goes elsewhere, is replaced for a while, and comes back",
			"a lets go; b comes to A; look; b clears; c prints on A; b can't be read as attn looks; c ends; b goes to A; look; look", map[byte]string{'b': saysDone}},
		{"it has just given up, beside a subagent that was to try again long ago",
			"a starts a subagent; a's subagent fails; look minutes later; look minutes later; a fails; a gives up; look", map[byte]string{'a': "unknown | " + unknownAgent}},
		{"it has just gone elsewhere as the look at it fails, and another comes to where it was",
			"look; a goes to B; b comes to A; a can't be read as attn looks; look", map[byte]string{'a': saysDone, 'b': saysDone}},
		{"its turn ends in an error in an earlier place than another's, beside a subagent in doubt",
			"b comes to A; look; b replies; b replies; b replies; b replies; b ends; look; look; a replies; look; a starts a subagent; a's subagent fails; look minutes later; look minutes later; a fails for good; look", map[byte]string{'a': "needs_you | error | error"}},
		{"another left, a reply of its own fails, the clock is set back, and it goes on",
			"b comes to A; b lets go; a fails; look soon; attn's clock is set back; a goes on; look", map[byte]string{'a': saysDone}},
		{"no look worked at one started with it, which ends before it opens it",
			"b starts on A; b can't be read as attn looks; b ends; look; look late", map[byte]string{'a': maybe}},
		{"the same, and it replies again",
			"b starts on A; b can't be read as attn looks; b ends; look; a runs; look; look; a goes on; look", map[byte]string{'a': saysDone}},
		{"a look does work at one started with it, which ends before it opens it",
			"b starts on A; b can't be read as attn looks; look; b ends; look; look", map[byte]string{'a': saysDone}},
		{"it comes after one started with it, at which no look worked, and which ends",
			"a ends; b starts on A; b can't be read as attn looks; c comes to A; look; b can't be read as attn looks; b ends; look; look", map[byte]string{'c': saysDone}},

		{"one started with it ends before it opens it, and another comes",
			"a replies; a ends; b starts on A; look; b ends; c comes to A; look; look", map[byte]string{'c': saysDone}},
		{"one that has cleared keeps the file open as another comes",
			"a replies; look; a clears and keeps the file; b comes to A; look; look", map[byte]string{'a': saysDone, 'b': saysDone}},
		{"whether the one that ended lives can't be asked",
			"a replies; look; a ends; b comes to A; look, none can be asked for; look; look", map[byte]string{'b': saysDone}},
		{"the one that was killed is listed still",
			"a replies; look; a is killed but listed; b comes to A; look; look; look", map[byte]string{'b': saysDone}},
		{"the same, but what the one before does can't be looked at",
			"a replies; look; a lets go; b comes to A; look; look; a can't be read as attn looks", map[byte]string{'b': saysDone}},
		{"the one before lets go of it and lives on",
			"a replies; look; a lets go; b comes to A; look; look; look", map[byte]string{'b': saysDone}},

		{"it comes to another's conversation, its log elsewhere, as a look misses that one",
			"a replies; b comes to B, its log elsewhere; look; b goes to A; b asks; a is missed as attn looks", map[byte]string{'b': "unknown | "}},
		{"it waits, one is idle beside it, and a new attn's first look has no time for the logs",
			"a asks; b starts on A; c comes to B; attn restarts; look, with no time for the logs; look", map[byte]string{'a': saysApproval}},
		{"another was there between two looks, and the second has no time for its log",
			"b starts on A; c comes to B; look; a asks; b opens; b replies; b ends; c runs; look, with no time for the logs", map[byte]string{'a': "unknown | "}},
		{"another was there between two looks, and is back with no lock, as the logs can't be read",
			"b comes to B; look; b clears; a asks; b goes to A; b replies; b goes to B; b lets go; look, the logs can't be read", map[byte]string{'a': "unknown | "}},
		{"another was there between two looks, and has gone, as the logs can't be read",
			"b starts on A; look; a asks; b opens; b replies; b ends; look, the logs can't be read", map[byte]string{'a': "unknown | "}},
		{"another asked in its turn's place and was answered, and the logs can't be read",
			"b starts on A; a asks; a goes on; look; b opens; b goes back; b asks; b goes on; b ends; look, the logs can't be read; look", map[byte]string{'a': left}},
		{"another asked in its turn's place and was canceled, and the logs can't be read",
			"b starts on A; a asks; a stops; look; b opens; b goes back; b asks; b stops; b ends; look, the logs can't be read; look", map[byte]string{'a': left}},
		{"it replies past a command that another left, dated ahead since the clock was set back",
			"b comes to A; a replies; b runs; a asks; attn's clock is set back; b lets go; a goes on; look; look", map[byte]string{'a': saysDone}},
		{"it replies past an approval that another left, dated ahead since the clock was set back",
			"b comes to A; a replies; b asks; attn's clock is set back; b lets go; a replies; look; look", map[byte]string{'a': saysDone}},
		{"it waits once the clock was set back, past a command that another left",
			"b comes to A; a replies; b runs; attn's clock is set back; b lets go; a replies; a asks; look; look", map[byte]string{'a': saysApproval}},
		{"one whose log doesn't tell leaves, and ends once a new attn has looked with no time for the logs",
			"a asks; b comes to A, its log in other words; b clears; c comes to B; attn restarts; look, with no time for the logs; b ends; look; look", map[byte]string{'a': "unknown | "}},
		{"one whose log is elsewhere is killed at an approval, once the clock is set back",
			"look after a sleep; b comes to A; look; b ends; look; look; a replies; look; attn's clock is set back; c comes to A, its log elsewhere; look; c asks; c ends; look; look", map[byte]string{'a': left}},
		{"one whose log is elsewhere marks what it asks and replies, once the clock is set back",
			"look after a sleep; b comes to A; look; b ends; look; look; a replies; look; a asks; look; attn's clock is set back; c comes to A, its log elsewhere; c replies; c ends; look; look", map[byte]string{'a': left}},
		{"the log of one from before it is written to again, once the clock is set back",
			"a ends; b comes to A; b clears; c comes to A; c replies; attn's clock is set back; b runs; b can't be read as attn looks; b goes on; b can't be read as attn looks; look; look", map[byte]string{'c': saysDone}},
		{"one from before it, no look at which worked, goes back once the clock is set back, and is killed",
			"a replies; b comes to A; a clears; c comes to A; c asks; b can't be read as attn looks; attn's clock is set back; b goes back; b ends; look; look", map[byte]string{'c': left}},
		{"one whose log is elsewhere closes the file, replies and goes elsewhere",
			"a asks; b comes to A, its log elsewhere; look; b closes the file; look; b replies; b goes to B; look; look", map[byte]string{'a': left}},
		{"one whose log is elsewhere asks and lets go, and ends once a new attn has looked with no time for the logs",
			"b comes to A, its log elsewhere; b asks; b lets go; c comes to B; attn restarts; look, with no time for the logs; b ends; look; look", map[byte]string{'a': maybe}},
		{"one whose log is elsewhere comes back and replies, and the look at it fails",
			"a asks; b starts on A; b opens; b ends; c comes to B, its log elsewhere; look; c goes to A; c replies; c can't be read as attn looks", map[byte]string{'a': left}},
		{"it replies in an earlier place than a command that another left a moment ago",
			"b comes to A; b replies; b runs; b lets go; a replies; look soon", map[byte]string{'a': saysDone}},
		{"one doesn't tell where it has gone, as the logs can't be read, and is killed",
			"b comes to B; look, the logs can't be read; b is killed but listed; look; look", map[byte]string{'a': saysDone}},
		{"another comes once it has let go, the logs can't be read, and no look at it works",
			"look, the logs can't be read; a lets go; b comes to A; a can't be read as attn looks; b asks; a can't be read as attn looks", map[byte]string{'b': saysApproval}},

		{"it replies past an approval that another left before the clock was set back, once that time has come",
			"a asks; b comes to A; b asks; attn's clock is set back; b lets go; look; look after a sleep; a goes on; look; look late", map[byte]string{'a': saysApproval}},
		{"the same, and it goes on to its next turn",
			"a asks; b comes to A; b asks; attn's clock is set back; b lets go; look; look after a sleep; a goes on; look; a runs; look", map[byte]string{'a': saysBusy}},
		{"the same, and that is over",
			"a asks; b comes to A; b asks; attn's clock is set back; b lets go; look; look after a sleep; a goes on; look; a replies; look; look", map[byte]string{'a': saysDone}},

		{"the one killed there before it is listed still, as the first look at it fails",
			"a lets go; b comes to A; look; b is killed but listed; c starts on A; look soon; c opens; c can't be read as attn looks; c asks; look; look late", map[byte]string{'c': left}},
		{"the same, and it replies",
			"a lets go; b comes to A; look; b is killed but listed; c starts on A; look soon; c opens; c can't be read as attn looks; c asks; look; c goes on; look", map[byte]string{'c': saysDone}},
		{"it replies just after another there ended, and then none can be asked after",
			"b comes to A; look soon; b ends; look soon; a replies; look, none can be asked for; look", map[byte]string{'a': left}},
		{"the same, and it replies again",
			"b comes to A; look soon; b ends; look soon; a replies; look, none can be asked for; look; a replies; look", map[byte]string{'a': saysDone}},

		{"its own log has a line with no time, and the first two looks at it fail",
			"b comes to B; b logs a line with no time; b can't be read as attn looks; b names it again; b asks; b can't be read as attn looks; look; look late", map[byte]string{'b': "unknown | " + unknownWhose}},
		{"the same, and it replies",
			"b comes to B; b logs a line with no time; b can't be read as attn looks; b names it again; b asks; b can't be read as attn looks; look; b goes on; look", map[byte]string{'b': saysDone}},

		// What the log folder tells, at a look that can't read it.
		{"it comes where another has just left, and the log folder can't be read",
			"look; a goes to B; b comes to A; look, the logs can't be read; look; look late", map[byte]string{'b': left}},
		{"the same, and it replies",
			"look; a goes to B; b comes to A; look, the logs can't be read; look; b replies; look", map[byte]string{'b': saysDone}},
		{"none listed another that came, went back over what it asks and ended, and the log folder can't be read",
			"a asks; look; b comes to A; b goes back; b ends; look, the logs can't be read", map[byte]string{'a': saysDone}},
		{"the same, and the next look can read it",
			"a asks; look; b comes to A; b goes back; b ends; look, the logs can't be read; look; look late", map[byte]string{'a': left}},
		{"the same, and it can't be read for longer",
			"a asks; look; b comes to A; b goes back; b ends; look, the logs can't be read; look, the logs can't be read", map[byte]string{'a': maybe}},
		{"the same, and it replies and asks again",
			"a asks; look; b comes to A; b goes back; b ends; look, the logs can't be read; look; a goes on; look; a asks; look", map[byte]string{'a': saysApproval}},

		{"it is back where it has been before and asks, and the log folder can't be read",
			"b comes to A; b goes to B; look; b goes to A; b asks; look, the logs can't be read", map[byte]string{'b': saysDone}},
		{"the same, and it can't be read for longer",
			"b comes to A; b goes to B; look; b goes to A; b asks; look, the logs can't be read; look, the logs can't be read", map[byte]string{'b': "unknown | "}},
		{"the same, and the next look can read it",
			"b comes to A; b goes to B; look; b goes to A; b asks; look, the logs can't be read; look", map[byte]string{'b': saysShared}},

		// One told to open a conversation of its own that has no log yet, or one elsewhere.
		{"another has only just begun",
			"a asks; look; b starts on B, its log elsewhere; look soon", map[byte]string{'a': saysApproval}},
		{"another has only just begun, and it is in doubt over one before",
			"b comes to A; b replies; b ends; look; look; c starts on B, its log elsewhere; look soon; c opens; c goes to A; c replies; c goes to B; look; look", map[byte]string{'a': left, 'c': saysDone}},
		{"the same, and that one has replied there and is nowhere by then",
			"b comes to A; b replies; b ends; look; look; c starts on B, its log elsewhere; c opens; c goes to A; c replies; c lets go; look soon", map[byte]string{'a': left}},
		{"another only just begun was there, went back over what it asks, and is nowhere",
			"look; b starts on B, its log elsewhere; b opens; a asks; b goes to A; b goes back; b lets go; look soon", map[byte]string{'a': saysDone}},
		{"the same, more than 5 s after that one began",
			"look; b starts on B, its log elsewhere; b opens; a asks; b goes to A; b goes back; b lets go; look", map[byte]string{'a': "unknown | " + unknownWindow}},
		{"the same, and that one is on a conversation of its own by then",
			"look; b starts on B, its log elsewhere; b opens; a asks; b goes to A; b goes back; b goes to B; look", map[byte]string{'a': saysDone, 'b': saysDone}},
		{"the same, and a look had found it waiting",
			"look; b starts on B, its log elsewhere; b opens; a asks; look soon; b goes to A; b goes back; b lets go; look soon", map[byte]string{'a': maybe}},
		{"another only just begun was there, left an approval, and is nowhere",
			"look; b starts on B, its log elsewhere; b opens; b goes to A; b asks; b lets go; look soon", map[byte]string{'a': saysApproval}},
		{"the same, and that one has ended by then",
			"look; b starts on B, its log elsewhere; b opens; b goes to A; b asks; b ends; look soon", map[byte]string{'a': saysApproval}},
		{"another only just begun was there, and its log comes later",
			"look; b starts on B, its log late; look soon; b opens; a asks; b goes to A; b goes back; b goes to B; look; b's log comes; look; look", map[byte]string{'a': left, 'b': saysDone}},
		{"the same, and it replies then",
			"look; b starts on B, its log late; look soon; b opens; a asks; b goes to A; b goes back; b goes to B; look; b's log comes; look; look; a goes on; look", map[byte]string{'a': saysDone, 'b': saysDone}},
		{"no look at one that has only just begun works any more",
			"a asks; b starts on B, its log elsewhere; look soon; b can't be read as attn looks; b can't be read as attn looks", map[byte]string{'a': "unknown | " + unknownSecond}},
		{"another has only just begun, and the clock is set back",
			"a asks; b starts on B, its log elsewhere; attn's clock is set back; look", map[byte]string{'a': "unknown | " + unknownSecond}},

		// A window with no conversation yet.
		{"another is at its start screen",
			"a asks; b starts; look late; look", map[byte]string{'a': saysApproval}},
		{"another of a version that names conversations in other words is there",
			"a asks; b starts, its naming line in other words; look late; attn restarts; look; look", map[byte]string{'a': saysApproval}},
		{"the same, and it goes back over what the agent asks",
			"a asks; look; b starts, its naming line in other words; look late; b goes to A; b goes back; b goes to B; look", map[byte]string{'a': left}},
		{"the same, and the agent replies",
			"a asks; look; b starts, its naming line in other words; look late; b goes to A; b goes back; b goes to B; look; a goes on; look", map[byte]string{'a': saysDone}},
		{"another of a version that writes a redraw in other words is there",
			"a asks; b starts, its redraw line in other words; look late", map[byte]string{'a': "unknown | " + unknownWindow}},
		{"the same, and it goes back over what the agent asks",
			"a asks; look; b starts, its redraw line in other words; look late; b goes to A; b goes back; b goes to B; look", map[byte]string{'a': left}},
		{"another says so in the words there were, and names one in none of them",
			"a asks; look; b starts, naming none in the words there were; look late; b goes to A; b goes back; b goes to B; look; look", map[byte]string{'a': maybe}},
		{"the same, and it ends before a look finds it on one",
			"a asks; look; b starts, naming none in the words there were; look late; b goes to A; b goes back; b ends; look; look", map[byte]string{'a': saysDone}},
		{"the same, and a look finds it there",
			"a asks; look; b starts, naming none in the words there were; look late; b goes to A; look; b goes back; b goes to B; look; look", map[byte]string{'a': left}},
		{"the same, and the agent replies and asks again",
			"a asks; look; b starts, naming none in the words there were; look late; b goes to A; b goes back; b ends; look; a goes on; a asks; look", map[byte]string{'a': saysApproval}},

		{"you canceled many steps, and attn starts anew",
			"a cancels many; look; attn restarts; look; look", map[byte]string{'a': saysDone}},
		{"you canceled many, and it left the conversation and came back",
			"a cancels many; look; a clears; look; a goes to A; look; look", map[byte]string{'a': saysDone}},
		{"you canceled many, and another resumed it",
			"a cancels many; a cancels many; look; a ends; b comes to A; look; look", map[byte]string{'b': saysDone}},
	} {
		moves := strings.Split(tt.moves, "; ")
		got := map[byte]string{}
		i := -1
		played, wrong := play(w, false, "", func(l *life, _ string) string {
			for _, b := range l.agys {
				if tt.want[b.name] != "" {
					got[b.name] = said(l.last[b.p.PID])
				}
			}
			if i++; i < len(moves) {
				return moves[i]
			}
			return ""
		})
		if !slices.Equal(played, moves) {
			t.Fatalf("%s: only %q can happen", tt.name, played)
		}
		if len(wrong) > 0 || !maps.EqualFunc(got, tt.want, strings.HasPrefix) {
			t.Errorf("%s: says %q, want %q; wrong: %v", tt.name, got, tt.want, wrong)
		}
	}
}

// The log folder is replaced for one look, the only one that works at an agy: attn then has
// no name for its log. Every other agent is unknown, one that waits too, until that agy has
// ended or a look at it works.
func TestTheLogFolderReplacedForOneLook(t *testing.T) {
	for _, end := range []string{"ends", "can be looked at"} {
		inWorld(t, func(t *testing.T, w *world) {
			w.clear()
			l := newLife(w, false)
			does := func(moves ...string) {
				for _, move := range moves {
					if can, _ := l.do(move); !can {
						t.Fatalf("%q can't happen", move)
					}
				}
				l.save()
			}
			looks := func(want string) {
				w.pass(2 * time.Second)
				if got := w.saying()[100]; got != want {
					t.Errorf("%s: a says %q, want %q", end, got, want)
				}
			}
			does("b comes to B")
			dir, aside := w.path(logDir), w.path("aside")
			if err := errors.Join(os.Rename(dir, aside), os.WriteFile(dir, nil, 0o600)); err != nil {
				t.Fatal(err)
			}
			looks("unknown | " + unknownMaybe)
			if err := errors.Join(os.Remove(dir), os.Rename(aside, dir)); err != nil {
				t.Fatal(err)
			}
			b := l.agys[1].p
			b.openErr = errors.New("made up")
			looks(saysDone) // one look can fail
			looks("unknown | " + unknownSecond)
			does("a asks")
			looks("unknown | " + unknownSecond)
			looks("unknown | " + unknownSecond)
			if b.openErr = nil; end == "ends" {
				does("b ends")
			}
			looks(saysApproval)
			looks(saysApproval)
		})
	}
}

// Two windows on two conversations, each with the lock of its own: that a look has no time
// for the logs says nothing of where the other is.
func TestSlowLooksAtTwoConversations(t *testing.T) {
	for _, slow := range []string{"look, with no time for the logs", "look, the logs can't be read"} {
		inWorld(t, func(t *testing.T, w *world) {
			w.clear()
			l := newLife(w, false)
			for i, move := range slices.Concat([]string{"b comes to B", "look"}, slices.Repeat([]string{
				"a asks", "b runs", slow, "look", "a goes on", "b goes on", slow, "look", "a runs", "b asks", slow, "look", "a goes on", "b goes on", slow, "look",
			}, 3)) {
				if can, wrong := l.do(move); !can || wrong != "" {
					t.Fatalf("%d, %q: can %v, %s", i, move, can, wrong)
				}
				for _, b := range l.agys {
					if r, ok := l.last[b.p.PID]; ok && strings.HasPrefix(move, "look") && said(r) != b.does(w.real()) {
						t.Errorf("%d, %q: %c reads %s, and is %s", i, move, b.name, said(r), b.does(w.real()))
					}
				}
			}
		})
	}
}

// What the judge lets pass, and what is so near to that that it mustn't: the last look of
// each order is taken to say something else.
func TestTheJudge(t *testing.T) {
	var (
		done     = node.Run{Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: detailTurnDone}
		approval = node.Run{Activity: model.ActivityNeedsYou, Because: model.BecauseApproval, Detail: "approve run_command"}
		busy     = node.Run{Activity: model.ActivityRunning, Detail: detailBusy}
		unknown  = node.Run{Activity: model.ActivityUnknown, Detail: unknownMaybe}
		failed   = node.Run{Activity: model.ActivityNeedsYou, Because: model.BecauseError, Detail: "error"}
		beside   = node.Run{Activity: model.ActivityRunning, Detail: detailBackground}
	)
	const (
		ahead     = "b comes to A; a replies; b runs; a asks; attn's clock is set back; b lets go; a goes on; "
		gap       = "look; a goes to B; b prints on A; look, with no time for the logs; "
		undated   = "a clears; b comes to A; a logs a line with no time; a can't be read as attn looks; "
		elsewhere = "b comes to B, its log elsewhere; look; b goes to A; "
		back      = "b comes to B; b clears; c comes to B; look; a asks; b goes to A; b replies; b clears; "
		began     = "b starts on B, its log elsewhere; b opens; a asks; b goes to A; "
		doubted   = "b comes to A, its log elsewhere; look; b ends; c starts on B, its log elsewhere; look soon; c can't be read as attn looks; c can't be read as attn looks; c ends; look soon; "
		caughtUp  = "a asks; b comes to A; b asks; attn's clock is set back; b lets go; look; look after a sleep; a goes on; "
		twoFail   = "b comes to B; b logs a line with no time; b can't be read as attn looks; b names it again; b asks; b can't be read as attn looks; "
		late      = "b starts on B, its log late; a clears; b opens; b goes to A; "
		unsaid    = "b comes to B, its log elsewhere; look; b goes to A; b closes the file; "
		opening   = "a ends; b starts on A as attn looks; c starts on A; c opens; "
		behind    = "b comes to A; a replies; b runs; a asks; attn's clock is set back; b lets go; look; "
		aside     = "b comes to B, its log elsewhere; b goes to A; b closes the file; "
		tardy     = "b starts on B, its log late; b opens; b goes to A; b goes to B; "
		longer    = "b comes to A; look; b replies; b replies; b fails for good; b ends; look; look; "
		farther   = "b comes to A; look; b fails; b fails; b goes on; b ends; look; look; "
		stray     = "b comes to A; look; b starts a subagent; look; "
		minutes   = "look minutes later; look minutes later; "
		unheardOf = "b comes to B, its log elsewhere; look; attn's clock is set back; b starts a subagent; "
	)
	for _, tt := range []struct {
		name, moves string
		who         byte
		says        node.Run
		limit       string
	}{
		{"a command dated ahead reads as work", ahead + "look", 'a', busy, ""},
		{"a command dated ahead reads as an approval", ahead + "look", 'a', approval, ""},
		{"a command dated ahead hides a wait", ahead + "a asks; look", 'a', busy, ""},

		{"a command dated ahead reads as work, and attn had looked before the reply", behind + "a goes on; look", 'a', busy, leftRunning},
		{"the same, reads as an approval", behind + "a goes on; look", 'a', approval, ""},
		{"the same, hides a wait", behind + "a goes on; a asks; look", 'a', busy, ""},
		{"another left an approval dated ahead, and that time has come", caughtUp + "look", 'a', approval, leftAhead},
		{"another left an approval dated ahead, and it has replied again since", caughtUp + "look; a replies; look", 'a', approval, ""},
		{"another left an approval dated ahead, and it waits itself", caughtUp + "a asks; look", 'a', done, ""},
		{"another left an approval dated ahead, and that time hasn't come", "a asks; b comes to A; b asks; attn's clock is set back; b lets go; look; a goes on; look", 'a', approval, ""},

		{"it left as a look had no time for the logs", gap + "look", 'a', unknown, gapLeft},
		{"it left, and the look had the time", "look; a goes to B; b prints on A; look; look", 'a', unknown, ""},
		{"it left by way of another, as a look couldn't read the log folder", "look, with no time for the logs; a clears and keeps the file; a goes to B; b comes to A; look, the logs can't be read; look", 'a', unknown, gapLeft},
		{"it left by way of another, and the look could", "look, with no time for the logs; a clears and keeps the file; a goes to B; b comes to A; look; look", 'a', unknown, ""},
		{"it left, and nobody was there", "look; a goes to B; look, with no time for the logs; look", 'a', unknown, ""},
		{"it left as a look had no time, and has replied since", gap + "look; a replies; look; look", 'a', unknown, ""},
		{"it left as a look had no time, and waits", gap + "a asks; look", 'a', done, ""},
		{"it left as a look had no time, and rests", gap + "look", 'a', approval, ""},

		{"another left as a look couldn't read the log folder", "look; a goes to B; b comes to A; look, the logs can't be read; look", 'b', unknown, gapCame},
		{"another left, no look at which had worked, as a look had no time for the logs", "a can't be read as attn looks; a goes to B; b comes to A; look, with no time for the logs; look", 'b', unknown, gapCame},
		{"another left, no look at which had worked, and the look had the time", "a can't be read as attn looks; a goes to B; b comes to A; look; look", 'b', unknown, ""},
		{"another left, and the look could read the log folder", "look; a goes to B; b comes to A; look; look", 'b', unknown, ""},
		{"another left as a look couldn't read the log folder, and it has replied since", "look; a goes to B; b comes to A; look, the logs can't be read; look; b replies; look", 'b', unknown, ""},

		{"one before it has a log that ends in a line with no time", undated + "look", 'b', unknown, datelessed},
		{"one before it has a log like any other", "a clears; b comes to A; a can't be read as attn looks; look", 'b', unknown, ""},
		{"one before it had been looked at", "look; " + undated + "look", 'b', unknown, ""},
		{"one before it has such a log, and it waits", undated + "b asks; look", 'b', done, ""},
		{"one before it has such a log, and it rests", undated + "look", 'b', approval, ""},

		{"another was there and is back, as a look has no time", back + "c runs; look, with no time for the logs", 'a', done, andBack},
		{"another was there and is back, and the look had the time for its log alone", back + "look, with no time for the logs", 'a', done, ""},
		{"another was there and is back, and the look had the time", back + "c runs; look", 'a', done, ""},
		{"another was there and is back, as a second look has no time", "b comes to B; b clears; c comes to B; look, with no time for the logs; a asks; b goes to A; b replies; b clears; c runs; look, with no time for the logs", 'a', done, ""},
		{"another was there and has gone, as a look has no time", "b starts on A; look; a asks; b opens; b replies; b ends; look, with no time for the logs", 'a', done, ""},
		{"the first look at one there fails, just after the clock was set back", "a runs; b starts on B, its log late; b opens; b goes to A; b goes back; attn's clock is set back; b can't be read as attn looks", 'a', done, overlooked},
		{"the look at one there works, just after the clock was set back", "a runs; b starts on B, its log late; b opens; b goes to A; b goes back; attn's clock is set back; look", 'a', done, ""},
		{"another is back before the clock is set back, as a look has no time", "b comes to B; b clears; c comes to B; look; a asks; b goes to A; b goes back; b clears; attn's clock is set back; c runs; look, with no time for the logs", 'a', done, andBack},
		{"another is back before the clock is set back, and the look had the time", "b comes to B; b clears; c comes to B; look; a asks; b goes to A; b goes back; b clears; attn's clock is set back; c runs; look", 'a', done, ""},
		{"none listed one that came and went, and the log folder can't be read", "a asks; look; b comes to A; b goes back; b ends; look, the logs can't be read", 'a', done, unheard},
		{"none listed one that came and went, and the look has no time for the logs", "a asks; look; b comes to A; b goes back; b ends; look, with no time for the logs", 'a', done, ""},
		{"none listed one that came and went, and a second look can't read the log folder", "a asks; look; b comes to A; b goes back; b ends; look, the logs can't be read; look, the logs can't be read", 'a', done, ""},
		{"one that a look found elsewhere came and went, and the log folder can't be read", "a asks; b comes to B; look; b goes to A; b goes back; b ends; look, the logs can't be read", 'a', done, ""},
		{"a look misses one that none found there", elsewhere + "a asks; b is missed as attn looks", 'a', done, overlooked},
		{"a look misses one that another found there", elsewhere + "look; a asks; b is missed as attn looks", 'a', done, ""},
		{"a look misses one whose log says where it is", "b comes to B; look; b goes to A; a asks; b is missed as attn looks", 'a', done, ""},
		{"one was killed at an approval that no look found there", elsewhere + "b asks; b is killed but listed; look", 'a', approval, noWord},
		{"one was killed at an approval, and its log says so", "b comes to B; look; b goes to A; b asks; b is killed but listed; look", 'a', approval, ""},

		{"one with no word replies in a doubt that another left", "look; a asks; look; b comes to A; b clears; look; c comes to A, its log elsewhere; c replies; c ends; look", 'a', done, takenForIts},
		{"the same, and it doesn't reply", "look; a asks; look; b comes to A; b clears; look; c comes to A, its log elsewhere; c goes back; c ends; look", 'a', done, ""},
		{"the same, and its log says where it is", "look; a asks; look; b comes to A; b clears; look; c comes to A; c replies; c ends; look", 'a', done, ""},
		{"one with no word replies in a doubt, and is killed at an approval", "look; b comes to A; b clears; look; c comes to A, its log elsewhere; c replies; c asks; c ends; look", 'a', approval, takenForIts},
		{"one with no word is killed at an approval in a doubt", "look; b comes to A; b clears; look; c comes to A, its log elsewhere; c asks; c ends; look", 'a', approval, ""},
		{"one with no word came and went", "a asks; b comes to A, its log elsewhere; b goes to B; look", 'a', done, noWord},
		{"one whose log says so came and went", "a asks; b comes to A; b goes to B; look", 'a', done, ""},
		{"one did nothing for hours, and was killed after the agent had replied", "b prints on A; look after a sleep; a replies; b ends; look", 'a', done, idleThen},
		{"one asked after hours, and was killed after the agent had replied", "b prints on A; look after a sleep; a replies; b asks; b ends; look", 'a', done, ""},
		{"one did nothing for hours, was killed, and the agent hasn't replied", "b prints on A; look after a sleep; b ends; look", 'a', done, ""},
		{"one was killed just after it came", "b comes to A; a clears; c comes to A; b asks; b ends; look", 'c', approval, killedThen},
		{"one was killed a while after it came", "b comes to A; a clears; c comes to A; a logs a line with no time; b asks; b ends; look", 'c', approval, ""},
		{"one that came later was killed", "a clears; b comes to A; c comes to A; c asks; c ends; look", 'b', approval, ""},
		{"one came and went before the clock was set back", "a asks; b comes to A; b goes to B; attn's clock is set back; look", 'a', done, onlyTimes},
		{"one came and went just after the clock was set back", "a asks; attn's clock is set back; b comes to A; b goes to B; look", 'a', done, onlyTimes},
		{"one came and went, and the clock was as it was", "a asks; b comes to A; b goes to B; look", 'a', done, ""},
		{"one came and went before the clock was set back, and attn had looked", "look; a asks; b comes to A; b goes to B; attn's clock is set back; look", 'a', done, ""},
		{"the clock was set back, and the first look at it failed while another was there", "a asks; attn's clock is set back; b comes to A; a can't be read as attn looks; b clears; look", 'a', done, firstFailed},
		{"the same, and the other was killed", "a asks; attn's clock is set back; b comes to A; a can't be read as attn looks; b ends; look", 'a', done, firstFailed},
		{"the same, and the clock never set back", "a asks; b comes to A; a can't be read as attn looks; b clears; look", 'a', done, ""},
		{"the same, and no look failed", "a asks; attn's clock is set back; b comes to A; look; b clears; look", 'a', done, ""},
		{"the same, and it wasn't the first look at it", "look; a asks; attn's clock is set back; b comes to A; a can't be read as attn looks; b clears; look", 'a', done, ""},
		{"the same, and no other was there", "a asks; attn's clock is set back; b comes to B; a can't be read as attn looks; b clears; look", 'a', done, ""},
		{"the clock was set back, and the first look at it failed before the other came", "a asks; attn's clock is set back; a can't be read as attn looks; b comes to A; b clears; look", 'a', done, onlyTimes},
		{"the same, and it has closed that one's file", unsaid + "b runs; look", 'b', done, wentUnseen},
		{"the same, two looks ago", unsaid + "b runs; look; look", 'b', done, ""},
		{"the same, and the one that is there asks", unsaid + "a asks; look", 'a', done, noWord},
		{"the same, and that was two looks ago", unsaid + "a asks; look; look", 'a', done, ""},
		{"the same, and the other's log tells", "b comes to B; look; b goes to A; b closes the file; a asks; look", 'a', done, ""},
		{"the same, and its log tells", "b comes to B; look; b goes to A; b closes the file; b runs; look", 'b', done, ""},
		{"another opens it as attn looks, once the clock was set back", opening + "attn's clock is set back; look; c asks; b opens as attn looks", 'c', done, cameAsRead},
		{"the same, and attn has looked again", opening + "attn's clock is set back; look; c asks; b opens as attn looks; look", 'c', done, ""},
		{"the same, the clock never set back", opening + "look; c asks; b opens as attn looks", 'c', done, ""},
		{"the first look at another fails, as it replies in doubt", "look; b comes to A; b goes to B; look; a replies; c comes to B; c can't be read as attn looks", 'a', unknown, cantRead},
		{"the same, and it had replied a look ago", "look; b comes to A; b goes to B; look; a replies; look; c comes to B; c can't be read as attn looks", 'a', unknown, ""},
		{"a look missed another, which is killed once it has replied", "b prints on A; look; b is missed as attn looks; a replies; b ends; look", 'a', done, slipped},
		{"the same, and it waits", "b prints on A; look; b is missed as attn looks; a replies; a asks; b ends; look", 'a', done, ""},
		{"the same, and it hasn't replied", "b prints on A; look; b is missed as attn looks; b ends; look", 'a', done, ""},
		{"the same, and a look found the other there since", "b prints on A; look; b is missed as attn looks; a replies; look; b ends; look", 'a', done, ""},
		{"it left as a look couldn't read the logs, and replied before the next", "look; a clears; b comes to A; look, the logs can't be read; a replies; look", 'a', unknown, gapLeft},
		{"the same, and replied after it", "look; a clears; b comes to A; look, the logs can't be read; look; a replies; look", 'a', unknown, ""},
		{"one that a look found nowhere can't be read by the next", aside + "a asks; look; b can't be read as attn looks", 'a', done, noWord},
		{"the same, and the one after can read it", aside + "a asks; look; b can't be read as attn looks; look", 'a', done, ""},
		{"the same, a look before that, and its log tells", "b comes to B; b goes to A; b closes the file; a asks; look; b can't be read as attn looks", 'a', done, ""},
		{"one that has only just begun is there, and has closed the file", "a asks; b starts on B, its log elsewhere; b opens; b goes to A; b closes the file; look soon", 'a', done, justBegan},
		{"the same, with its log elsewhere, more than 5 s after it began", "a asks; b starts on B, its log elsewhere; b opens; b goes to A; b closes the file; look late", 'a', done, ""},
		{"the same, within the 5 s, and its log tells", "a asks; b comes to B; b goes to A; b closes the file; look soon", 'a', done, ""},
		{"it is missed, and says what it said", "look; a asks; a is missed as attn looks", 'a', done, keptWord},
		{"it is missed, and says something else", "look; a asks; a is missed as attn looks", 'a', busy, ""},
		{"its steps can't be read, and it says what it said", "a runs; look; a goes on; look, with no steps", 'a', busy, keptWord},
		{"its steps can't be read, and it waits", "look; a asks; look, with no steps", 'a', done, ""},
		{"it has gone elsewhere, and its log doesn't tell", "b comes to B, its log elsewhere; look; a clears; b goes to A; b asks; b can't be read as attn looks", 'b', done, wentUnseen},
		{"it has gone elsewhere, and its log says so", "b comes to B; look; a clears; b goes to A; b asks; b can't be read as attn looks", 'b', done, ""},
		{"it is back where it has been, and the log folder can't be read", "b comes to A; b goes to B; look; b goes to A; b asks; look, the logs can't be read", 'b', done, backUnread},
		{"it is back where it has been, and a second look can't read the log folder", "b comes to A; b goes to B; look; b goes to A; b asks; look, the logs can't be read; look, the logs can't be read", 'b', done, ""},
		{"it is back where it has been, and the look has no time for the logs", "b comes to A; b goes to B; look; b goes to A; b asks; look, with no time for the logs", 'b', done, ""},
		{"it is where it hasn't been, and the log folder can't be read", "b comes to B; look; b goes to A; b asks; look, the logs can't be read", 'b', done, ""},
		{"it had the lock a look ago", "look; a goes to B; b comes to A; a goes to A; b ends; a replies; look", 'a', done, aboutToGet},
		{"it had the lock two looks ago", "look; a goes to B; b comes to A; a goes to A; b ends; a replies; look; look", 'a', done, ""},

		{"a look had no time after it replied", "b comes to A; b goes to B; a replies; look, with no time for the logs", 'a', unknown, noTime},
		{"a look had the time after it replied", "b comes to A; b goes to B; a replies; look", 'a', unknown, ""},
		{"one was started with it and ended", "b starts on A; b ends; look", 'a', unknown, startedWith},
		{"one was started with it, looked at, and ended", "b starts on A; look; b ends; look", 'a', unknown, ""},
		{"one was killed there and is listed", "b comes to A; look; b is killed but listed; look; a replies; look", 'a', unknown, stillListed},
		{"one was killed there and is gone", "b comes to A; look; b ends; look; a replies; look", 'a', unknown, ""},
		{"one killed there is listed, as the first look at the next one fails", "a lets go; b comes to A; look; b is killed but listed; c starts on A; look soon; c opens; c can't be read as attn looks; c runs; look", 'c', unknown, listedAsCame},
		{"one killed there is listed, as the first look at the next one works", "a lets go; b comes to A; look; b is killed but listed; c starts on A; look soon; c opens; look; c runs; look", 'c', unknown, ""},
		{"one whose log is elsewhere left a subagent, and went back past what it waits at", "a asks; b comes to A, its log elsewhere; b goes back; b starts a subagent; b ends; look", 'a', beside, noWord},
		{"one whose log tells left a subagent, and went back past what it waits at", "a asks; b comes to A; b goes back; b starts a subagent; b ends; look", 'a', beside, ""},
		{"another's log is late, and by the clock it began before attn did", "attn's clock is set back; b starts; b clears; c starts on B, its log late; look", 'a', unknown, anywhere},
		{"another's log is late, and it has only just begun", "b starts; b clears; c starts on B, its log late; look", 'a', unknown, ""},
		{"one was seen there and killed, and the look that missed it couldn't read the logs", "b comes to A; look; b ends; look, the logs can't be read; a replies; look", 'a', unknown, notOver},
		{"one whose log is in other words leaves an approval, and it goes on", "b starts on B, its log in other words; a asks; b opens; b goes to A; b asks; b lets go; a goes on; b ends; look", 'a', approval, noWord},
		{"one whose log tells leaves an approval, and it goes on", "b comes to B; a asks; b goes to A; b asks; b lets go; a goes on; b ends; look", 'a', approval, ""},
		{"one was killed there, and the look that missed it couldn't read the logs", "b comes to B; look; b goes to A; b ends; look, the logs can't be read; a replies; look", 'a', unknown, notOver},
		{"one was killed there, and the look that missed it read the logs", "b comes to B; look; b goes to A; b ends; look; a replies; look", 'a', unknown, ""},
		{"one was killed there since the last look", "b comes to A; look; b ends; a replies; look", 'a', unknown, notOver},
		{"one with no word and no lock is about", "b comes to B; c comes to B, its log elsewhere; look", 'a', unknown, anywhere},
		{"one with no word was there, and is gone", elsewhere + "b replies; b ends; look; a replies; look", 'a', unknown, anywhere},
		{"one with no word was there, and is long gone", elsewhere + "b replies; b ends; look; look; a replies; look", 'a', unknown, ""},
		{"one was there, whose log came as it ended", "b starts on B, its log late; look soon; b opens; b goes to A; b's log comes; b ends; look; a replies; look", 'a', unknown, anywhere},
		{"one was killed and is listed, and its log came after the last look at it", "b comes to B; c starts on B, its log late; c opens; c goes to A; look soon; c's log comes; c is killed but listed; look; b runs; b goes on; look", 'b', unknown, anywhere},
		{"one was killed and is listed, and a look had found its log", "b comes to B; c starts on B, its log late; c opens; c goes to A; c's log comes; look soon; c is killed but listed; look; b runs; b goes on; look", 'b', unknown, ""},
		{"in doubt, and one with no word that was elsewhere has ended", doubted + "a replies; look", 'a', unknown, anywhere},
		{"in doubt, and two looks found one with no word gone", doubted + "look; a replies; look", 'a', unknown, ""},
		{"one with no word has a lock", "b comes to B, its log elsewhere; look", 'a', unknown, ""},
		{"one is at its start screen, its redraw line in other words", "b starts, its redraw line in other words; look late", 'a', unknown, anywhere},
		{"one is at its start screen", "b starts; look late", 'a', unknown, ""},
		{"one is at its start screen, its naming line in other words", "b starts, its naming line in other words; look late", 'a', unknown, ""},
		{"one only just begun went back, its log in other words", "a asks; b starts, its log in other words; look soon; b goes to A; b goes back; b lets go; look soon", 'a', done, justBegan},
		{"the same, more than 5 s after it began", "a asks; b starts, its log in other words; look soon; b goes to A; b goes back; b lets go; look late", 'a', done, ""},
		{"one at its start screen has ended, and none can be asked for", "b starts, its redraw line in other words; look soon; b ends; look, none can be asked for", 'a', unknown, noneAsked},
		{"one at its start screen has ended", "b starts, its redraw line in other words; look soon; b ends; look; look", 'a', unknown, ""},
		{"it has begun one that its log doesn't name, and can't be read", "b starts, its naming line in other words; look soon; b clears; b runs; b can't be read as attn looks", 'b', done, wentUnseen},
		{"it has begun one that its log names, and can't be read", "b starts; look soon; b clears; b runs; b can't be read as attn looks", 'b', done, ""},
		{"one was there, and has begun one that its log doesn't name", "b comes to A, its naming line in other words; look; b clears; look; a replies; look", 'a', unknown, anywhere},
		{"one was there, and has begun one that its log names", "b comes to A; look; b clears; look; a replies; look", 'a', unknown, ""},
		{"one went back from its start screen between two looks, its naming line in other words", "a asks; b starts, its naming line in other words; look late; b goes to A; b goes back; b goes to B; look", 'a', done, ""},
		{"one at its start screen can't be read twice, its naming line in other words", "b starts, its naming line in other words; look late; b can't be read as attn looks; b can't be read as attn looks", 'a', unknown, anywhere},
		{"the same, once", "b starts, its naming line in other words; look late; b can't be read as attn looks", 'a', unknown, ""},
		{"one at its start screen can't be read twice", "b starts; look late; b can't be read as attn looks; b can't be read as attn looks", 'a', unknown, ""},
		{"the same, its log naming none in the words there were", "a asks; b starts, naming none in the words there were; look late; b goes to A; b goes back; b goes to B; look", 'a', done, noWord},
		{"no look at another worked", "b comes to B; b can't be read as attn looks; b can't be read as attn looks", 'a', unknown, cantRead},
		{"one look at another failed", "b comes to B; b can't be read as attn looks", 'a', unknown, ""},
		{"no list after it replied", "look; b comes to A; b goes to B; a replies; look, with no list; look", 'a', unknown, noList},
		{"no list before it replied", "look; b comes to A; b goes to B; look, with no list; a replies; look", 'a', unknown, ""},
		{"none can be asked after, just after one there ended", "look; a goes to B; a ends; b comes to B; look, none can be asked for", 'b', unknown, noneAsked},
		{"they can be asked after, just after one there ended", "look; a goes to B; a ends; b comes to B; look", 'b', unknown, ""},
		{"none can be asked after, and one ended elsewhere", "b comes to B; look; b ends; look, none can be asked for", 'a', unknown, ""},
		{"none can be asked after, long after one there ended", "b comes to A; look; b ends; look; look; a replies; look, none can be asked for", 'a', unknown, ""},
		{"its log has a line with no time, and the first two looks at it fail", twoFail + "look", 'b', unknown, ownUndated},
		{"its log has a line with no time, and the second look at it works", "b comes to B; b logs a line with no time; b can't be read as attn looks; b names it again; b asks; look; look", 'b', unknown, ""},
		{"every line of its log has its time, and the first two looks at it fail", "b comes to B; b can't be read as attn looks; b names it again; b asks; b can't be read as attn looks; look", 'b', unknown, ""},
		{"its own log doesn't tell", "b comes to B, its log elsewhere; look", 'b', unknown, ownWord},
		{"its own log tells", "b comes to B; look", 'b', unknown, ""},
		{"the look at it failed", "look; a can't be read as attn looks", 'a', unknown, ownLook},
		{"its steps can't be read", "look; look, with no steps", 'a', unknown, noSteps},
		{"nothing failed", "look; look", 'a', unknown, ""},
		{"the clock was set back", "look; attn's clock is set back; look", 'a', unknown, oddDate},
		{"one has only just begun", "b starts on B, its log elsewhere; look soon", 'a', unknown, ""},
		{"one began a while ago", "b starts on B, its log elsewhere; look; look; look", 'a', unknown, anywhere},
		{"one that has only just begun was there, and is nowhere", began + "b goes back; b lets go; look soon", 'a', done, justBegan},
		{"one that began a while ago was there, and is nowhere", began + "b goes back; b lets go; look", 'a', done, ""},
		{"one began just before attn restarted", "b starts on B, its log elsewhere; attn restarts; look soon", 'a', unknown, anywhere},
		{"one began just after attn restarted", "attn restarts; b starts on B, its log elsewhere; look soon", 'a', unknown, ""},
		{"one began just before attn restarted, was there, and is nowhere", "a asks; b starts on B, its log elsewhere; attn restarts; b opens; b goes to A; b goes back; b lets go; look soon", 'a', done, ""},
		{"one that has only just begun left an approval, and is nowhere", "b starts on B, its log late; b opens; b goes to A; b asks; b lets go; look soon", 'a', approval, justBegan},
		{"one that was there is nowhere, and a look misses it", "b comes to B, its log elsewhere; look; a asks; b goes to A; b goes back; b lets go; look; look; b is missed as attn looks", 'a', done, noWord},
		{"one that was there is nowhere, and the look after one that missed it", "b comes to B, its log elsewhere; look; a asks; b goes to A; b goes back; b lets go; look; look; b is missed as attn looks; look", 'a', done, ""},
		{"one that was there has let go, and had a lock a look ago", "b comes to B, its log elsewhere; look; a asks; b goes to A; b goes back; b lets go; look", 'a', done, noWord},
		{"one that was there has let go, and had a lock two looks ago", "b comes to B, its log elsewhere; look; a asks; b goes to A; b goes back; b lets go; look; look", 'a', done, ""},
		{"one that began a while ago left an approval, and is nowhere", "b starts on B, its log late; b opens; b goes to A; b asks; b lets go; look", 'a', approval, ""},
		{"one was there, and its log hasn't come yet", tardy + "a asks; look", 'a', done, noWord},
		{"one was there, and its log has come", tardy + "a asks; look; b's log comes; look", 'a', done, ""},
		{"a log came after it had replied", tardy + "look; a replies; look; b's log comes; look", 'a', unknown, lateLog},
		{"a log came before it replied", tardy + "look; b's log comes; look; a replies; look", 'a', unknown, ""},
		{"its own log came, after another had left", late + "look; b runs; b's log comes; look", 'b', unknown, lateLog},
		{"the same, and it has replied since", late + "look; b runs; b's log comes; look; b goes on; look", 'b', unknown, ""},
		{"its own log came, and no other had been there", "b starts on B, its log late; b opens; look; b runs; b's log comes; look", 'b', unknown, ""},
		{"it is to try again, and reads as done", "look; a fails; look", 'a', done, ""},
		{"it is to try again, and reads as an error", "look; a fails; look", 'a', failed, ""},
		{"it was to try again long ago, and reads as work", "look; a fails; look; look minutes later; look minutes later", 'a', busy, ""},
		{"it gave up long ago, and reads as work", "look; a fails; look; a gives up; look; look", 'a', busy, ""},
		{"a subagent of its is to try again, and it reads as done", "look; a starts a subagent; a's subagent fails; look", 'a', done, ""},
		{"a subagent of its was to try again long ago, and it reads as work", "look; a starts a subagent; a's subagent fails; look; look minutes later; look minutes later", 'a', beside, ""},
		{"a subagent of its waits, and it reads as work", "look; a starts a subagent; a's subagent asks next; look", 'a', beside, ""},

		{"another's longer turn ended in an error, and then the clock was set back", longer + "a replies; look; attn's clock is set back; a replies; look", 'a', failed, othersError},
		{"another's longer turn ended in an error", longer + "a replies; look", 'a', failed, ""},
		{"another's longer turn ended in an error, its log elsewhere, and attn has restarted since", "b comes to A, its log elsewhere; b replies; b replies; b fails for good; b ends; a replies; attn restarts; look", 'a', failed, noWord},
		{"the same, and by its log it was there", longer + "a replies; attn restarts; look", 'a', failed, ""},
		{"another's longer turn ended in an error, and its own took more steps", longer + "a replies; look; attn's clock is set back; a replies; a replies; look", 'a', failed, ""},
		{"another's longer turn ended in an error, the clock was set back, and it waits", longer + "a replies; look; attn's clock is set back; a asks; look", 'a', failed, ""},
		{"another's longer turn ended in an error, the clock was set back, and it reads as an approval", longer + "a replies; look; attn's clock is set back; a replies; look", 'a', approval, ""},
		{"another's longer turn ended in a reply, the clock was set back, and it was to try again long ago", farther + "a replies; look; attn's clock is set back; a fails; look; " + minutes + "look", 'a', busy, othersLast},
		{"another's longer turn ended in a reply, and it was to try again long ago", farther + "a replies; look; a fails; look; " + minutes + "look", 'a', busy, ""},
		{"another's longer turn ended in a reply, the clock was set back, and it is to try again", farther + "a replies; look; attn's clock is set back; a fails; look", 'a', done, ""},

		{"it failed once the clock was set back, its log elsewhere", "b comes to B, its log elsewhere; look; attn's clock is set back; b fails; look", 'b', failed, failedOdd},
		{"it failed once the clock was set back, as attn could tell", "look; attn's clock is set back; a fails; look", 'a', failed, ""},
		{"it failed once the clock was set back, and waits", "look; attn's clock is set back; a asks; attn restarts; look", 'a', failed, ""},
		{"it failed once the clock was set back, and that time has passed", "look; attn's clock is set back; look after a sleep; a fails; look", 'a', failed, ""},
		{"it failed, and the clock comes to that time again", "a fails; look; attn's clock is set back; " + minutes + minutes + minutes + "look", 'a', busy, triedAgain},
		{"it failed, and the clock has passed that time again", "a fails; look; attn's clock is set back; " + minutes + minutes + minutes + minutes + "look", 'a', busy, ""},
		{"it failed, and another opens it as attn looks", "look; a fails; b starts on A; b opens as attn looks", 'a', failed, idledBy},
		{"it failed, and another opens it before that", "look; a fails; b starts on A; b opens; look", 'a', failed, ""},

		{"a subagent of another that was killed is at work", stray + "b ends; look; look; a replies; look", 'a', beside, othersSub},
		{"a subagent of another that quit was at work", stray + "b lets go; look; look; a replies; look", 'a', beside, ""},
		{"a subagent of another that was killed is at work, and it waits", stray + "b ends; look; look; a replies; a asks; look", 'a', beside, ""},
		{"a subagent of its does what it did as another left", "a starts a subagent; b comes to A; look; b ends; look; look; a replies; look", 'a', unknown, ownSub},
		{"a subagent of its does something else since", "a starts a subagent; b comes to A; look; b ends; look; look; a replies; a's subagent asks next; look", 'a', unknown, ""},
		{"a subagent of its asks once the clock was set back, its log elsewhere", unheardOf + "b's subagent asks next; look", 'b', done, subBefore},
		{"a subagent of its asks once the clock was set back, and attn restarts once it has come to that time again", "look; attn's clock is set back; a starts a subagent; a's subagent asks next; look minutes later; look minutes later; look minutes later; look minutes later; a replies; attn restarts; look", 'a', done, subBefore},
		{"a subagent of its asks once the clock was set back, and the look at it fails", "look; attn's clock is set back; a starts a subagent; a's subagent asks next; a can't be read as attn looks", 'a', done, subBefore},
		{"a subagent of its asks once the clock was set back, and attn restarts", "look; attn's clock is set back; a starts a subagent; a's subagent asks next; attn restarts; look", 'a', done, ""},
		{"a subagent of its asks once the clock was set back, as attn could tell", "look; attn's clock is set back; a starts a subagent; a's subagent asks next; look", 'a', done, ""},
		{"a subagent of its fails once the clock was set back, its log elsewhere", unheardOf + "b's subagent fails; look", 'b', done, subBefore},
		{"a subagent of its asks", "look; a starts a subagent; a's subagent asks next; look", 'a', done, ""},
		{"a subagent of its worked before the clock was set back, and it asks itself", "look; attn's clock is set back; a starts a subagent; a asks; look", 'a', done, ""},

		{"another rested for hours, and a look misses it", "b comes to A; look after a sleep; a replies; b is missed as attn looks", 'a', done, idleThen},
		{"another rested for hours, a look misses it, and it hasn't replied since", "a asks; b comes to A; look after a sleep; b is missed as attn looks", 'a', done, ""},
		{"another was killed between two looks and is listed still, and no log can be read", "look; b comes to A; b is killed but listed; look, the logs can't be read", 'a', done, unheard},
		{"another was killed between two looks and is listed still", "look; b comes to A; b is killed but listed; look", 'a', done, ""},
		{"one that was there is nowhere, as a look at it works again", "b comes to B, its log elsewhere; look; a asks; b goes to A; b goes back; b lets go; look; b can't be read as attn looks; look", 'a', done, noWord},
		{"the same, at the next look", "b comes to B, its log elsewhere; look; a asks; b goes to A; b goes back; b lets go; look; b can't be read as attn looks; look; look", 'a', done, ""},
		{"one at its start screen goes to a conversation as it comes to another", "b starts, its log in other words; attn restarts; a clears; look; c starts on A; c opens; b goes to B; look", 'c', unknown, anywhere},
		{"one had a conversation before it came to another", "b starts on B, its log in other words; b opens; look; look; a clears; look; c starts on A; c opens; look", 'c', unknown, ""},
		{"it went back while another hadn't been looked at", "b comes to B; a replies; a goes back; look", 'a', unknown, wentBackThen},
		{"it went back alone", "a replies; a goes back; look", 'a', unknown, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				w.clear()
				l, says := newLife(w, false), ""
				moves := strings.Split(tt.moves, "; ")
				for i, move := range moves {
					if i == len(moves)-1 {
						clear(l.passed)
						l.forged = map[byte]node.Run{tt.who: tt.says}
					}
					var can bool
					if can, says = l.do(move); !can {
						t.Fatalf("%q can't happen", move)
					}
				}
				if (says == "") != (tt.limit != "") || tt.limit != "" && !l.passed[tt.limit] {
					t.Errorf("says %q, let pass by %v; want it by %q", says, slices.Collect(maps.Keys(l.passed)), tt.limit)
				}
			})
		})
	}
}

// The judge follows each wait to the worst look at it: no card shows it, for which it knows a limit
// or not, or only the card of another does, which waits for nothing.
func TestTheJudgeOfWaits(t *testing.T) {
	done := node.Run{Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: "turn done"}
	asks := node.Run{Activity: model.ActivityNeedsYou, Because: model.BecauseApproval, Detail: "approve run_command"}
	asks.Conversation.SessionID = convA
	const (
		nameless = "b starts, its log in other words; look; b goes to A; b closes the file; b asks; look"
		failed   = "b comes to B, its log elsewhere; look soon; a asks; b goes to A; b can't be read as attn looks; b closes the file; b replies; look"
	)
	none := fate{hidden: true}
	for _, tt := range []struct {
		name, moves string
		// says is what each is taken to say at the last look.
		says map[byte]node.Run
		want []fate
		// finds says that the last look is one that no limit lets pass.
		finds bool
	}{
		{"its card shows it", "a asks; look", nil, []fate{{}}, false},
		{"no look came to it", "look; a asks; a goes on; look", nil, nil, false},
		{"its card may be right", "a asks; b comes to A; look", nil, []fate{{}}, false},
		{"its card says nothing of it", "a asks; look", map[byte]node.Run{'a': done}, []fate{none}, true},
		{"nor of its subagent's", "a starts a subagent; a's subagent asks next; look", map[byte]node.Run{'a': done}, []fate{none}, true},
		{"it said so a look ago", "a asks; look; look", map[byte]node.Run{'a': done}, []fate{none}, true},
		{"it says so a look later", "look; a asks; a is missed as attn looks; look", nil, []fate{{hidden: true, by: keptWord}}, false},
		{"it has no card by design", "b prints on A; b asks; look", nil, []fate{{hidden: true, by: noAgent}}, false},
		{"its log names nothing in words attn knows", nameless, nil, []fate{{hidden: true, by: noName}}, false},
		{"the same, and another's card says it", nameless, map[byte]node.Run{'a': asks}, []fate{{misplaced: true}}, true},
		{"the same, and then none does", nameless + "; look", nil, []fate{{hidden: true, by: noName}}, false},
		{"that other waits too", "a asks; " + nameless, map[byte]node.Run{'a': asks}, []fate{{}, {hidden: true, by: noName}}, true},
		{"another's card says it, of a conversation elsewhere", "b comes to B; b asks; look", map[byte]node.Run{'a': asks, 'b': done}, []fate{none}, true},
		{"another came as the look at it failed", failed, nil, []fate{{hidden: true, by: failedThen}}, false},
		{"another came, and no look failed", strings.Replace(failed, "b can't be read as attn looks", "look", 1), map[byte]node.Run{'a': done}, []fate{none}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				w.clear()
				l, says := newLife(w, false), ""
				moves := strings.Split(tt.moves, "; ")
				for i, move := range moves {
					if i == len(moves)-1 {
						l.forged = tt.says
					}
					var can bool
					if can, says = l.do(move); !can {
						t.Fatalf("%q can't happen", move)
					}
				}
				order := slices.SortedFunc(maps.Keys(l.waits), func(a, b wait) int { return a.since.Compare(b.since) })
				got := make([]fate, 0, len(order))
				for _, at := range order {
					got = append(got, l.waits[at])
				}
				if !slices.Equal(got, tt.want) || (says != "") != tt.finds {
					t.Errorf("fared as %+v, and it says %q; want %+v, and a finding: %v", got, says, tt.want, tt.finds)
				}
			})
		})
	}
}

// Whatever agys do, and however attn's looks fall and fail:
//   - one that another has been with is unknown until it has replied itself, whether or
//     not a look saw that other, and also to an attn that has only just started;
//   - one that has been with no other, or has replied since, is never unknown, but for as
//     long as attn has no way to know it;
//   - and one that is known reads as what it does.
//
// Only what a limit covers is let pass, and counted.
func TestAtRandom(t *testing.T) {
	const hunts = 8
	var (
		mu     sync.Mutex
		found  = map[string][][]string{} // the walks that went wrong, by what attn said
		bad    = map[bool]int{}
		worst  = map[string]int{} // those that hid a wait or showed an approval for nothing
		passed = map[string]int{}
		had    = map[string]int{seenBeginning: 0, wentSilent: 0, wentLate: 0}
		waits  = map[fate]int{}
		asked  int
	)
	t.Run("walks", func(t *testing.T) {
		for n := range hunts {
			t.Run(strconv.Itoa(n), func(t *testing.T) {
				t.Parallel()
				h := hunt{Rand: rand.New(rand.NewPCG(*walkSeed, uint64(n))), alone: n%4 == 0, aim: visits, passed: map[string]int{}, had: map[string]int{}, waits: map[fate]int{}}
				switch n {
				case hunts - 1:
					h.aim = writtenOver
				case hunts - 2:
					h.aim = beginnings
				case hunts - 3:
					h.aim = failures
				}
				inWorld(t, func(_ *testing.T, w *world) {
					for range *walks / hunts {
						moves, wrong := h.walk(w)
						mu.Lock()
						for says, after := range wrong {
							found[says] = append(found[says], moves[:after])
						}
						for kind := range graver {
							if slices.ContainsFunc(slices.Collect(maps.Keys(wrong)), func(says string) bool { return strings.HasPrefix(says, kind) }) {
								worst[kind]++
							}
						}
						if len(wrong) > 0 {
							bad[h.alone]++
						}
						mu.Unlock()
					}
				})
				mu.Lock()
				for limit, n := range h.passed {
					passed[limit] += n
				}
				for what, n := range h.had {
					had[what] += n
				}
				for f, n := range h.waits {
					waits[f] += n
				}
				asked += h.asked
				mu.Unlock()
			})
		}
	})
	t.Logf("seed %d: of %d walks, %d went wrong with one agy at a time, %d with more; %d hid a wait, %d showed an approval for nothing, %d an error; %d hid a try, %d showed one for longer than 3 minutes", *walkSeed, *walks, bad[true], bad[false], worst[hidesAWait], worst[falseApproval], worst[falseError], worst[hidesATry], worst[tooLong])
	under := 0
	for f, n := range waits {
		if f.hidden && f.by != "" {
			under += n
		}
	}
	t.Logf("of %d waits that a look came to, no card showed %d for which no limit is known, and %d by a limit; %d were only on the card of another", asked, waits[fate{hidden: true}], under, waits[fate{misplaced: true}])
	for _, limit := range slices.Sorted(slices.Values(slices.Concat(mayHide, mayBesides[hidesAWait]))) {
		t.Logf("%d waits on no card: %s", waits[fate{hidden: true, by: limit}], limit)
	}
	for _, limit := range slices.Sorted(maps.Keys(passed)) {
		t.Logf("let pass in %d of %d walks (%.2f in 1,000): %s", passed[limit], *walks, 1000*float64(passed[limit])/float64(*walks), limit)
	}
	for _, what := range slices.Sorted(maps.Keys(had)) {
		t.Logf("in %d of %d walks %s", had[what], *walks, what)
	}
	inWorld(t, func(t *testing.T, w *world) {
		for _, wrong := range slices.Sorted(maps.Keys(found)) {
			orders, shown := found[wrong], map[string]bool{}
			slices.SortFunc(orders, func(a, b []string) int { return cmp.Or(len(a)-len(b), slices.Compare(a, b)) })
			for _, moves := range orders[:min(len(orders), *walkShown)] {
				if _, does := replay(w, moves, wrong); !does {
					shown["not each time: "+strings.Join(moves, "; ")] = true
					continue
				}
				shown[strings.Join(shorter(w, moves, wrong), "; ")] = true
			}
			t.Errorf("in %d walks an agent that %s\n\t%s", len(orders), wrong, strings.Join(slices.Sorted(maps.Keys(shown)), "\n\t"))
		}
	})
}
