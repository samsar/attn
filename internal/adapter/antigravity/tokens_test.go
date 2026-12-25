package antigravity

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
)

// counter counts as the daemon's passes do: each file on from where it stopped,
// at most so many bytes at a time.
type counter struct {
	shelf
	places map[string]harness.TokenPlace
	sum    harness.TokenDay
	models map[string]int64 // responses by day and model
}

func (s shelf) counter() *counter {
	return &counter{shelf: s, places: map[string]harness.TokenPlace{}, models: map[string]int64{}}
}

// pass reads what is new of conversation id.
func (c *counter) pass(id string, maxBytes int64) {
	c.t.Helper()
	files, err := c.TokenFiles(id, "")
	if err != nil {
		c.t.Fatal(err)
	}
	for _, f := range files {
		for {
			had := c.places[f.Path]
			got, err := c.ReadTokens(id, f, had, time.UTC, maxBytes)
			if err != nil {
				c.t.Fatal(err)
			}
			for _, d := range got.Days {
				c.sum.Responses += d.Responses
				c.sum.Input += d.Input
				c.sum.CacheWrite += d.CacheWrite
				c.sum.CacheRead += d.CacheRead
				c.sum.Output += d.Output
				c.models[d.Day+" "+d.Model] += d.Responses
			}
			if c.places[f.Path] = got.Place; got.Place == had {
				break
			}
		}
	}
}

func (c *counter) want(what string, want harness.TokenDay) {
	c.t.Helper()
	if c.sum != want {
		c.t.Errorf("%s: %+v, want %+v", what, c.sum, want)
	}
}

// inAll is what every response in text used, each line that has one counted.
func inAll(texts ...string) harness.TokenDay {
	var sum harness.TokenDay
	for _, l := range linesOf(strings.Join(texts, "")) {
		if e, ok := parseLine([]byte(l)); ok && e.counts() {
			sum.Responses++
			sum.Input += e.Input
			sum.CacheRead += e.CacheRead
			sum.Output += e.Output
		}
	}
	return sum
}

// anonymous is a transcript from an agy that wrote no ids for its responses.
func anonymous(text string) string {
	var out strings.Builder
	for _, l := range linesOf(text) {
		before, after, ok := strings.Cut(l, `, "response_id": "`)
		if _, rest, had := strings.Cut(after, `"`); ok && had {
			l = before + rest
		}
		out.WriteString(l)
	}
	return out.String()
}

// Every response counts once, one canceled and a compaction's among them, with
// what its cache held apart: however the file is read, a line at a time or all
// at once, over restarts of attn, with ids and without.
func TestTokensOfTheFixtures(t *testing.T) {
	want := map[string]harness.TokenDay{
		"background-and-subagent":     {Responses: 8, Input: 29068, CacheRead: 78419, Output: 1286},
		"blocked-and-killed":          {Responses: 15, Input: 49453, CacheRead: 162085, Output: 4509},
		"question-approvals-canceled": {Responses: 8, Input: 28245, CacheRead: 77025, Output: 1161},
		"rewind-or-compaction":        {Responses: 5, Input: 23186, CacheRead: 45498, Output: 975},
		"tools-canceled":              {Responses: 3, Input: 17408, CacheRead: 21393, Output: 244},
	}
	for _, name := range fixtures {
		for _, ids := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, ids %v", name, ids), func(t *testing.T) {
				text := fixture(t, name)
				if !ids {
					if text = anonymous(text); strings.Contains(text, "response_id") {
						t.Fatal("it still has ids")
					}
				}
				if all := inAll(text); all != want[name] {
					t.Fatalf("the fixture has %+v", all)
				}
				s := newShelf(t)
				grown := s.counter()
				for _, l := range linesOf(text) {
					s.put(convA, l[:len(l)/2])
					grown.pass(convA, 1<<20)
					s.put(convA, l[len(l)/2:])
					grown.pass(convA, 1<<20)
				}
				grown.want("as it grew", want[name])
				grown.pass(convA, 1<<20)
				grown.want("with nothing new", want[name])

				small, once := s.counter(), s.counter()
				small.pass(convA, 1)
				small.want("a line at a time", want[name])
				once.pass(convA, 1<<20)
				once.want("at once", want[name])
				if n := len(once.models); n != 1 || once.models["2026-12-24 gemini-4-hydrogen-low"] != want[name].Responses {
					t.Errorf("by day and model: %v", once.models)
				}
			})
		}
	}
}

// A response written twice is one, as is one written again after a restart.
// After a rewind the steps have their numbers again, and each is one more.
func TestAResponseCountsOnce(t *testing.T) {
	reply := func(step, second int, more ...any) string {
		at := time.Date(2026, 12, 24, 10, 0, second, 0, time.UTC).Format(time.RFC3339)
		l := stepLine(step, lineReply, "DONE", "so", append([]any{"model", "m", "input_tokens", 10, "cache_read_tokens", 5, "output_tokens", 1}, more...)...)
		_, rest, _ := strings.Cut(l, `"created_at":"`)
		_, rest, _ = strings.Cut(rest, `"`)
		return fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"%s"%s`, step, at, rest)
	}
	for _, tt := range []struct {
		name  string
		lines []string
		want  int64
	}{
		{"twice, by its id", []string{reply(1, 1, "response_id", "r1"), reply(1, 2, "response_id", "r1")}, 1},
		{"twice, without one", []string{reply(1, 1), reply(1, 1)}, 1},
		{"after a rewind", []string{reply(1, 1), reply(3, 2), reply(1, 3), reply(3, 4)}, 4},
		{"after a rewind within a second", []string{reply(1, 1, "response_id", "r1"), reply(1, 1, "response_id", "r2")}, 2},
		{"two in turn, twice", []string{reply(1, 1, "response_id", "r1"), reply(2, 2, "response_id", "r2"), reply(1, 1, "response_id", "r1"), reply(2, 2, "response_id", "r2")}, 2},
		{"two in turn, twice, without ids", []string{reply(1, 1), reply(2, 2), reply(1, 1), reply(2, 2)}, 2},
		{"with an id and without", []string{reply(1, 1, "response_id", "r1"), reply(2, 1)}, 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, maxBytes := range []int64{1, 1 << 20} {
				s := newShelf(t)
				s.put(convA, strings.Join(tt.lines, ""))
				c := s.counter()
				c.pass(convA, maxBytes)
				c.want(fmt.Sprintf("%d bytes at a time", maxBytes), harness.TokenDay{Responses: tt.want, Input: 10 * tt.want, CacheRead: 5 * tt.want, Output: tt.want})
				if y, err := s.use(context.Background(), convA); err != nil || y.spent.Tokens() != 16*tt.want {
					t.Errorf("the agent's own count: %+v, %v", y.spent, err)
				}
			}
		})
	}
}

// A fork's file has no line of the conversation it came from, so each counts its
// own. Were its earlier replies there too, they'd count as they did before it.
func TestTokensOfAFork(t *testing.T) {
	first, second := fixture(t, "tools-canceled"), fixture(t, "rewind-or-compaction")
	s := newShelf(t)
	s.put(convA, first)
	c := s.counter()
	c.pass(convA, 1<<20)
	s.put(convB, second)
	c.pass(convA, 1<<20)
	c.pass(convB, 1<<20)
	c.want("with the fork agy makes", inAll(first, second))

	own := stepLine(9, lineReply, "DONE", "its own", "model", "m", "input_tokens", 3, "output_tokens", 1)
	s.put(convC, first+own)
	c.pass(convC, 1<<20)
	c.want("with one that has the earlier replies", inAll(first, second, own))
	more := stepLine(9, lineReply, "DONE", "more", "model", "m", "input_tokens", 7, "output_tokens", 2)
	s.put(convA, more)
	c.pass(convA, 1<<20)
	c.want("as the first goes on", inAll(first, second, own, more))
}

// A fork that has the replies before it counts none of them, however short the
// first line is, and whatever each has after it.
func TestAForkOfAShortBeginning(t *testing.T) {
	first := stepLine(0, linePrompt, "DONE", "go") + reply(1, "m", 10)
	s := newShelf(t)
	c := s.counter()
	s.put(convA, first)
	c.pass(convA, 1<<20)
	own, more := reply(2, "m", 30), reply(2, "m", 40)
	s.put(convB, first+own)
	c.pass(convB, 1<<20)
	s.put(convA, more)
	c.pass(convA, 1<<20)
	c.want("the first and its fork", inAll(first, own, more))
}

// A conversation's files are its own, then its subagents' and theirs; another's
// aren't, nor is a folder without a transcript. One that can't be read fails
// them all.
func TestTokenFiles(t *testing.T) {
	s := newShelf(t)
	s.put(convMain, fixture(t, "background-and-subagent"))
	s.put(convChild, fixture(t, "subagent-child"))
	s.put(convB, strings.ReplaceAll(fixture(t, "subagent-child"), convMain, convChild))
	s.put(convA, fixture(t, "tools-canceled"))
	s.put(convC, "")
	if err := os.MkdirAll(filepath.Join(s.brain, convD), 0o700); err != nil {
		t.Fatal(err)
	}
	files, err := s.TokenFiles(convMain, "")
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(files))
	for _, f := range files {
		rel, err := filepath.Rel(s.brain, f.Path)
		if err != nil || f.Size == 0 || f.Inode == 0 {
			t.Fatalf("%+v, %v", f, err)
		}
		got = append(got, fmt.Sprintf("%s %v", strings.Split(rel, "/")[0], f.Subagents))
	}
	if want := []string{convMain + " false", convChild + " true", convB + " true"}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%v, want %v", got, want)
	}
	c := s.counter()
	c.pass(convMain, 1<<20)
	child := fixture(t, "subagent-child")
	c.want("with its subagents", inAll(fixture(t, "background-and-subagent"), child, child))

	for _, id := range []string{convD + "x", "", "../x"} {
		if files, err := s.TokenFiles(id, ""); err != nil || len(files) > 0 {
			t.Errorf("%q: %v, %v", id, files, err)
		}
	}
	if err := os.RemoveAll(filepath.Join(s.brain, convB)); err != nil {
		t.Fatal(err)
	}
	if files, err := s.TokenFiles(convMain, ""); err != nil || len(files) != 2 {
		t.Errorf("one deleted since they were listed: %d files, %v", len(files), err)
	}
	s.listedAt = time.Time{}
	if files, err := s.TokenFiles(convMain, ""); err != nil || len(files) != 2 || len(s.heads) != 3 {
		t.Errorf("once one is deleted: %d files, %d heads kept, %v", len(files), len(s.heads), err)
	}
	if err := os.MkdirAll(s.transcriptPath(convD), 0o700); err != nil { // a folder in its place
		t.Fatal(err)
	}
	s.listedAt = time.Time{}
	files, err = s.TokenFiles(convMain, "")
	if of, ok := errors.AsType[*harness.TokensError](err); !ok || of.SessionID != convD || strings.Contains(err.Error(), "/") {
		t.Errorf("with one that can't be read: %d files, %v; want it named", len(files), err)
	}
	if err := errors.Join(os.RemoveAll(s.brain), os.WriteFile(s.brain, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	files, err = s.TokenFiles(convMain, "")
	if of, ok := errors.AsType[*harness.TokensError](err); !ok || of.SessionID != "" {
		t.Errorf("without agy's folder: %d files, %v; want none named", len(files), err)
	}
}

// blocks is a context that counts how often it is asked if it is over, which a
// source does before each block it reads.
type blocks struct {
	context.Context
	read *int
}

func (b blocks) Err() error { *b.read++; return b.Context.Err() }

// A transcript that names no model takes one search for it, however many replies
// it has; and one named further on is that of what follows, wherever a read
// begins.
func TestRepliesWithoutAModel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		nameless := func(step int, more ...any) string {
			return stepLine(step, lineReply, "DONE", strings.Repeat("x", blockBytes/8), append(more, "input_tokens", 1, "response_id", fmt.Sprint("r", step))...)
		}
		const replies = 200
		for i := range replies {
			s.put(convA, nameless(i))
		}
		from, err := s.transcript(convA)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = from.Close() })
		read := 0
		r, err := tokenReading{loc: time.UTC}.on(blocks{t.Context(), &read}, from, tokenBytes)
		if err != nil {
			t.Fatal(err)
		}
		if once := int(from.size/blockBytes) + 1; read > 3*once {
			t.Errorf("%d blocks read of a file of %d", read, once)
		}
		if days := r.found().Days; len(days) != 1 || days[0].Model != "" || days[0].Responses != replies {
			t.Errorf("%+v", days)
		}

		s.put(convB, stepLine(0, linePrompt, "DONE", "go")+nameless(1)+stepLine(2, lineReply, "CANCELED", "", "model", "m")+
			nameless(3)+nameless(4, "model", "n")+nameless(5))
		for _, most := range []int64{1, tokenBytes} {
			c := s.counter()
			c.pass(convB, most)
			if want := map[string]int64{"2026-12-24 ": 1, "2026-12-24 m": 1, "2026-12-24 n": 2}; !maps.Equal(c.models, want) {
				t.Errorf("read by %d: %v, want %v", most, c.models, want)
			}
		}
	})
}

// The last response a pass counted is known again however much came after it.
func TestAResponseAgainMuchLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		first := reply(1, "m", 10)
		s.put(convA, first)
		c := s.counter()
		c.pass(convA, 1<<20)
		long := strings.Repeat("x", maxLine/2)
		for i := range 2*scanBytes/len(long) + 1 {
			s.put(convA, stepLine(2+i, lineResult, "DONE", long))
		}
		c.pass(convA, tokenBytes)
		s.put(convA, first)
		c.pass(convA, 1<<20)
		c.want("written again after 8 MB", inAll(first))
	})
}

// The conversations of one pass share a listing, which is made anew for the
// next, and as one is read that was begun since.
func TestAListingOfTheTranscripts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		s.put(convMain, fixture(t, "background-and-subagent"))
		listed := func(want int) {
			t.Helper()
			if files, err := s.TokenFiles(convMain, ""); err != nil || len(files) != want {
				t.Errorf("%d files, %v; want %d", len(files), err, want)
			}
		}
		listed(1)
		s.put(convChild, fixture(t, "subagent-child"))
		listed(1)
		time.Sleep(listedFor)
		listed(2)

		first := fixture(t, "tools-canceled")
		s.put(convA, first)
		c := s.counter()
		c.pass(convA, 1<<20)
		s.put(convB, first) // begun as the other was, and since the listing
		c.pass(convB, 1<<20)
		c.want("a copy made since the listing", inAll(first))
	})
}

// A line still being written waits for its end, one too long is passed over and
// counted as such, and a place that isn't in the file any more is refused.
func TestPlacesInATranscript(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		text := fixture(t, "tools-canceled")
		s.put(convA, text+`{"step_index": 9, "sou`)
		read := func(from harness.TokenPlace) (harness.TokenRead, error) {
			files, err := s.TokenFiles(convA, "")
			if err != nil {
				t.Fatal(err)
			}
			return s.ReadTokens(convA, files[0], from, time.UTC, 1<<30)
		}
		got, err := read(harness.TokenPlace{})
		if err != nil || !got.Unfinished || got.Place.Offset != int64(len(text)) || got.Place.LastResponse != "response-0014" {
			t.Errorf("%+v, %v", got, err)
		}
		huge := strings.Repeat("x", maxLine)
		s.put(convA, "\n"+stepLine(10, lineReply, "DONE", huge, "input_tokens", 5)+strings.Repeat("y", maxLine+1)+"\n"+stepLine(11, lineResult, "DONE", huge))
		if got, err = read(got.Place); err != nil || got.Unfinished || got.Place.Skipped != 3 || len(got.Days) > 0 {
			t.Errorf("past long lines: %+v, %v", got, err)
		}

		place := got.Place
		path := s.transcriptPath(convA)
		if err := os.Truncate(path, 10); err != nil {
			t.Fatal(err)
		}
		if _, err := read(place); !errors.Is(err, harness.ErrPlaceNotOfFile) {
			t.Errorf("cut short: %v", err)
		}
		place.Offset, place.Inode = 5, place.Inode+1
		if _, err := read(place); !errors.Is(err, harness.ErrPlaceNotOfFile) {
			t.Errorf("another file: %v", err)
		}
		f := harness.TokenFile{Path: path}
		if err := os.RemoveAll(s.brain); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ReadTokens(convA, f, harness.TokenPlace{}, time.UTC, 1); !errors.Is(err, harness.ErrPlaceNotOfFile) {
			t.Errorf("gone: %v", err)
		}
		if _, err := s.ReadTokens(convA, harness.TokenFile{Path: "/etc/hosts"}, harness.TokenPlace{}, time.UTC, 1); err == nil || strings.Contains(err.Error(), "/") {
			t.Errorf("a file that isn't one: %v", err)
		}
	})
}

// Days are those where you are. A compaction, which doesn't say its model, is
// the model's of the reply before it, read then or earlier.
func TestDaysAndModels(t *testing.T) {
	s := newShelf(t)
	s.put(convA, stepLine(0, lineReply, "DONE", "a", "model", "first", "input_tokens", 1)+stepLine(1, lineReply, "DONE", "b", "model", "second", "input_tokens", 1))
	files, err := s.TokenFiles(convA, "")
	if err != nil {
		t.Fatal(err)
	}
	west := time.FixedZone("west", -10*3600)
	got, err := s.ReadTokens(convA, files[0], harness.TokenPlace{}, west, 1<<20)
	if err != nil || fmt.Sprint(got.Days) != "[{2026-12-23 first 1 1 0 0 0} {2026-12-23 second 1 1 0 0 0}]" {
		t.Errorf("%v, %v", got.Days, err)
	}
	s.put(convA, stepLine(2, lineCompaction, "DONE", "the summary", "input_tokens", 9, "output_tokens", 4))
	got, err = s.ReadTokens(convA, files[0], got.Place, time.UTC, 1<<20)
	if err != nil || fmt.Sprint(got.Days) != "[{2026-12-24 second 1 9 0 0 4}]" {
		t.Errorf("a compaction: %v, %v", got.Days, err)
	}
}

// What a look at an agent has of its tokens is all it and its subagents used,
// as they grow, and what its last reply read is what its context holds: nothing
// after a compaction, until the next.
func TestWhatAnAgentUses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, ctx := newShelf(t), context.Background()
		if y, err := s.use(ctx, convMain); err != nil || y.model != "" || y.context.Tokens != 0 {
			t.Errorf("before its first step: %+v, %v", y, err)
		}
		main, child := linesOf(fixture(t, "background-and-subagent")), linesOf(fixture(t, "subagent-child"))
		for i, l := range main {
			s.put(convMain, l)
			if i >= 12 && i-12 < len(child) {
				s.put(convChild, child[i-12])
			}
			y, err := s.use(ctx, convMain)
			if err != nil {
				t.Fatal(err)
			}
			want := inAll(strings.Join(main[:i+1], ""), strings.Join(child[:min(max(i-11, 0), len(child))], ""))
			if y.spent == nil || (*y.spent != model.Spent{Input: want.Input, CacheRead: want.CacheRead, Output: want.Output}) {
				t.Fatalf("after line %d: %+v, want %+v", i, y.spent, want)
			}
		}
		y, err := s.use(ctx, convMain)
		if err != nil || y.model != "gemini-4-hydrogen-low" || y.context.Tokens != 2422+12113 || y.context.Window != 0 {
			t.Errorf("%+v, %v", y, err)
		}
		s.put(convMain, stepLine(18, lineCompaction, "DONE", "the summary", "input_tokens", 9, "output_tokens", 4))
		if y, err = s.use(ctx, convMain); err != nil || y.context.Tokens != 0 || y.model == "" {
			t.Errorf("once compacted: %+v, %v", y, err)
		}
		s.put(convMain, stepLine(19, lineReply, "DONE", "on", "model", "another", "input_tokens", 70, "cache_read_tokens", 30))
		if y, err = s.use(ctx, convMain); err != nil || y.context.Tokens != 100 || y.model != "another" {
			t.Errorf("after the next reply: %+v, %v", y, err)
		}
	})
}

// A conversation longer than one look reads shows no tokens until all of it has
// been read once, rather than a count that is short.
func TestALongConversationsTokens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		pad := strings.Repeat("x", maxLine/2)
		want := int64(0)
		for i := range 20 {
			s.put(convA, stepLine(i, lineReply, "DONE", pad, "model", "m", "input_tokens", 1, "response_id", strconv.Itoa(i)))
			want++
		}
		looked := 0
		for {
			y, err := s.use(context.Background(), convA)
			if err != nil {
				t.Fatal(err)
			}
			if looked++; y.spent != nil {
				if y.spent.Tokens() != want || looked < 2 {
					t.Errorf("%d tokens after %d looks, want %d", y.spent.Tokens(), looked, want)
				}
				break
			}
			if looked > 10 {
				t.Fatal("it is never read to its end")
			}
		}
		if got := s.lastModel(context.Background(), convA); got != "m" {
			t.Errorf("its last model is %q", got)
		}
	})
}

// What was read before stays as it was while a read goes on from it, as that one
// may come to nothing.
func TestATallyIsAValue(t *testing.T) {
	s := newShelf(t)
	s.put(convA, stepLine(0, linePrompt, "DONE", "go")+behind(1, convA, "make a"))
	before, err := s.tallied(t.Context(), convA, ask[tally])
	if err != nil {
		t.Fatal(err)
	}
	s.put(convA, heard(2, convA+"/task-1", "Command exited with code 0."))
	after, err := s.tallied(t.Context(), convA, ask[tally])
	if err != nil || before.work.items[0].Status != model.WorkRunning || after.work.items[0].Status != model.WorkFinished {
		t.Errorf("before %+v, after %+v, %v", before.work.items, after.work.items, err)
	}
}

// A transcript cut short and written on is read again from its start, and what
// that says is kept as the file grows past where it was.
func TestATranscriptCutShort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		s.put(convA, reply(1, "m", 1000)+reply(2, "m", 1000)+reply(3, "m", 1000))
		spent := func(want int64) {
			t.Helper()
			y, err := s.use(t.Context(), convA)
			if err != nil || y.spent == nil || y.spent.Tokens() != want {
				t.Errorf("spent %+v, %v; want %d", y.spent, err, want)
			}
		}
		spent(3003)
		if err := os.Truncate(s.transcriptPath(convA), 0); err != nil {
			t.Fatal(err)
		}
		spent(0)
		s.put(convA, reply(1, "m", 10))
		spent(11)
		for i := range 5 {
			s.put(convA, reply(2+i, "m", 10))
		}
		spent(66)

		// So it is with lines as long as those that were there.
		if err := os.Truncate(s.transcriptPath(convA), 0); err != nil {
			t.Fatal(err)
		}
		for i := range int64(8) {
			s.put(convA, reply(1+int(i), "m", 20))
			spent(21 * (i + 1))
		}

		// Where it is as long again by the next look, it tells by where its lines are.
		if err := os.Truncate(s.transcriptPath(convA), 0); err != nil {
			t.Fatal(err)
		}
		s.put(convA, stepLine(1, lineReply, "DONE", strings.Repeat("x", 9999), "input_tokens", 7))
		spent(7)
	})
}

// The last model is the last reply's, as the transcript has it, whatever came
// after, and nothing where there is none.
func TestLastModel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, ctx := newShelf(t), context.Background()
		s.put(convA, fixture(t, "background-and-subagent"))
		s.put(convB, linesOf(fixture(t, "tools-canceled"))[0])
		for id, want := range map[string]string{convA: "gemini-4-hydrogen-low", convB: "", convC: "", "../x": ""} {
			if got := s.lastModel(ctx, id); got != want {
				t.Errorf("%s: %q, want %q", id, got, want)
			}
		}
		s.put(convA, stepLine(18, lineReply, "CANCELED", "", "model", "Another One (High)")+stepLine(19, lineCompaction, "DONE", "summary")+stepLine(20, linePrompt, "DONE", "go"))
		if got := s.lastModel(ctx, convA); got != "Another One (High)" {
			t.Errorf("after a change of model: %q", got)
		}
	})
}
