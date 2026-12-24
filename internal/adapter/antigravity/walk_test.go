package antigravity

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"maps"
	"math/rand/v2"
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
//   - each numbers its steps by its own memory of the conversation, and writes a
//     step over whatever has that number, but for the row's step type;
//   - going back deletes the steps from there on at once, whoever's they are.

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
	// it changed.
	changed map[string]row
	// alone keeps an agy off a conversation another is on.
	alone bool
	// last is what each run said at the last look, by pid.
	last map[int]node.Run
	// maybe says an agent was in doubt for one that ended before it opened the
	// conversation, and that no look worked at.
	maybe bool
}

// being is an agy: what it does, and what of it attn can have seen.
type being struct {
	name byte
	p    *proc
	// on is the conversation it has open, or is started with and hasn't opened,
	// and came is when it came to it.
	on   string
	came time.Time
	// looked is when this attn last read what it holds open, zero for never yet,
	// last where it was then, and locked that it had the lock there.
	looked       time.Time
	last         string
	locked       bool
	opened, gone bool
	// missing says that a look has found it gone.
	missing bool
	// letGo says it has let go of its files and lives on, and listed that it was
	// killed and the process table has it still.
	letGo, listed bool
	// knows is the conversation as it remembers it.
	knows []*deed
	// at is the step it is at, nil at rest, and left are its commands that run on.
	at   *deed
	left []*deed
	// shared are the conversations another was on while it was, until a look finds
	// it on one more, and visits are those others where it is.
	shared map[string]bool
	visits []*stop
	// ended is an agy started with the conversation it is on, since it came there,
	// that has ended with no look at it that worked, until attn needs to know for
	// certain what it does. missed says that attn knows what this one was started
	// with, and that no look at its files has worked.
	ended  *being
	missed bool
	// told counts what attn needs to know for certain what it does, others having
	// been there: a turn that it begins alone and past their steps, two looks at
	// that, its reply, and a look at that.
	told int
}

// certain is what a being's told comes to.
const certain = 5

// deed is a step as the agy whose it is knows it.
type deed struct {
	idx, kind, said int
	at              time.Time
}

// talk is a conversation's database: its rows, by place.
type talk struct {
	rows map[int]*line
	lock *being
}

// line is a row: its own type and status, and the step whose payload it has.
type line struct {
	kind, status int
	step         deed
}

// stop is the time another agy has a conversation open while one is on it. marks
// are the steps it marked canceled, asked says that it left one that waits, and hid
// is what the one visited waited at when this one took it out of the conversation,
// or spoke, as spoke says, once it was out. seen says a look found it there, or a
// mark of its; logged that one that finds it elsewhere reads in its log that it was
// here; and past that the one visited has replied since it was over.
type stop struct {
	who          *being
	marks        []deed
	hid          []*deed
	over, asked  bool
	spoke, past  bool
	seen, logged bool
}

func (b *being) there() bool { return !b.gone && !b.letGo && !b.listed && b.on != "" }

func (b *being) waits() bool { return b.at != nil && b.at.said == statusWaiting }

func newLife(w *world, alone bool) *life {
	if strings.ContainsAny(w.home, "?#") {
		w.t.Fatalf("no steps can be read under %s", w.home)
	}
	l := &life{w: w, talks: map[string]*talk{}, changed: map[string]row{}, alone: alone, last: map[int]node.Run{}}
	l.start(convA, true)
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

// start starts an agy with conversation id, which it doesn't open yet.
func (l *life) start(id string, tty bool) *being {
	n := len(l.agys)
	p := l.w.agy(100*(n+1), "--conversation", id)
	if !tty {
		p.argv, p.TTY = append(p.argv, "-p", "go on"), ""
	}
	b := &being{name: byte('a' + n), p: p, on: id, shared: map[string]bool{}}
	l.agys = append(l.agys, b)
	return b
}

// open has b open the conversation it is on, more than a second after what was done
// there last: agy's steps don't say which of two agys one from closer by is of.
func (l *life) open(b *being) {
	l.w.pass(openSlack + 100*time.Millisecond)
	t := l.talk(b.on)
	b.opened, b.came, b.knows, b.at, b.left = true, l.w.now, nil, nil, nil
	var marks []deed
	for _, idx := range slices.Sorted(maps.Keys(t.rows)) {
		row := t.rows[idx]
		if (step{status: row.status}).unfinished() {
			row.status = statusCanceled
			marks = append(marks, row.step)
		}
		known := row.step
		b.knows = append(b.knows, &known)
	}
	for _, o := range l.others(b) {
		o.shared[b.on], b.shared[b.on], o.told = true, true, 0
		o.visits, b.visits = append(o.visits, &stop{who: b, marks: marks, logged: true}), append(b.visits, &stop{who: o, logged: true})
	}
	if t.lock == nil {
		t.lock = b
		b.p.holds(b.on)
	} else {
		b.p.reopens()
		b.p.opens(b.on).shows(b.on)
	}
	l.change(b)
}

// leave has b leave its conversation, which it does no more with.
func (l *life) leave(b *being) {
	for _, o := range l.agys {
		for _, v := range o.visits {
			v.over = v.over || o == b || v.who == b
		}
	}
	if t := l.talk(b.on); t.lock == b {
		t.lock = nil
	}
	b.on, b.opened, b.told, b.visits, b.ended, b.knows, b.at, b.left = "", false, 0, nil, nil, nil, nil, nil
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
	l.told(b, func(v *stop) { v.asked, v.spoke = v.asked || d.said == statusWaiting, v.spoke || d.kind == stepReply })
	for _, v := range b.visits {
		v.past = v.past || v.over && d.kind == stepReply
	}
}

// told notes that b has changed the conversation, in each visit it is on.
func (l *life) told(b *being, also func(v *stop)) {
	for _, o := range l.others(b) {
		for _, v := range o.visits {
			if v.who != b || v.over {
				continue
			}
			also(v)
			if row := l.talk(b.on).rows; o.waits() && (row[o.at.idx] == nil || row[o.at.idx].step != *o.at) {
				v.hid = append(v.hid, o.at)
			}
		}
	}
}

func (l *life) adds(b *being, kind, status int) *deed {
	d := &deed{idx: b.next(), kind: kind, said: status, at: l.w.now}
	last := slices.Max(append(slices.Collect(maps.Keys(l.talk(b.on).rows)), -1))
	switch {
	case b.told == certain:
	case kind == stepPrompt && len(l.others(b)) == 0 && last < d.idx:
		b.told = 1
	case kind == stepReply && b.told == certain-2:
		b.told++
	case kind == stepReply:
		b.told = 0
	}
	b.knows = append(b.knows, d)
	l.writes(b, d)
	l.w.pass(5 * time.Millisecond)
	return d
}

// turns has d, a step of b's, become status.
func (l *life) turns(b *being, d *deed, status int) {
	d.said, d.at = status, l.w.now
	l.writes(b, d)
	l.w.pass(5 * time.Millisecond)
}

// save writes out what has changed since the last time: conversations' steps, and
// what agy's list says of them.
func (l *life) save() {
	for _, id := range slices.Sorted(maps.Keys(l.changed)) {
		name, t := stepsName(id), l.talk(id)
		if l.w.dbs[name] == nil {
			l.w.makeDB(name, "conversation-1.6.4.sql")
		}
		query, args := "BEGIN; DELETE FROM steps;", []any(nil)
		if len(t.rows) > 0 {
			query += "INSERT INTO steps (idx, step_type, status, step_payload) VALUES " + strings.TrimSuffix(strings.Repeat("(?, ?, ?, ?),", len(t.rows)), ",") + ";"
		}
		for idx, row := range t.rows {
			d := row.step
			payload := at(d.at, idx, d.kind, d.said)
			if d.kind == stepTool {
				payload = payload.calls("run_command")
			}
			args = append(args, idx, row.kind, row.status, payload.payload())
		}
		l.w.exec(name, query+"COMMIT;", args...)
		l.w.summary(id, l.changed[id])
	}
	clear(l.changed)
}

// change notes that b's conversation has changed, by b.
func (l *life) change(b *being) {
	r := row{busy: b.at != nil || len(b.left) > 0}
	if b.at != nil {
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
		{"look late", "attn restarts", "look, with no list", "look, with no steps", "look, none can be asked for"},
	}
	agysMoves = [5][2][]string{
		{{"asks", "runs", "replies", "asks past it"}, {"goes on", "asks next", "is answered", "stops", "leaves it", "'s command ends", "cancels many"}},
		{{"goes back"}, {"goes back far"}},
		{{"ends", "goes to A", "goes to B"}, {"clears", "clears and keeps the file", "lets go", "is killed but listed"}},
		{{cantBeRead}, {"is reaped", "closes the file"}},
		{{"opens"}, {"opens as attn looks"}},
	}
	newMoves = [2][]string{{"comes to A", "comes to B", "starts on A"}, {"prints on A", startsInALook}}
)

const (
	cantBeRead    = "can't be read as attn looks"
	startsInALook = "starts on A as attn looks"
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
// a time no look at one of them works.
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
			if move != "look" {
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
	ways := [][]string{{startsInALook, "opens"}, {"comes to A"}, {"comes to B", "look", "goes to A"}, {"starts on A", "opens"}, {"prints on A"}}
	visit := func(b byte, when span, ways [][]string, deeds ...span) {
		comes := ways[r.IntN(len(ways))]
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
				look = string(rune(name)) + " " + cantBeRead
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
			l.start(convA, true)
			l.w.pass(5 * time.Millisecond)
		}
		return true, l.attn("look", nil)
	}
	if slices.Contains(newMoves[0], what) || slices.Contains(newMoves[1], what) {
		id := convA
		if strings.HasSuffix(what, "B") {
			id = convB
		}
		if int(name-'a') != len(l.agys) || l.alone && slices.ContainsFunc(l.agys, func(o *being) bool { return o.there() && o.on == id }) {
			return false, ""
		}
		b := l.start(id, !strings.HasPrefix(what, "prints"))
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
	if can = l.acts(b, what); can && b.there() && b.opened {
		l.change(b)
	}
	return can, ""
}

// acts has b do what, and reports whether it can.
func (l *life) acts(b *being, what string) bool {
	rest, running := b.there() && b.opened && b.at == nil, b.there() && b.at != nil && b.at.said == statusRunning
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
	case "asks next", "goes on", "stops":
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
		b.told, b.knows, b.left = 0, slices.DeleteFunc(b.knows, before), slices.DeleteFunc(b.left, before)
		maps.DeleteFunc(l.talk(b.on).rows, func(idx int, _ *line) bool { return idx >= cut })
		l.told(b, func(*stop) {})
	case "clears", "clears and keeps the file", "goes to A", "goes to B":
		id := map[string]string{"goes to A": convA, "goes to B": convB}[what]
		if id == "" {
			id = fmt.Sprintf("000000ff-0000-4000-8000-%012d", len(l.talks))
		}
		if !rest || id == b.on || l.alone && slices.ContainsFunc(l.agys, func(o *being) bool { return o.there() && o.on == id }) {
			return false
		}
		was := b.on
		l.leave(b)
		b.on = id
		if l.open(b); what == "clears and keeps the file" {
			b.p.opens(was)
		}
	case "lets go":
		if !b.there() {
			return false
		}
		l.leave(b)
		b.letGo = true
		b.p.reopens()
		b.p.ends()
	case "ends", "is killed but listed":
		if b.gone || b.listed || what != "ends" && b.letGo {
			return false
		}
		if !b.letGo {
			l.leave(b)
		}
		if b.gone = what == "ends"; b.gone {
			l.ends(b)
			break
		}
		b.listed = true
		b.p.openErr, b.p.argsErr = platform.ErrNoProcess, platform.ErrNoProcess
	case "is reaped":
		if !b.listed || b.gone {
			return false
		}
		b.gone = true
		l.ends(b)
	case "closes the file":
		if !b.there() || !b.opened {
			return false
		}
		b.p.closes(stepsEnd)
	default:
		panic("no such move: " + what)
	}
	return true
}

// ends has b be gone from the process table.
func (l *life) ends(b *being) {
	l.w.end(b.p.PID)
	for _, o := range l.agys {
		if !b.missed || !o.there() || !o.opened || o.on != b.p.argv[2] || b.p.Start.Before(o.came) {
			continue
		}
		o.ended, o.told = b, 0
		for _, v := range o.visits {
			v.seen = v.seen || v.who == b
		}
	}
}

// attn is a move of attn's, at which the files of unread, if any, can't be read.
func (l *life) attn(move string, unread *being) (wrong string) {
	l.save()
	noSteps := false
	switch move {
	case "attn restarts":
		l.w.restart()
		clear(l.last)
		for _, b := range l.agys {
			b.looked, b.told, b.ended, b.missed = time.Time{}, 0, nil, false
			for _, v := range b.visits { // the new one hasn't seen it
				v.seen, v.logged = false, false
			}
		}
		return ""
	case "look soon":
		l.w.pass(250 * time.Millisecond)
	case "look late":
		l.w.pass(15 * time.Second)
	default:
		l.w.pass(2 * time.Second)
	}
	switch move {
	case "look, with no list":
		l.w.listErr = errors.New("made up")
		defer func() { l.w.listErr = nil }()
	case "look, none can be asked for":
		l.w.infoErr = errors.New("made up")
		defer func() { l.w.infoErr = nil }()
	case "look, with no steps":
		noSteps = true
		l.rename("steps", "other")
		defer l.rename("other", "steps")
	}
	began, there, locked := l.w.now, map[*being]bool{}, map[*being]bool{}
	for _, b := range l.agys {
		there[b], locked[b] = b.there() && b.opened, b.on != "" && l.talk(b.on).lock == b
	}
	obs, err := l.w.a.Observe(l.w.t.Context())
	synctest.Wait()
	if err != nil {
		return ""
	}
	for _, b := range l.agys {
		if _, listed := there[b]; !listed { // it came once they were
			continue
		}
		b.missed = b.missed || b == unread && b.looked.IsZero()
		if b != unread && !b.listed {
			b.missed = false
			b.looked, b.last, b.locked = l.w.now, b.on, locked[b]
			// What another left there waiting, it finds as it comes back.
			maps.DeleteFunc(b.shared, func(id string, _ bool) bool {
				return id != b.on && !slices.ContainsFunc(slices.Collect(maps.Values(l.talk(id).rows)), func(r *line) bool { return r.step.said == statusWaiting })
			})
		}
	}
	runs := map[int]node.Run{}
	for _, r := range obs.Runs {
		runs[r.PID] = r
	}
	for _, o := range l.agys { // one that it couldn't look at, or that has just gone, can have been anywhere
		looked := o.gone && o.missing || !o.gone && !o.listed && o != unread
		o.missing = o.gone
		for _, b := range l.agys {
			if b != o && !looked && b.told < certain {
				b.told = 0
			}
		}
	}
	l.sees(began, there, unread, noSteps, runs)
	for _, b := range l.agys {
		if r, ok := runs[b.p.PID]; ok && b.there() && b.opened {
			wrong = cmp.Or(wrong, l.judges(b, r, b == unread || noSteps))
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

// sees notes what a look can have found of the visits, by who was there as it
// began, and runs, what it says.
func (l *life) sees(began time.Time, there map[*being]bool, unread *being, noSteps bool, runs map[int]node.Run) {
	for _, b := range l.agys {
		detail := runs[b.p.PID].Detail
		read := !noSteps && detail != "" && detail != unknownShared && detail != unknownSecond && detail != unknownMaybe
		for _, v := range b.visits {
			switch on := !v.over && there[v.who]; {
			case v.who.gone, v.who.listed, v.who.came.After(began) && !v.over:
			case v.who == unread:
			case on, v.logged:
				v.seen = true
			}
			for _, d := range v.marks {
				if row := l.talk(b.on).rows[d.idx]; read && row != nil && row.step == d && row.status == statusCanceled {
					v.seen = true
				}
			}
		}
	}
}

// judges is what r, of b, says that it must not. stale says that this look didn't
// read all of b, so that r can be from the one before.
func (l *life) judges(b *being, r node.Run, stale bool) string {
	reads := said(r)
	waits := r.Because == model.BecauseApproval || r.Because == model.BecauseQuestion || r.Because == model.BecauseDialog
	is := saysDone
	switch {
	case b.waits():
		is = saysApproval
	case b.at != nil:
		is = saysBusy
	}
	excused := func(by func(v *stop) bool) bool {
		return slices.ContainsFunc(b.visits, func(v *stop) bool { return !v.seen && by(v) })
	}
	unread := func(o *being) bool {
		switch {
		case o == b, o.gone:
			return false
		case o.looked.IsZero():
			return slices.Contains(o.p.argv, b.on)
		}
		hasLock := l.talk(b.on).lock == b // so o, if it had it, has left
		return o.looked.Before(l.w.now) && o.last == b.on && (!o.locked || !hasLock)
	}
	doubt, may := r.Detail == unknownLeft || r.Detail == unknownShared, r.Detail == unknownMaybe
	if b.told == certain {
		b.ended = nil
	}
	seen := slices.ContainsFunc(b.visits, func(v *stop) bool { return v.seen && !v.past })
	switch second := r.Detail == unknownSecond; {
	case b.looked.Before(b.came): // it says where attn last saw it
		return ""
	case may && stale && b.shared[b.on]:
		return ""
	case may && (b.ended == nil || !b.shared[b.on] && !b.ended.came.IsZero()):
		return "no other can have been with unseen, and reads: " + reads
	case may && !b.shared[b.on] && (stale || b.told < certain-1):
		l.maybe = true // the one doubt there is with nobody there
		return ""
	case doubt && !b.shared[b.on], second && !slices.ContainsFunc(l.agys, unread):
		return "shared with nobody, and reads: " + reads
	case second, stale && !seen:
		return ""
	case !stale && b.told > 0 && b.told != certain-2:
		b.told = min(b.told+1, certain)
	}
	switch {
	case b.told == certain && l.talk(b.on).lock == b && !strings.HasPrefix(reads, is) && (len(b.left) == 0 || reads != saysBusy):
		return "attn has seen a turn of, is: " + is + ", and reads: " + reads
	case r.Activity == model.ActivityUnknown:
		return ""
	case b.waits() && !waits && !excused(func(v *stop) bool { return slices.Contains(v.hid, b.at) }):
		return "waits, and reads: " + reads
	case !b.waits() && waits && !excused(func(v *stop) bool { return v.asked }):
		return "doesn't wait, and reads: " + reads
	case seen && (b.waits() || !excused(func(v *stop) bool { return v.spoke })):
		return "was seen with another and hasn't replied since, is: " + is + ", and reads: " + reads
	case !b.shared[b.on] && len(b.left) == 0 && (r.Activity == model.ActivityRunning) != (is == saysBusy):
		return "shared with nobody, is: " + is + ", and reads: " + reads
	}
	return ""
}

// play makes the moves next gives, "" at the end, last being the one before if it
// could happen. It returns those that did, with how many of them it took to each
// thing attn said that it must not, and ends early at until.
func play(t *testing.T, alone bool, until string, next func(l *life, last string) string) (moves []string, wrong map[string]int) {
	wrong = map[string]int{}
	inWorld(t, func(_ *testing.T, w *world) {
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
	})
	return moves, wrong
}

// replay plays moves, but for those that can't happen, and reports whether they
// come to wrong.
func replay(t *testing.T, moves []string, wrong string) (played []string, does bool) {
	i := -1
	played, says := play(t, false, wrong, func(*life, string) string {
		if i++; i < len(moves) {
			return moves[i]
		}
		return ""
	})
	return played, says[wrong] > 0
}

// shorter is the fewest of moves found that still come to wrong, with as few agys
// as that takes.
func shorter(t *testing.T, moves []string, wrong string) []string {
	try := func(less []string) bool {
		played, does := replay(t, less, wrong)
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

// hunt makes walks, each from a mix of its own, or aimed.
type hunt struct {
	*rand.Rand
	alone bool
	// maybe counts the walks that came to life.maybe.
	maybe int
}

// walk makes one, and returns its moves and what went wrong, as play does.
func (h *hunt) walk(t *testing.T) ([]string, map[string]int) {
	var aimed, calm []string
	done, maybe := 0, false
	of, most := newMix(h.Rand), *walkLen
	if !h.alone && h.IntN(8) > 0 {
		aimed, most = visits(h.Rand), 0
	}
	moves, wrong := play(t, h.alone, "", func(l *life, last string) string {
		if last != "" {
			done++
		}
		maybe = l.maybe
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
	if maybe {
		h.maybe++
	}
	return moves, wrong
}

// Orders that a walk seldom comes to, each with what the last look says.
func TestOrders(t *testing.T) {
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
			"a asks; look; b comes to A; b goes back; b can't be read as attn looks; b ends; look; look", map[byte]string{'a': maybe}},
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
			"a replies; b comes to A; look; b replies; b runs; b ends; look; a replies; look; look", map[byte]string{'a': left}},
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
		{"another waited there while it was elsewhere",
			"a clears and keeps the file; b comes to A; b asks; b ends; a goes to A; look; look", map[byte]string{'a': saysDone}},
		{"it was in doubt, goes elsewhere and comes back",
			"b comes to A; look; b ends; look; a goes to B; look; a goes to A; look; look", map[byte]string{'a': saysDone}},
		{"it goes elsewhere, is replaced for a while, and comes back",
			"a lets go; b comes to A; look; b clears; c prints on A; b can't be read as attn looks; c ends; b goes to A; look; look", map[byte]string{'b': saysDone}},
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
		played, wrong := play(t, false, "", func(l *life, _ string) string {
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

// Whatever agys do, and however attn's looks fall and fail:
//   - one that attn has seen another with is unknown until it has replied itself,
//     but for a reply of one that no look saw, and only while it doesn't wait;
//   - one that has shared its conversation with no other is never in doubt for
//     another's sake, but for one started with it that ended before it opened it,
//     and that no look worked at; nor said to work or to rest where it doesn't;
//   - one that waits for you never reads as done, idle or at work, unless another
//     has been there that no look saw and that left no mark;
//   - and one that doesn't wait never reads as if it did, but for the same.
func TestAtRandom(t *testing.T) {
	const hunts = 8
	var (
		mu    sync.Mutex
		found = map[string][][]string{} // the walks that went wrong, by what attn said
		bad   = map[bool]int{}
		maybe int
	)
	t.Run("walks", func(t *testing.T) {
		for n := range hunts {
			t.Run(strconv.Itoa(n), func(t *testing.T) {
				t.Parallel()
				h := hunt{Rand: rand.New(rand.NewPCG(*walkSeed, uint64(n))), alone: n%4 == 0}
				for range *walks / hunts {
					moves, wrong := h.walk(t)
					mu.Lock()
					for says, after := range wrong {
						found[says] = append(found[says], moves[:after])
					}
					if len(wrong) > 0 {
						bad[h.alone]++
					}
					mu.Unlock()
				}
				mu.Lock()
				maybe += h.maybe
				mu.Unlock()
			})
		}
	})
	t.Logf("in %d of %d walks an agent was in doubt for one that never opened its conversation, and that no look worked at", maybe, *walks)
	for _, wrong := range slices.Sorted(maps.Keys(found)) {
		orders, shown := found[wrong], map[string]bool{}
		slices.SortFunc(orders, func(a, b []string) int { return cmp.Or(len(a)-len(b), slices.Compare(a, b)) })
		for _, moves := range orders[:min(len(orders), *walkShown)] {
			if _, does := replay(t, moves, wrong); !does {
				shown["not each time: "+strings.Join(moves, "; ")] = true
				continue
			}
			shown[strings.Join(shorter(t, moves, wrong), "; ")] = true
		}
		t.Errorf("in %d walks an agent that %s\n\t%s", len(orders), wrong, strings.Join(slices.Sorted(maps.Keys(shown)), "\n\t"))
	}
	if len(bad) > 0 {
		t.Errorf("of %d walks, %d went wrong with one agy at a time, %d with more", *walks, bad[true], bad[false])
	}
}
