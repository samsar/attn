package antigravity

import (
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal/locate"
)

// two is a conversation with two agys on it, each doing as agy does: ours, that
// attn looks at, and another that comes and goes.
type two struct {
	now   time.Time
	steps []step
	// came is when ours came, and left a command of its that runs on after its reply,
	// -1 for none.
	came      time.Time
	ours, its spot
	left      int
	// there says the other is, and asked that its prompt is there, and no more.
	there, asked bool
	// other is what the other's log says, and was when it last did something there.
	other logRead
	was   time.Time
	// gone are the logs of those that came before that, and before when was was as a
	// look began that it came during.
	gone   []logRead
	before time.Time

	// p is ours and q the other as attn knows them, looks counts its looks, and read is
	// the newest reply it has read.
	p     agy
	q     *agy
	looks int
	read  time.Time
}

// spot is the step an agy is at, and its status, 0 for none. The step is -1 once
// the other has gone back in the conversation, and taken it away.
type spot struct{ step, status int }

var twoMoves = []string{
	"look", "look, as it comes", "attn starts anew",
	"we ask", "we run", "we reply", "we leave a command", "we ask past it", "we are answered", "we go on", "we go back", "we are resumed",
	"it comes", "it asks", "it runs", "it replies", "it goes on", "it goes back", "it cancels many", "it goes", "it is killed",
}

// play has move happen, and reports whether it can.
func (g *two) play(move string) bool {
	g.now = g.now.Add(lastSteps + time.Second)
	if strings.HasPrefix(move, "it ") {
		if g.there == (move == "it comes") {
			return false
		}
		if move != "it is killed" { // which it does nothing at
			g.was, g.other.written = g.now, g.now
		}
	}
	switch move {
	case "look":
	case "look, as it comes": // after attn looked who is there, and was asked
		if g.there {
			return false
		}
		g.before = g.was
		g.comes()
		g.add(stepPrompt, statusDone)
		g.asked, g.was = true, g.now
	case "attn starts anew":
		g.p, g.looks, g.read, g.was = agy{}, 0, time.Time{}, g.other.written
		g.other.anew()
		for i := range g.gone {
			g.gone[i].anew()
		}
	case "we ask":
		return g.begin(&g.ours, statusWaiting)
	case "we run":
		return g.begin(&g.ours, statusRunning)
	case "we reply":
		return g.begin(&g.ours, statusDone)
	case "we leave a command":
		if g.left >= 0 || !g.begin(&g.ours, statusRunning) {
			return false
		}
		g.left, g.ours = g.ours.step, spot{}
		g.add(stepReply, statusDone)
	case "we ask past it":
		if g.left >= 0 || g.ours.status != statusRunning {
			return false
		}
		g.left, g.ours = g.ours.step, spot{g.add(stepTool, statusWaiting), statusWaiting}
	case "we are answered":
		if g.ours.status != statusWaiting {
			return false
		}
		g.write(&g.ours, statusRunning)
	case "we go on":
		return g.goOn(&g.ours)
	case "we go back":
		return g.goBack(&g.ours, &g.its)
	case "we are resumed": // by an agy of its own, ours having been killed
		if g.there || len(g.steps) == 0 {
			return false
		}
		g.mark()
		g.p, g.ours, g.its, g.came, g.left, g.read = agy{}, spot{}, spot{}, g.now, -1, time.Time{}
	case "it comes":
		g.comes()
	case "it goes", "it is killed":
		g.there, g.asked, g.its = false, false, spot{}
		if n := g.other.named[convA]; move == "it goes" {
			n.left, n.after, g.other.quits = g.now, g.other.look, true
			g.other.named = map[string]naming{convA: n}
		}
	case "it asks":
		return g.begin(&g.its, statusWaiting)
	case "it runs":
		return g.begin(&g.its, statusRunning)
	case "it replies":
		return g.begin(&g.its, statusDone)
	case "it goes on":
		return g.goOn(&g.its)
	case "it goes back":
		return g.goBack(&g.its, &g.ours)
	case "it cancels many":
		if g.its.status != 0 {
			return false
		}
		for range 64 {
			g.add(stepTool, statusCanceled)
		}
	}
	return true
}

// anew has r be as another attn reads it.
func (r *logRead) anew() {
	r.look, r.ended = 0, time.Time{}
	if n, ok := r.named[convA]; ok {
		n.after = 0
		r.named = map[string]naming{convA: n}
	}
}

func (g *two) comes() {
	g.there = true
	g.mark()
	if g.other.name != "" {
		g.gone = append(g.gone, g.other)
	}
	g.other = logRead{
		name: fmt.Sprintf("cli-%d.log", 2+len(g.gone)), whole: true, version: "1.6.4", look: g.looks, written: g.now, shows: convA,
		named: map[string]naming{convA: {first: g.now, last: g.now, after: g.looks}},
	}
}

// mark is what an agy does as it opens a conversation.
func (g *two) mark() {
	for i := range g.steps {
		if g.steps[i].unfinished() {
			g.steps[i].status = statusCanceled
		}
	}
}

func (g *two) add(kind, status int) int {
	g.steps = append(g.steps, step{idx: int64(len(g.steps)), kind: kind, status: status, said: status, tool: "run_command", at: g.now})
	return len(g.steps) - 1
}

func (g *two) write(who *spot, status int) {
	who.status = status
	if who.step >= 0 {
		o := &g.steps[who.step]
		o.status, o.said, o.at = status, status, g.now
	}
}

// begin has the one that is at who begin a turn that comes to a step with status,
// or to its reply.
func (g *two) begin(who *spot, status int) bool {
	if who.status != 0 {
		return false
	}
	if who != &g.its || !g.asked {
		g.add(stepPrompt, statusDone)
	}
	g.asked = g.asked && who != &g.its
	if status == statusDone {
		g.add(stepReply, statusDone)
	} else {
		*who = spot{g.add(stepTool, status), status}
	}
	return true
}

// goOn has the one that is at who end that step, and its turn.
func (g *two) goOn(who *spot) bool {
	if who.status == 0 {
		return false
	}
	g.write(who, statusDone)
	*who = spot{}
	g.add(stepReply, statusDone)
	return true
}

// goBack has the one that is at who go back to before the last prompt, whoever's
// that was. other is the one it doesn't ask.
func (g *two) goBack(who, other *spot) bool {
	cut := len(g.steps) - 1
	for cut >= 0 && g.steps[cut].kind != stepPrompt {
		cut--
	}
	if cut < 0 || who.status != 0 {
		return false
	}
	g.steps, g.asked = g.steps[:cut], false
	if g.left >= cut {
		g.left = -1
	}
	if other.status != 0 && other.step >= cut {
		other.step = -1
	}
	return true
}

// look is attn's next, and what it says of ours that is wrong, "" for nothing.
func (g *two) look(comes bool) string {
	log := slog.New(slog.DiscardHandler)
	g.looks++
	p := &g.p
	a := &Adapter{
		cfg: Config{Now: func() time.Time { return g.now }, Log: log}, agys: map[string]*agy{"1": p},
		look: g.looks, listed: g.looks, searched: g.now, logs: map[string]logRead{}, words: map[string]bool{"1.6.4": true},
	}
	p.args, p.place, p.heldAt = start{use: useSession}, locate.Place{TTY: "ttys001"}, g.now
	p.held = files{locks: []string{convA}, log: logRead{
		name: "cli-1.log", whole: true, version: "1.6.4", shows: convA, named: map[string]naming{convA: {first: g.came, last: g.came}},
	}}
	if p.seen == nil {
		p.seen = map[string]stay{convA: {after: g.came, by: g.came, look: g.looks}}
	}
	for i := range g.gone {
		if g.gone[i].look = g.looks; g.gone[i].ended.IsZero() {
			g.gone[i].ended = g.now
		}
		a.logs[g.gone[i].name] = g.gone[i]
	}
	if g.other.name != "" && !comes {
		if g.other.look = g.looks; !g.there && g.other.ended.IsZero() {
			g.other.ended = g.now
		}
		a.logs[g.other.name] = g.other
	}
	if g.there && !comes { // and so it reads nothing
		*g.q = agy{args: start{use: useSession}, place: locate.Place{TTY: "ttys002"}, heldAt: g.now, held: files{log: g.other}}
		a.agys["2"], g.was = g.q, g.now
		if a.meet(true); p.other != unknownShared {
			return fmt.Sprintf("%q, with the other there", p.other)
		}
		return ""
	}
	a.meet(true)

	c := conversation{id: convA, row: &summary{id: convA, status: summaryIdle}}
	for _, o := range slices.Backward(g.steps) {
		switch {
		case o.unfinished():
			c.steps.open = append(c.steps.open, o)
		case o.status == statusCanceled:
			c.steps.canceled = append(c.steps.canceled, o)
		}
		if o.kind == stepReply && c.steps.reply == nil {
			c.steps.reply, c.steps.spoke = &o, o.at
		}
		if o.kind == stepPrompt && c.steps.turn == nil {
			c.steps.turn = &o
		}
		if c.steps.last == nil {
			c.steps.last = &o
		}
	}
	a.takeIn(p, convA, told{steps: map[string]conversation{convA: c}})
	says := judge(p.past.live(c), p.stay(convA), g.now)
	if p.past.doubt != "" {
		says = unknown(p.past.doubt)
	}

	is := doing{activity: model.ActivityNeedsYou, because: model.BecauseTurnDone}
	switch g.ours.status {
	case statusRunning:
		is = doing{activity: model.ActivityRunning}
	case statusWaiting:
		is.because = model.BecauseApproval
		if g.ours.step >= 0 {
			is.since = g.steps[g.ours.step].at
		}
	}
	if c.steps.spoke.After(g.read) {
		g.read = c.steps.spoke
	}
	was := g.was
	if comes {
		was = g.before
	}
	known := !was.After(g.came) || g.read.After(was)
	isUnknown := says.activity == model.ActivityUnknown
	same := says.activity == is.activity && says.because == is.because && (is.since.IsZero() || says.since.Equal(is.since))
	switch {
	case known && same, !known && isUnknown:
		return ""
	case comes && known && (isUnknown || !is.waits()): // attn can't know yet that it has come
		return ""
	}
	return fmt.Sprintf("%s %s, where it is %s %s, and that is known: %v", says.activity, says.because, is.activity, is.because, known)
}

// In whatever order two agys come, ask, run a command, reply and go, and wherever
// attn's looks and its restarts fall, attn says nothing of an agent that another was
// with, until it has read a reply of that agent's from after the other went. Then it
// knows, as it always does of an agy that has had no other there.
func TestTwoAgysInAnyOrder(t *testing.T) {
	const moves = 6
	looks := 0
	wrong := map[string][]string{} // the shortest order for each
	var play func(g two, so []string)
	play = func(g two, so []string) {
		for _, move := range twoMoves {
			if n := len(so); slices.Contains(twoMoves[:3], move) && n > 1 && so[n-1] == move && so[n-2] == move {
				continue
			}
			next := g
			next.steps, next.gone, next.p.past.signs = slices.Clone(g.steps), slices.Clone(g.gone), maps.Clone(g.p.past.signs)
			if !next.play(move) {
				continue
			}
			order := append(slices.Clone(so), move)
			if strings.HasPrefix(move, "look") {
				looks++
				if says := next.look(move != "look"); says != "" {
					if was, ok := wrong[says]; !ok || len(order) < len(was) {
						wrong[says] = order
					}
					continue
				}
			}
			if len(order) < moves {
				play(next, order)
			}
		}
	}
	none := two{now: time.Now(), left: -1, q: &agy{}}
	play(none, nil)
	for _, order := range [][]string{ // longer ones that took a rule of their own
		{"look, as it comes", "it runs", "it goes", "look", "we reply", "look", "we go back", "look"},
		{"we ask", "we are resumed", "look, as it comes", "look", "it goes", "look", "we reply", "look"},
		{"we ask", "look", "look, as it comes", "it goes", "look", "look, as it comes", "it replies", "it goes", "look"},
		{"look, as it comes", "look", "it goes", "look", "look, as it comes", "we ask", "it replies", "it goes", "look"},
		{"we leave a command", "look", "we go back", "it comes", "we ask", "it replies", "it goes", "look"},
		{"it comes", "it asks", "we ask", "it goes on", "it goes", "it comes", "it goes", "look"},
		{"we ask", "it comes", "it goes", "look", "it comes", "it replies", "it goes", "look"},
		{"it comes", "look", "we ask", "it replies", "it goes", "look", "it comes", "it goes", "look", "it comes", "it replies", "it goes", "look"},
		{"we run", "look", "it comes", "look", "it replies", "we ask past it", "it goes back", "it goes", "look"},
	} {
		g := none
		for _, move := range order {
			if !g.play(move) {
				t.Fatalf("%v: %s can't happen", order, move)
			}
			if strings.HasPrefix(move, "look") {
				if says := g.look(move != "look"); says != "" {
					wrong[says] = order
				}
			}
		}
	}
	if looks < 50_000 {
		t.Errorf("only %d looks", looks)
	}
	for says, order := range wrong {
		t.Errorf("%s: says %s", strings.Join(order, ", "), says)
	}
}
