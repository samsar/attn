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
)

// two is a conversation with two agys on it, each doing as agy does: ours, that
// attn looks at, and another that comes and goes.
type two struct {
	now   time.Time
	steps []step
	// came is when ours came, spoke when it last replied, and left a command of its
	// that runs on after its reply, -1 for none.
	came, spoke time.Time
	ours, its   spot
	left        int
	// there says the other is, asked that its prompt is there, and no more, and
	// marked when it last marked a step of ours.
	there, asked bool
	marked       time.Time

	p agy // ours, as attn knows it
	// seen says that attn has seen the other there, or its mark, and unseen that it
	// did something since a look last saw it, all since ours last replied alone, and
	// unread that no look has read that reply, which was then the case.
	seen, unseen, unread bool
	// alone counts the looks on end that found nothing of the other, and turn those
	// at the turn ours is in. sure says that attn has to know what ours does.
	alone, turn int
	sure        bool
}

// spot is the step an agy is at, and its status, 0 for none. The step is -1 once
// the other has gone back in the conversation, and taken it away.
type spot struct{ step, status int }

var twoMoves = []string{
	"look", "look, as it comes", "attn starts anew",
	"we ask", "we run", "we reply", "we leave a command", "we ask past it", "we are answered", "we go on", "we go back", "we are resumed",
	"it comes", "it asks", "it runs", "it replies", "it goes on", "it goes back", "it cancels many", "it goes",
}

// play has move happen, and reports whether it can.
func (g *two) play(move string) bool {
	g.now = g.now.Add(time.Minute)
	if strings.HasPrefix(move, "it ") {
		if g.there == (move == "it comes") {
			return false
		}
		g.unseen = g.unseen || move != "it comes" && move != "it goes"
	}
	switch move {
	case "look":
	case "look, as it comes": // after attn looked who is there, and was asked
		if g.there {
			return false
		}
		g.comes()
		g.add(stepPrompt, statusDone)
		g.asked, g.unseen = true, true
	case "attn starts anew":
		g.unseen = g.unseen || g.seen || g.there
		g.p, g.seen, g.alone, g.turn = agy{}, false, 0, 0
		g.sure = g.sure && g.marked.IsZero()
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
		g.replies(&g.ours)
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
		g.unseen = g.unseen || g.unread
		return g.goBack(&g.ours, &g.its)
	case "we are resumed": // by an agy of its own, ours having been killed
		if g.there || len(g.steps) == 0 {
			return false
		}
		g.mark()
		*g = two{now: g.now, came: g.now, steps: g.steps, left: -1, sure: true}
	case "it comes":
		g.comes()
	case "it goes":
		g.there, g.asked, g.its = false, false, spot{}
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

func (g *two) comes() {
	g.there, g.alone, g.turn, g.sure = true, 0, 0, false
	if g.mark() {
		g.marked = g.now
	}
}

// mark is what an agy does as it opens a conversation, and reports whether a step
// from since ours came was unfinished.
func (g *two) mark() (ours bool) {
	for i := range g.steps {
		if g.steps[i].unfinished() {
			g.steps[i].status, ours = statusCanceled, ours || !g.steps[i].at.Before(g.came)
		}
	}
	return ours
}

func (g *two) add(kind, status int) int {
	g.steps = append(g.steps, step{idx: int64(len(g.steps)), kind: kind, status: status, said: status, tool: "run_command", at: g.now})
	return len(g.steps) - 1
}

// replies has the one that is at who reply. A look at ours alone knows that one of
// ours is, if it knew the turn, or no step waited.
func (g *two) replies(who *spot) {
	g.add(stepReply, statusDone)
	if who != &g.ours || g.there {
		return
	}
	waits := slices.ContainsFunc(g.steps, func(o step) bool { return o.waits() && !o.at.Before(g.came) })
	g.sure = g.sure || g.seen && !g.unseen && g.alone > 0 && (g.turn > 1 || !waits)
	g.spoke, g.seen, g.unseen, g.unread = g.now, false, false, g.unseen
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
	if who == &g.ours {
		g.turn = 0
	}
	if who != &g.its || !g.asked {
		g.add(stepPrompt, statusDone)
	}
	g.asked = g.asked && who != &g.its
	if status == statusDone {
		g.replies(who)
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
	g.replies(who)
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
	if g.there && !comes { // attn finds the other there, and reads nothing
		g.seen, g.unseen = true, false
		g.p.doubts(log, unknownLeft, "")
		return ""
	}
	c := conversation{id: convA, row: &summary{id: convA, status: summaryIdle}}
	for _, o := range slices.Backward(g.steps) {
		switch {
		case o.unfinished():
			c.steps.open = append(c.steps.open, o)
		case o.status == statusCanceled:
			c.steps.canceled = append(c.steps.canceled, o)
		}
		if o.kind == stepReply && c.steps.reply == nil {
			c.steps.reply = &o
		}
		if o.kind == stepPrompt && c.steps.turn == nil {
			c.steps.turn = &o
		}
		if c.steps.last == nil {
			c.steps.last = &o
		}
	}
	came := stay{g.came, g.came}
	g.p.seen, g.p.past.alone = map[string]stay{convA: came}, true
	g.p.takeIn(convA, told{steps: map[string]conversation{convA: c}}, log)
	says := judge(g.p.past.live(c), came, g.now)
	if g.p.past.doubt != "" {
		says = unknown(g.p.past.doubt)
	}
	marks := slices.ContainsFunc(c.steps.canceled, func(o step) bool { return o.marked() && !o.at.Before(g.came) })
	if marks && g.marked.After(g.spoke) && !g.seen {
		g.seen, g.alone, g.turn = true, 0, 0
	} else if !comes {
		g.alone, g.turn, g.unread = g.alone+1, g.turn+1, false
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
	same := says.activity == is.activity && says.because == is.because && (is.since.IsZero() || says.since.Equal(is.since))
	switch isUnknown := says.activity == model.ActivityUnknown; {
	case g.sure && same, !g.sure && isUnknown:
		return ""
	case g.sure:
	case g.unseen && (!g.seen || !is.waits() || g.ours.step < 0), !g.seen && same:
		return ""
	}
	return fmt.Sprintf("%s %s, where it is %s %s, and it was seen: %v", says.activity, says.because, is.activity, is.because, g.seen)
}

// In whatever order two agys come, ask, run a command, reply and go, and wherever
// attn's looks and its restarts fall, attn says nothing of an agent once it has seen
// that another was there, until that agent has replied alone. Then it knows, as it
// always does of an agy that has had no other there.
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
			next.steps, next.p.past.signs = slices.Clone(g.steps), maps.Clone(g.p.past.signs)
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
	none := two{now: time.Now(), left: -1, sure: true}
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
