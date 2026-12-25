package antigravity

import (
	"maps"
	"slices"
	"testing"
	"time"
)

// TestATurnInThePlacesOfTheOthers plays what two real agys did with one conversation
// (1.6.4), at the times and with the log lines they did it: the second comes, has a turn
// and quits, and the first, which never shows it, has its next turn in the same places.
// attn looks as often as with somebody at the board and as seldom as with nobody, from
// four places within that time, and the first stays for two looks more.
func TestATurnInThePlacesOfTheOthers(t *testing.T) {
	type stamped struct { // a status a step got, that long after the start
		status int
		at     time.Duration
	}
	const (
		comes   = 19 * time.Second
		quits   = comes + 28*time.Second
		prompts = quits + 11*time.Second
		replies = prompts + 2744*time.Millisecond
		over    = prompts + 4570*time.Millisecond
	)
	for _, tt := range []struct {
		name string
		// kept says that a row keeps the type of the step that was in its place, subagent
		// that the turn starts one, and restarts that attn does before it.
		kept, subagent, restarts bool
	}{
		{name: "as it was", subagent: true},
		{name: "with no subagent"},
		{name: "in rows that keep their type", kept: true, subagent: true},
		{name: "with attn started again before it", subagent: true, restarts: true},
	} {
		for _, every := range []time.Duration{1, 5, 15} {
			every *= time.Second
			for part := range 4 {
				inWorld(t, func(t *testing.T, w *world) {
					began := w.now
					ends := over + 2*every
					resumed := ends + 11*time.Second
					var rows []written
					// puts has a step of kind at idx, made then, in the place of any there and of
					// those of its own turn.
					puts := func(idx, kind int, made time.Duration, hist ...stamped) {
						meta := stampField(metaMade, began.Add(made))
						if kind == stepTool {
							meta = append(meta, message(metaCall, message(callTool, []byte("run_command")))...)
						}
						s := written{idx: idx, kind: kind, status: statusGenerating}
						for _, h := range hist {
							s.status = h.status
							meta = append(meta, message(metaHistory, message(historyItem, number(itemStatus, h.status), stampField(itemAt, began.Add(h.at))))...)
						}
						s.raw = slices.Concat(number(fieldKind, kind), number(4, s.status), message(fieldMetadata, meta))
						if i := slices.IndexFunc(rows, func(r written) bool { return r.idx == idx }); i >= 0 {
							if tt.kept {
								s.kind = rows[i].kind
							}
							rows[i] = s
						} else {
							rows = append(rows, s)
						}
						w.steps(convA, rows...)
					}
					lists := func(status string, busy bool) {
						w.summary(convA, row{title: "a title", status: status, busy: busy})
					}
					leaves := func(p *proc) {
						p.says("common.go:613", "the session has exited")
						p.says("manager.go:1373", "CLI store manager shutting down")
						p.says("server.go:1653", "Stream goroutine exited for "+convA+", sending completion signal")
						p.ends().says("server.go:7036", "the last of it")
					}
					var first, second *proc
					// Its own, up to a turn in the places it had gone back over.
					first = w.agy(100).redraws("").holds(convA)
					for i, kind := range []int{stepPrompt, stepReply, stepTool, stepReply, stepTool, stepReply, stepTool, stepReply, stepError, stepReply, stepError, stepReply} {
						when := time.Duration(i) * time.Millisecond
						puts(i, kind, when, stamped{statusDone, when})
					}
					puts(6, stepTool, 6*time.Millisecond, stamped{statusRunning, 7 * time.Millisecond}, stamped{statusCanceled, 9 * time.Millisecond})
					puts(12, stepPrompt, 11*time.Millisecond, stamped{statusDone, 24 * time.Millisecond})
					puts(13, stepReply, 31*time.Millisecond, stamped{statusGenerating, 1394 * time.Millisecond}, stamped{statusDone, 1442 * time.Millisecond})
					lists("", false)

					type event struct {
						at time.Duration
						do func()
					}
					events := []event{
						{comes, func() { second = w.agy(200, "--conversation", convA) }},
						{comes + 70*time.Millisecond, func() {
							w.write(second.log, "a line with no prefix\n")
							second.shows(convA).redraws(convA).opens(convA)
						}},
						{comes + 120*time.Millisecond, func() { second.redraws(convA) }},
						// The first has been at rest for 30 s, and closes the file.
						{comes + 12600*time.Millisecond, func() { first.closes("/" + stepsDir + "/") }},
						{comes + 13500*time.Millisecond, func() {
							puts(14, stepPrompt, comes+13500*time.Millisecond, stamped{statusDone, comes + 13510*time.Millisecond})
							puts(15, stepSystem, comes+13520*time.Millisecond, stamped{statusDone, comes + 13520*time.Millisecond})
							lists(summaryRunning, true)
						}},
						{comes + 15*time.Second, func() {
							puts(16, stepReply, comes+13530*time.Millisecond, stamped{statusGenerating, comes + 15*time.Second})
						}},
						{comes + 15100*time.Millisecond, func() {
							puts(16, stepReply, comes+13530*time.Millisecond, stamped{statusGenerating, comes + 15*time.Second}, stamped{statusDone, comes + 15100*time.Millisecond})
							lists("", false)
						}},
						{quits, func() {
							leaves(second)
							second.closes("/" + stepsDir + "/")
							w.closeDB(convA)
						}},
						{quits + 50*time.Millisecond, func() { w.end(200) }},
						{prompts, func() {
							first.opens(convA)
							puts(14, stepPrompt, prompts, stamped{statusDone, prompts + 8*time.Millisecond})
							lists(summaryRunning, true)
						}},
						{prompts + 1300*time.Millisecond, func() {
							puts(15, stepReply, prompts+15*time.Millisecond, stamped{statusGenerating, prompts + 1300*time.Millisecond})
						}},
						{replies, func() {
							puts(15, stepReply, prompts+15*time.Millisecond, stamped{statusGenerating, prompts + 1300*time.Millisecond}, stamped{statusDone, replies})
							puts(16, stepTool, prompts+1300*time.Millisecond, stamped{statusRunning, replies}, stamped{statusDone, replies + 10*time.Millisecond})
						}},
						{replies + 20*time.Millisecond, func() {
							if !tt.subagent {
								return
							}
							first.opens(convB)
							w.steps(convB, at(w.now, 0, stepSystem, statusDone), at(w.now, 1, stepReply, statusGenerating))
							w.summary(convB, row{parent: convA, status: summaryRunning, busy: true})
						}},
						{over, func() {
							puts(17, stepReply, replies+15*time.Millisecond, stamped{statusGenerating, over - 50*time.Millisecond}, stamped{statusDone, over})
							lists("", tt.subagent)
						}},
						{ends, func() {
							leaves(first)
							if tt.subagent {
								w.steps(convB, at(began.Add(replies), 0, stepSystem, statusDone), at(w.now, 1, stepReply, statusCanceled, 8, 6))
								w.summary(convB, row{parent: convA})
								w.closeDB(convB)
							}
							lists("", false)
							w.closeDB(convA)
							w.end(100)
						}},
						{resumed, func() {
							first = w.agy(101, "--conversation", convA).holds(convA).redraws(convA)
							w.steps(convA, rows...)
						}},
					}
					if tt.restarts {
						events = slices.Insert(events, slices.IndexFunc(events, func(e event) bool { return e.at == prompts }), event{quits + 5*time.Second, w.restart})
					}
					after := saysDone
					if tt.subagent {
						after = "running | " + detailBackground
					}
					// told is what attn says from the second look after each time on.
					told := []struct {
						from time.Duration
						want map[int]string
					}{
						{0, map[int]string{100: saysDone}},
						{comes, map[int]string{100: saysShared, 200: saysShared}},
						{quits, nil}, // the second is still in the process table
						{quits + 50*time.Millisecond, map[int]string{100: saysLeft}},
						{prompts + 1300*time.Millisecond, nil}, // its reply begins, which may do
						{replies, map[int]string{100: saysBusy}},
						{over, map[int]string{100: after}},
						{ends, map[int]string{}},
						{resumed, map[int]string{101: saysDone}},
					}
					for now := time.Duration(part)*every/4 + 2*time.Second; now < resumed+3*every; now += every {
						for len(events) > 0 && events[0].at <= now {
							w.now = began.Add(events[0].at)
							events[0].do()
							events = events[1:]
						}
						w.now = began.Add(now)
						got, i := w.saying(), 0
						for i+1 < len(told) && told[i+1].from <= now {
							i++
						}
						if want := told[i].want; want != nil && told[i].from <= now-every && !maps.Equal(got, want) {
							t.Errorf("%s, a look every %v, part %d: %v after the start it says %v, want %v", tt.name, every, part, now, got, want)
						}
					}
				})
			}
		}
	}
}
