package sqlite

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

var searchT0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func openSearch(t *testing.T) (*SearchDB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "search.db")
	d, err := OpenSearch(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	})
	return d, path
}

// said is texts as messages, a minute apart from at, their records numbered
// from offset.
func said(at time.Time, offset int, texts ...string) []harness.Said {
	out := make([]harness.Said, len(texts))
	for i, text := range texts {
		out[i] = harness.Said{Record: fmt.Sprintf("%d.0", offset+i), Kind: model.RecordPrompt, At: at.Add(time.Duration(i) * time.Minute), Text: text}
	}
	return out
}

func put(t *testing.T, d *SearchDB, session, item string, part harness.SaidPart, afresh bool) {
	t.Helper()
	f := store.SearchFile{Harness: model.HarnessClaude, Session: session, Item: item, Device: 1 << 63, Inode: 7, Size: 100, Place: part.Offset}
	if err := d.PutSaid(context.Background(), f, part, afresh); err != nil {
		t.Fatal(err)
	}
}

func unlisted(u store.Unlisted) map[string]store.Unlisted {
	return map[string]store.Unlisted{model.HarnessClaude: u}
}

func hits(t *testing.T, d *SearchDB, query string, each, limit int) ([]string, int) {
	t.Helper()
	found, total, err := d.FindSaid(context.Background(), memory.Match(query), each, limit)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(found))
	for i, h := range found {
		out[i] = h.Session + "/" + h.Item + " " + h.Text
	}
	return out, total
}

// A search finds the messages that hold every word, by its start, whatever its
// case and accents, grouped by conversation, the last spoken in first.
func TestFindSaid(t *testing.T) {
	d, _ := openSearch(t)
	put(t, d, "old", "", harness.SaidPart{Title: "Old one", Folder: "/w/old", Said: said(searchT0, 0,
		"fix the token refresh", "the Tokén is refreshed now", "nothing here")}, false)
	put(t, d, "new", "", harness.SaidPart{Title: "New one", Named: "Mine", Folder: "/w/new", Said: said(searchT0.Add(time.Hour), 0, "refresh the token cache")}, false)
	put(t, d, "new", "a1", harness.SaidPart{Said: said(searchT0.Add(2*time.Hour), 0, "a report on token refresh")}, true)
	put(t, d, "other", "", harness.SaidPart{Said: said(searchT0.Add(3*time.Hour), 0, "token", "refresh")}, false)

	got, total := hits(t, d, "token REFRESH", 3, 10)
	if total != 2 || len(got) != 4 || !strings.HasPrefix(got[0], "new/") || !strings.HasPrefix(got[2], "old/") {
		t.Errorf("found %q of %d conversations, want new's two, then old's two, of 2", got, total)
	}
	if got, total := hits(t, d, "token refresh", 1, 1); total != 2 || len(got) != 1 {
		t.Errorf("one each of one: %q of %d", got, total)
	}
	if got, total := hits(t, d, "token refresh", 1, 0); total != 2 || len(got) != 2 {
		t.Errorf("one each of all: %q of %d", got, total)
	}
	for _, q := range []string{"", "nowhere", `"token" NEAR(x`, "tok* OR nothing", "text:token"} {
		if got, total := hits(t, d, q, 3, 10); len(got) != 0 || total != 0 {
			t.Errorf("%q found %q", q, got)
		}
	}
	found, _, err := d.FindSaid(context.Background(), memory.Match("cache"), 3, 10)
	if err != nil || len(found) != 1 {
		t.Fatalf("%+v, %v", found, err)
	}
	h := found[0]
	if h.Title != "Mine" || h.Folder != "/w/new" || h.Harness != model.HarnessClaude || h.Source != model.SaidInTranscript || h.Matches != 1 ||
		h.Record != "0.0" || h.Kind != model.RecordPrompt || !h.At.Equal(searchT0.Add(time.Hour)) || !h.LastAt.Equal(searchT0.Add(2*time.Hour)) || h.Score == 0 {
		t.Errorf("%+v", h)
	}
}

// What a transcript adds follows what it had, a part read afresh takes its
// place and nobody else's, and a conversation left out is found by nothing.
func TestPutSaid(t *testing.T) {
	d, _ := openSearch(t)
	put(t, d, "s", "", harness.SaidPart{Title: "One", Folder: "/w", Said: said(searchT0, 0, "alpha one"), Offset: 10}, false)
	put(t, d, "s", "", harness.SaidPart{Said: said(searchT0, 10, "alpha two"), Offset: 20}, false)
	put(t, d, "s", "a1", harness.SaidPart{Said: said(searchT0, 0, "alpha draft"), Offset: 5}, true)
	put(t, d, "s", "a1", harness.SaidPart{Said: said(searchT0, 5, "alpha report"), Offset: 9}, true)
	got, _ := hits(t, d, "alpha", 9, 9)
	slices.Sort(got)
	if want := []string{"s/ alpha one", "s/ alpha two", "s/a1 alpha report"}; !slices.Equal(got, want) {
		t.Errorf("found %q, want %q", got, want)
	}
	put(t, d, "s", "", harness.SaidPart{Title: "Two", Said: said(searchT0, 0, "alpha anew"), Offset: 10}, true)
	got, _ = hits(t, d, "alpha", 9, 9)
	slices.Sort(got)
	if want := []string{"s/ alpha anew", "s/a1 alpha report"}; !slices.Equal(got, want) {
		t.Errorf("read afresh: %q, want %q", got, want)
	}
	files, err := d.SearchFiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(files, func(a, b store.SearchFile) int { return strings.Compare(a.Item, b.Item) })
	want := []store.SearchFile{
		{Harness: model.HarnessClaude, Session: "s", Device: 1 << 63, Inode: 7, Size: 100, Place: 10, Placed: true},
		{Harness: model.HarnessClaude, Session: "s", Item: "a1", Device: 1 << 63, Inode: 7, Size: 100, Place: 9, Placed: true},
	}
	if !slices.Equal(files, want) {
		t.Errorf("files %+v, want %+v", files, want)
	}
	put(t, d, "unplaced", "", harness.SaidPart{Title: "Three", Offset: 3}, true)
	files, err = d.SearchFiles(context.Background())
	if err != nil || len(files) != 3 {
		t.Fatalf("%+v, %v", files, err)
	}
	for _, f := range files {
		if f.Placed != (f.Session == "s") {
			t.Errorf("%s/%s placed: %v", f.Session, f.Item, f.Placed)
		}
	}
	put(t, d, "unplaced", "", harness.SaidPart{LeftOut: true, Offset: 4}, true)
	put(t, d, "s", "", harness.SaidPart{LeftOut: true, Said: said(searchT0, 0, "alpha secret")}, false)
	if got, _ := hits(t, d, "alpha", 9, 9); len(got) != 0 {
		t.Errorf("left out, yet found %q", got)
	}
	if n, err := d.SearchStats(context.Background()); err != nil || n.Conversations != 0 || n.Messages != 0 {
		t.Errorf("left out, yet counted: %+v, %v", n, err)
	}
}

// What you typed since a time comes newest first, no reply, no subagent's words and
// nothing older, up to the limit.
func TestPromptsSince(t *testing.T) {
	ctx := context.Background()
	d, err := OpenSearch(ctx, filepath.Join(t.TempDir(), "search.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	words := said(searchT0, 0, "first", "a reply", "third")
	words[1].Kind = model.RecordText
	put(t, d, "a", "", harness.SaidPart{Said: words, Folder: "/p/app", Title: "the app"}, false)
	put(t, d, "a", "sub", harness.SaidPart{Said: said(searchT0.Add(time.Hour), 0, "a subagent's")}, false)
	put(t, d, "b", "", harness.SaidPart{Said: said(searchT0.Add(time.Minute), 0, "second")}, false)
	read := func(since time.Time, limit int) string {
		t.Helper()
		got, err := d.PromptsSince(ctx, since, limit)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, len(got))
		for i, p := range got {
			out[i] = p.Session + " " + p.Text
		}
		return strings.Join(out, ", ")
	}
	if got := read(searchT0, 10); got != "a third, b second, a first" {
		t.Errorf("all: %s", got)
	}
	if got := read(searchT0.Add(time.Second), 1); got != "a third" {
		t.Errorf("one: %s", got)
	}
	if got := read(searchT0.Add(time.Hour), 10); got != "" {
		t.Errorf("none: %s", got)
	}
	if got, err := d.PromptsSince(ctx, searchT0, 1); err != nil || got[0].Folder != "/p/app" || got[0].Title != "the app" || got[0].Harness != model.HarnessClaude || got[0].Record == "" {
		t.Errorf("%+v, %v", got, err)
	}
}

// The index knows where each conversation can be read, how much it holds, and
// when it was whole, and keeps it all when opened again.
func TestSearchStats(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "search.db")
	d, err := OpenSearch(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"a", "b", "c"} {
		put(t, d, s, "", harness.SaidPart{Said: said(searchT0, 0, "word of "+s)}, false)
	}
	if n, err := d.SearchStats(ctx); err != nil || len(n.WholeAt) != 0 {
		t.Errorf("before it was whole: %+v, %v", n, err)
	}
	if err := d.PutSources(ctx, "", map[string]model.SaidSource{"a": model.SaidInTranscript, "b": model.SaidInCopy}, unlisted(store.UnlistedKept)); err != nil {
		t.Fatal(err)
	}
	if err := d.PutWhole(ctx, "", searchT0); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if d, err = OpenSearch(ctx, path); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	n, err := d.SearchStats(ctx)
	if err != nil || n.Conversations != 3 || n.Alone != 1 || n.Messages != 3 || n.Bytes == 0 || !n.WholeAt[""].Equal(searchT0) {
		t.Errorf("%+v, %v", n, err)
	}
	found, _, err := d.FindSaid(ctx, memory.Match("word"), 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]model.SaidSource{}
	for _, h := range found {
		got[h.Session] = h.Source
	}
	if got["a"] != model.SaidInTranscript || got["b"] != model.SaidInCopy || got["c"] != model.SaidInIndex {
		t.Errorf("sources %v", got)
	}
	// Where they aren't all there are, one not named stays as it was.
	if err := d.PutSources(ctx, "", map[string]model.SaidSource{"c": model.SaidInCopy}, nil); err != nil {
		t.Fatal(err)
	}
	if n, err := d.SearchStats(ctx); err != nil || n.Alone != 0 {
		t.Errorf("some sources recorded: %+v, %v", n, err)
	}
	// Those you deleted go, words and all.
	if err := d.PutSources(ctx, "", map[string]model.SaidSource{"c": model.SaidInCopy}, unlisted(store.UnlistedDeleted)); err != nil {
		t.Fatal(err)
	}
	if n, err := d.SearchStats(ctx); err != nil || n.Conversations != 1 || n.Messages != 1 {
		t.Errorf("the others deleted: %+v, %v", n, err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, %v; want 0600", info.Mode(), err)
	}
}

// A page of what was said is around a record, before or after a page's ends, or
// the last, and says what is left either way.
func TestSaidAround(t *testing.T) {
	ctx := context.Background()
	d, _ := openSearch(t)
	texts := make([]string, 10)
	for i := range texts {
		texts[i] = fmt.Sprintf("m%d", i)
	}
	put(t, d, "s", "", harness.SaidPart{Said: said(searchT0, 0, texts...)}, false)
	put(t, d, "s", "a1", harness.SaidPart{Said: said(searchT0, 0, "report")}, true)
	page := func(session, item string, q store.SaidQuery) (store.SaidPage, string) {
		t.Helper()
		p, err := d.SaidAround(ctx, store.ConversationKey{Session: session}, item, q)
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		for _, s := range p.Said {
			b.WriteString(s.Text + " ")
		}
		fmt.Fprintf(&b, "%v %v", p.Earlier, p.Later)
		return p, b.String()
	}
	mid, got := page("s", "", store.SaidQuery{Record: "5.0", Limit: 4})
	if got != "m3 m4 m5 m6 true true" {
		t.Errorf("around: %s", got)
	}
	if _, got := page("s", "", store.SaidQuery{Before: mid.First, Limit: 2}); got != "m1 m2 true true" {
		t.Errorf("before: %s", got)
	}
	if _, got := page("s", "", store.SaidQuery{After: mid.Last, Limit: 9}); got != "m7 m8 m9 true false" {
		t.Errorf("after: %s", got)
	}
	if _, got := page("s", "", store.SaidQuery{Limit: 2}); got != "m8 m9 true false" {
		t.Errorf("the last: %s", got)
	}
	if _, got := page("s", "", store.SaidQuery{First: true, Limit: 2}); got != "m0 m1 false true" {
		t.Errorf("the first: %s", got)
	}
	if _, got := page("s", "a1", store.SaidQuery{Limit: 2}); got != "report false false" {
		t.Errorf("a subagent's: %s", got)
	}
	for _, q := range []store.SaidQuery{{Record: "99.0", Limit: 2}, {After: 1 << 40, Limit: 2}} {
		if _, got := page("s", "", q); got != "false false" {
			t.Errorf("%+v: %s", q, got)
		}
	}
	if _, got := page("nobody", "", store.SaidQuery{Limit: 2}); got != "false false" {
		t.Errorf("nobody's: %s", got)
	}
	if in, err := d.SaidIn(ctx, store.ConversationKey{Session: "s"}); in.Harness != model.HarnessClaude || in.Source != model.SaidInTranscript || err != nil {
		t.Errorf("in s: %+v, %v", in, err)
	}
	if _, err := d.SaidIn(ctx, store.ConversationKey{Session: "nobody"}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("in nobody's: %v", err)
	}
}

// A conversation is one machine's: the same id on two is two of them, and a host
// removed takes its own away.
func TestHostsConversations(t *testing.T) {
	ctx := context.Background()
	d, _ := openSearch(t)
	for host, text := range map[string]string{"": "word of here", "box": "word of the box", "old": "word of the old"} {
		f := store.SearchFile{Host: host, Harness: model.HarnessClaude, Session: "s", Size: 9, Place: 9}
		if err := d.PutSaid(ctx, f, harness.SaidPart{Folder: "/w" + host, Said: said(searchT0, 0, text)}, true); err != nil {
			t.Fatal(err)
		}
		if err := d.PutWhole(ctx, host, searchT0); err != nil {
			t.Fatal(err)
		}
	}
	if _, total := hits(t, d, "word", 1, 0); total != 3 {
		t.Errorf("%d conversations, want 3", total)
	}
	if err := d.PutSources(ctx, "box", nil, unlisted(store.UnlistedKept)); err != nil {
		t.Fatal(err)
	}
	if err := d.KeepHosts(ctx, []string{"box"}); err != nil {
		t.Fatal(err)
	}
	found, total, err := d.FindSaid(ctx, memory.Match("word"), 1, 0)
	if err != nil || total != 2 {
		t.Fatalf("%d conversations, %v", total, err)
	}
	for _, h := range found {
		if want := map[string]model.SaidSource{"": model.SaidInTranscript, "box": model.SaidInIndex}[h.Host]; h.Source != want || h.Folder != "/w"+h.Host {
			t.Errorf("found %+v, want it %s", h, want)
		}
	}
	if p, err := d.SaidAround(ctx, store.ConversationKey{Host: "box", Session: "s"}, "", store.SaidQuery{Limit: 5}); err != nil || len(p.Said) != 1 || p.Said[0].Text != "word of the box" {
		t.Errorf("the box's: %+v, %v", p, err)
	}
	if n, err := d.SearchStats(ctx); err != nil || len(n.WholeAt) != 2 {
		t.Errorf("read whole: %+v, %v", n, err)
	}
	if err := d.KeepHosts(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if _, total := hits(t, d, "word", 1, 0); total != 1 {
		t.Errorf("%d conversations without hosts, want this machine's", total)
	}
}

// An index of version 1 is brought up to this one with everything it had, and
// what it alone had of a deleted transcript above all.
func TestCarriesAnEarlierIndexOver(t *testing.T) {
	ctx := context.Background()
	was, err := os.ReadFile("testdata/search-v1.bin")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "search.db")
	if err := os.WriteFile(path, was, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, when := range []string{"carried over", "opened again"} {
		d, err := OpenSearch(ctx, path)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		n, err := d.SearchStats(ctx)
		if err != nil || n.Conversations != 2 || n.Alone != 1 || n.Messages != 4 || !n.WholeAt[""].Equal(searchT0) {
			t.Errorf("%s: %+v, %v", when, n, err)
		}
		files, err := d.SearchFiles(ctx)
		places := make([]string, 0, len(files))
		for _, f := range files {
			places = append(places, fmt.Sprint(f.Host, f.Session, f.Item, f.Place, f.Device>>63, f.LeftOut))
		}
		slices.Sort(places)
		if want := []string{"gone50 1 false", "here90 1 false", "herea130 1 false", "hidden5 1 true"}; err != nil || !slices.Equal(places, want) {
			t.Errorf("%s: %q, %v; want %q", when, places, err, want)
		}
		found, _, err := d.FindSaid(ctx, memory.Match("walrus"), 5, 0)
		if err != nil || len(found) != 3 {
			t.Fatalf("%s: found %+v, %v", when, found, err)
		}
		for _, h := range found {
			if want := map[string]model.SaidSource{"here": model.SaidInTranscript, "gone": model.SaidInIndex}[h.Session]; h.Source != want || h.Host != "" || h.Session == "here" && h.Title != "Its name" {
				t.Errorf("%s: %+v", when, h)
			}
		}
		// What refers to a conversation still goes with it.
		if when == "opened again" {
			if err := d.KeepHarnesses(ctx, nil); err != nil {
				t.Fatal(err)
			}
			if n, err := d.SearchStats(ctx); err != nil || n.Messages != 0 {
				t.Errorf("all deleted: %+v, %v", n, err)
			}
			if got, _ := hits(t, d, "walrus", 5, 0); len(got) != 0 {
				t.Errorf("all deleted, and found %q", got)
			}
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// An index that isn't one, is of another version, or is damaged says so as it
// opens; deleted, it opens anew.
func TestOpenSearchDamaged(t *testing.T) {
	ctx := context.Background()
	made := func(t *testing.T) string {
		path := filepath.Join(t.TempDir(), "search.db")
		d, err := OpenSearch(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		texts := make([]string, 400)
		for i := range texts {
			texts[i] = strings.Repeat(fmt.Sprintf("word%d ", i), 40)
		}
		put(t, d, "s", "", harness.SaidPart{Said: said(searchT0, 0, texts...)}, false)
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, tt := range []struct {
		name  string
		spoil func(t *testing.T, path string)
	}{
		{"not a database", func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte(strings.Repeat("not a database ", 100)), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"of another version", func(t *testing.T, path string) {
			d, err := OpenSearch(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.writer.ExecContext(ctx, `PRAGMA user_version = 99`); err != nil {
				t.Fatal(err)
			}
			if err := d.Close(); err != nil {
				t.Fatal(err)
			}
		}},
		{"with pages overwritten", func(t *testing.T, path string) {
			f, err := os.OpenFile(path, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.WriteAt([]byte(strings.Repeat("garbage", 3000)), 4096); err != nil {
				t.Fatal(err)
			}
		}},
		{"cut short", func(t *testing.T, path string) {
			if err := os.Truncate(path, 10000); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := made(t)
			tt.spoil(t, path)
			if d, err := OpenSearch(ctx, path); !errors.Is(err, store.ErrSearchDamaged) {
				if err == nil {
					d.Close()
				}
				t.Fatalf("opened with %v, want ErrSearchDamaged", err)
			}
			if err := RemoveSearch(path); err != nil {
				t.Fatal(err)
			}
			d, err := OpenSearch(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			if err := d.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	if err := RemoveSearch(filepath.Join(t.TempDir(), "none.db")); err != nil {
		t.Errorf("deleting none: %v", err)
	}
}

// A search given up on says so, and no error holds what was searched for.
func TestFindSaidErrors(t *testing.T) {
	d, _ := openSearch(t)
	put(t, d, "s", "", harness.SaidPart{Said: said(searchT0, 0, "alpha")}, false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := d.FindSaid(ctx, memory.Match("alpha"), 1, 1); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
	if _, _, err := d.FindSaid(context.Background(), `sesame: alpha`, 1, 1); err == nil || strings.Contains(err.Error(), "sesame") {
		t.Errorf("a query FTS5 refuses: %v", err)
	}
}
