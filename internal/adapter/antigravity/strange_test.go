package antigravity

import (
	"errors"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/node"
)

// strangely is text as an agy might write it that names its steps another way.
func strangely(text string) string { return strings.ReplaceAll(text, `"step_index"`, `"index"`) }

const cantMakeOut = "error: agy writes its transcripts in a way this attn doesn't know, "

// readTokens reads conversation id's tokens on from place.
func (s shelf) readTokens(id string, place harness.TokenPlace) (harness.TokenRead, error) {
	s.t.Helper()
	got, _, err := s.readSome(id, place, 4<<20)
	return got, err
}

// readSome reads as many as maxBytes has, and says whether there is more to read.
func (s shelf) readSome(id string, place harness.TokenPlace, maxBytes int64) (_ harness.TokenRead, more bool, err error) {
	s.t.Helper()
	files, err := s.TokenFiles(id, "")
	if err != nil || len(files) == 0 {
		s.t.Fatalf("%d files, %v", len(files), err)
	}
	got, err := s.ReadTokens(id, files[0], place, time.UTC, maxBytes)
	return got, err == nil && got.Place.Offset < files[0].Size && !got.Unfinished, err
}

// restarted is s with nothing kept, as after a restart of attn.
func (s shelf) restarted() shelf {
	brain := s.brain
	s.transcripts = newShelf(s.t).transcripts
	s.brain = brain
	return s
}

// A transcript attn can make out none of says so, once, wherever a client is; nothing
// is told of what it uses or runs, and its tokens wait for an attn that knows it.
func TestATranscriptWrittenAnotherWay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, c := newShelf(t), screen{}
		s.put(convA, "")
		c.take(s.page(node.TranscriptQuery{SessionID: convA}))
		for _, l := range linesOf(strangely(fixture(t, "background-and-subagent"))) {
			s.put(convA, l)
			s.follow(&c, convA, 1)
		}
		wantShown(t, "followed", c.records, cantMakeOut)
		whole := s.page(node.TranscriptQuery{SessionID: convA})
		wantShown(t, "opened", whole.Records, cantMakeOut)
		if whole.Missing || c.resets > 0 {
			t.Errorf("missing %v, begun again %d times", whole.Missing, c.resets)
		}
		if got, err := s.use(t.Context(), convA); err != nil || got != (usage{}) {
			t.Errorf("it uses %+v, %v", got, err)
		}
		if got := s.work(convA, time.Time{}); !got.Partial || got.Missing {
			t.Errorf("its work: %+v", got)
		}
		if got, err := s.Facts(t.Context(), node.FactsQuery{SessionID: convA}); err != nil || !got.Partial || got.Missing {
			t.Errorf("its facts: %+v, %v", got, err)
		}
		for range 2 {
			got, err := s.readTokens(convA, harness.TokenPlace{})
			of, ok := errors.AsType[*harness.TokensError](err)
			if !ok || of.SessionID != convA || !errors.Is(err, errStrange) || got.Place != (harness.TokenPlace{}) {
				t.Errorf("its tokens: %+v, %v", got, err)
			}
		}
	})
}

// Once agy writes another way in a transcript it wrote before, what was known stays,
// what follows waits, and once more like the first comes all of that counts.
func TestATranscriptThatChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, c := newShelf(t), screen{}
		text := reply(0, "m", 10) + reply(1, "m", 10)
		s.put(convA, text)
		c.take(s.page(node.TranscriptQuery{SessionID: convA}))
		for i := range 2 * oddLines {
			s.put(convA, strangely(reply(2+i, "m", 10)))
			s.follow(&c, convA, 0)
		}
		wantShown(t, "followed", c.records, "text: so", "text: so", cantMakeOut)
		wantShown(t, "opened", s.page(node.TranscriptQuery{SessionID: convA}).Records, "text: so", "text: so", cantMakeOut)
		if got, err := s.use(t.Context(), convA); err != nil || got.spent != nil {
			t.Errorf("it uses %+v, %v", got, err)
		}

		// It isn't done with it, so that the next read comes, and says so, though agy
		// writes no more.
		got, err := s.readTokens(convA, harness.TokenPlace{})
		if err != nil || got.Place.Offset != int64(len(text)) || got.Place.Skipped != 0 || len(got.Days) != 1 || got.Days[0].Responses != 2 || got.Unfinished {
			t.Fatalf("the tokens before: %+v, %v", got, err)
		}
		if again, err := s.readTokens(convA, got.Place); !errors.Is(err, errStrange) {
			t.Errorf("the tokens after: %+v, %v", again, err)
		}
		s.put(convA, reply(30, "m", 10))
		s.follow(&c, convA, 0)
		wantShown(t, "and on", c.records, "text: so", "text: so", cantMakeOut, "text: so")
		if got, err = s.readTokens(convA, got.Place); err != nil || got.Place.Skipped != 2*oddLines || got.Unfinished || len(got.Days) != 1 || got.Days[0].Responses != 1 {
			t.Errorf("the tokens once it is as before: %+v, %v", got, err)
		}
		if got, err := s.use(t.Context(), convA); err != nil || got.spent == nil || got.spent.Tokens() != 33 {
			t.Errorf("it uses %+v, %v", got, err)
		}
	})
}

// The counts stay before lines attn can't make out through a restart in the middle of
// them, and an attn that knows them counts them all, and nothing twice.
func TestOddLinesOverRestarts(t *testing.T) {
	const more = 4 * oddLines
	known := reply(0, "m", 10) + reply(1, "m", 10)
	var later strings.Builder
	for i := range more {
		later.WriteString(reply(2+i, "m", 10))
	}
	s := newShelf(t)
	s.put(convA, known+strangely(later.String()))
	var place harness.TokenPlace
	for i := range 3 * oddLines {
		if i == 2*oddLines {
			s = s.restarted()
		}
		got, goesOn, err := s.readSome(convA, place, 1) // a line at a time
		if err != nil || !goesOn {
			t.Fatalf("line %d: %+v, %v", i, got, err)
		}
		place = got.Place
	}
	if place.Offset != int64(len(known)) || place.Skipped != 0 {
		t.Errorf("they came to %+v", place)
	}
	s = s.restarted()
	if got, err := s.readTokens(convA, place); !errors.Is(err, errStrange) {
		t.Errorf("after a restart: %+v, %v", got, err)
	}

	// That it knows them is as if they had been written in the way attn knows.
	if err := os.WriteFile(s.transcriptPath(convA), []byte(known+later.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	s = s.restarted()
	got, err := s.readTokens(convA, place)
	if err != nil || got.Place.Skipped != 0 || got.Unfinished || len(got.Days) != 1 || got.Days[0].Responses != more {
		t.Errorf("a later attn: %+v, %v", got, err)
	}
}

// One odd line among good ones is passed over and counted as skipped, and no more is
// said of it. At the end of a transcript it waits for the next.
func TestAnOddLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, odd := range []string{"\n", "not JSON\n", "[1]\n", strangely(reply(1, "m", 10)), `{"step_index":1,"sour` + "\n", strings.Repeat("y", maxLine+1) + "\n"} {
			s := newShelf(t)
			s.put(convA, reply(0, "m", 10)+odd+reply(2, "m", 10))
			wantShown(t, "an odd line", s.page(node.TranscriptQuery{SessionID: convA}).Records, "text: so", "text: so")
			first, err := s.readTokens(convA, harness.TokenPlace{})
			if err != nil || first.Place.Skipped != 1 || first.Unfinished || first.Days[0].Responses != 2 {
				t.Errorf("%.20q: %+v, %v", odd, first, err)
			}
			s.put(convA, odd)
			last, err := s.readTokens(convA, first.Place)
			if err != nil || last.Place != first.Place || !last.Unfinished {
				t.Errorf("%.20q at the end: %+v, %v", odd, last, err)
			}
			if got, err := s.use(t.Context(), convA); err != nil || got.spent == nil || got.spent.Tokens() != 22 {
				t.Errorf("%.20q: it uses %+v, %v", odd, got, err)
			}
			wantShown(t, "an odd line at the end", s.page(node.TranscriptQuery{SessionID: convA}).Records, "text: so", "text: so")
		}
	})
}

// Half a line, left as agy was killed, doesn't take the one after it along, which agy
// writes onto its end.
func TestALineAfterHalfOfOne(t *testing.T) {
	s := newShelf(t)
	half := reply(1, "m", 10)
	s.put(convA, reply(0, "m", 10))
	cuts := []int{len(lineBegins), len(half) / 2, len(half) - 1}
	want := append(make([]string, 0, 1+2*len(cuts)), "text: so")
	for i, cut := range cuts {
		s.put(convA, half[:cut]+stepLine(1+2*i, linePrompt, "DONE", `say {"step_index":7} back`)+half[:cut]+reply(2+2*i, "m", 20))
		want = append(want, `prompt: say {"step_index":7} back`, "text: so")
	}
	wantShown(t, "after halves", s.page(node.TranscriptQuery{SessionID: convA}).Records, want...)
	read, err := s.readTokens(convA, harness.TokenPlace{})
	if err != nil || read.Place.Skipped != 0 || read.Days[0].Responses != 4 || read.Days[0].Input != 70 {
		t.Errorf("%+v, %v", read, err)
	}
}
