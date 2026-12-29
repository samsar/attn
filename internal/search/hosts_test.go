package search

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// box is a host's node with Codex's conversations, by session.
type box struct {
	said  map[string][]string
	none  bool
	err   error
	asked []string // what it was asked to list, and to read
	mark  int
}

func (b *box) Spoken(_ context.Context, q node.SpokenQuery) (node.SpokenList, error) {
	b.asked = append(b.asked, "list "+q.Known)
	if b.err != nil {
		return node.SpokenList{}, b.err
	}
	list := node.SpokenList{Mark: fmt.Sprint("m", b.mark), None: b.none, DeletedByYou: true}
	if list.Mark == q.Known {
		return node.SpokenList{Same: true, Mark: q.Known}, nil
	}
	for s, texts := range b.said {
		list.Spoken = append(list.Spoken, node.Spoken{Session: s, Device: 1, Inode: 1, Size: int64(len(texts))})
	}
	return list, nil
}

func (b *box) ReadSaid(_ context.Context, q node.SaidQuery, take func(node.SaidPart) error) error {
	b.asked = append(b.asked, fmt.Sprintf("read %s@%d", q.Session[len(q.Session)-1:], q.From))
	if b.err != nil {
		return b.err
	}
	texts := b.said[q.Session]
	part := node.SaidPart{Folder: "/box", Offset: int64(len(texts)), End: true}
	for i, text := range texts[q.From:] {
		part.Said = append(part.Said, node.Said{Record: fmt.Sprintf("%d.0", int(q.From)+i), Kind: model.RecordPrompt, Text: text})
	}
	return take(part)
}

// say has the host's session say texts.
func (b *box) say(session string, texts ...string) {
	b.said[session] = append(b.said[session], texts...)
	b.mark++
}

func (f *fixture) wantHosts(when string, want ...model.SearchHost) {
	f.t.Helper()
	if got := f.ix.Status().Hosts; !slices.Equal(got, want) {
		f.t.Errorf("%s: hosts %+v, want %+v", when, got, want)
	}
}

// What was said on a host is found while attn isn't connected to it, until it is
// removed. Nothing is asked of one that isn't there, that is too old, or once
// search: is off.
func TestHosts(t *testing.T) {
	f := newFixture(t)
	f.say(f.transcript(session(1)), prompt("/w", "alpha here"))
	b := &box{said: map[string][]string{}}
	b.say(session(1), "alpha on the box")
	b.say(session(2), "alpha beside it")
	up, away := Host{Name: "box", Node: b, Harnesses: []string{model.HarnessCodex}}, Host{Name: "box"}
	f.ix.o.Sources = append(f.ix.o.Sources, Source{Harness: model.HarnessCodex, Files: noFiles{}})

	f.hosts = []Host{away, {Name: "old", Node: b, Older: true}}
	f.pass()
	f.passHosts()
	f.wantHosts("apart", model.SearchHost{Host: "box", State: model.SearchBuilding, Why: whyApart}, model.SearchHost{Host: "old", State: model.SearchFailed, Why: whyOlder})
	if note := f.ix.Status().Note(); !strings.Contains(note, "box") || !strings.Contains(note, "too old") || len(b.asked) != 0 {
		t.Errorf("note %q; asked %q", note, b.asked)
	}

	f.hosts = []Host{up}
	f.passHosts()
	f.passHosts()
	f.wantHosts("connected", model.SearchHost{Host: "box", State: model.SearchReady})
	f.wantFound("connected", "alpha", "1/ alpha here", "1/ alpha on the box", "2/ alpha beside it")
	slices.Sort(b.asked)
	if want := []string{"list ", "list m2", "read 1@0", "read 2@0"}; !slices.Equal(b.asked, want) {
		t.Errorf("asked %q, want %q", b.asked, want)
	}
	found, err := f.ix.Find(context.Background(), "box", 0)
	if err != nil || len(found.Conversations) != 1 || found.Conversations[0].Host != "box" || found.Conversations[0].Cwd != "/box" || found.Note != "" {
		t.Errorf("%+v, %v", found, err)
	}

	b.asked = nil
	b.say(session(1), "alpha since")
	f.restart()
	f.ix.o.Sources = append(f.ix.o.Sources, Source{Harness: model.HarnessCodex, Files: noFiles{}})
	f.pass()
	f.hosts = []Host{away}
	f.passHosts()
	f.wantHosts("read whole before", model.SearchHost{Host: "box", State: model.SearchReady})
	f.hosts = []Host{up}
	f.passHosts()
	f.wantFound("since", "alpha", "1/ alpha here", "1/ alpha on the box", "1/ alpha since", "2/ alpha beside it")
	if want := []string{"list ", "read 1@1"}; !slices.Equal(b.asked, want) {
		t.Errorf("asked %q, want %q", b.asked, want)
	}

	delete(b.said, session(2))
	b.mark++
	f.passHosts()
	f.wantFound("you deleted one there", "beside")
	was := b.said
	b.said, b.none, b.mark = nil, true, b.mark+1
	f.passHosts()
	f.wantFound("its home gone for now", "since", "1/ alpha since")
	b.said, b.none, b.mark = was, false, b.mark+1

	b.err = fmt.Errorf("the stream dropped: %w", node.ErrNotAnswering)
	b.say(session(1), "alpha again")
	f.passHosts()
	f.wantHosts("it went", model.SearchHost{Host: "box", State: model.SearchReady})
	b.err = errors.New("no room")
	f.passHosts()
	f.wantHosts("it failed", model.SearchHost{Host: "box", State: model.SearchBuilding, Why: "no room"})
	b.err = nil

	f.hosts, f.hostsUnread = nil, true
	f.passHosts()
	f.wantFound("config.yaml unread", "since", "1/ alpha since")
	f.hostsUnread = false
	f.passHosts()
	f.wantFound("removed", "alpha", "1/ alpha here")

	b.asked, f.hosts, f.setting = nil, []Host{up}, model.SearchOff
	f.passHosts()
	f.pass()
	f.passHosts()
	if len(b.asked) != 0 {
		t.Errorf("with search off, asked %q", b.asked)
	}
}

// noFiles is a harness with no conversations here.
type noFiles struct{ harness.Searched }

func (noFiles) Conversations() ([]harness.Spoken, error) { return nil, harness.ErrNoTranscripts }

// Nothing a host gives is taken as it is.
func TestCleanPart(t *testing.T) {
	got := cleanPart(node.SaidPart{Title: "a\x1b[31mb", Offset: -4, Said: []node.Said{
		{Record: "0.0", Kind: model.RecordPrompt, Text: "red\x1b]52;c;eA==\x07" + strings.Repeat("x", maxSaidRunes)},
		{Record: "../0", Kind: model.RecordPrompt, Text: "a record there is none of"},
		{Record: "1.0", Kind: model.RecordTool, Text: "not said"},
	}})
	if len(got.Said) != 1 || strings.Contains(got.Said[0].Text+got.Title, "\x1b") || len([]rune(got.Said[0].Text)) > maxSaidRunes || got.Offset != 0 {
		t.Errorf("%d said, title %q, offset %d", len(got.Said), got.Title, got.Offset)
	}
}

// What you deleted of a harness that deletes nothing itself leaves the index, unless
// its list may not be whole, or there is none at all.
func TestDeletedByYou(t *testing.T) {
	mine := &listed{said: map[string]string{session(1): "alpha one", session(2): "alpha two"}}
	f := newFixture(t)
	f.others = []Source{{Harness: model.HarnessOpenCode, Files: mine}}
	f.restart()
	f.pass()
	f.wantFound("both", "alpha", "1/ alpha one", "2/ alpha two")
	delete(mine.said, session(2))
	for _, err := range []error{errors.New("a folder can't be read"), harness.ErrNoTranscripts} {
		mine.err = err
		f.pass()
		f.wantFound(err.Error(), "alpha", "1/ alpha one", "2/ alpha two")
	}
	if st := f.ix.Status(); st.State != model.SearchReady {
		t.Errorf("with none there: %+v", st)
	}
	mine.err = nil
	f.pass()
	f.wantFound("deleted", "alpha", "1/ alpha one")
	mine.said[session(2)] = "alpha two"
	f.pass()
	f.wantFound("put back", "alpha", "1/ alpha one", "2/ alpha two")
}

// listed is a harness's conversations, each a message.
type listed struct {
	harness.Searched
	said map[string]string
	err  error
}

func (l *listed) Conversations() (out []harness.Spoken, err error) {
	for s := range l.said {
		out = append(out, harness.Spoken{Session: s, Size: 1})
	}
	return out, l.err
}

func (*listed) Subagents(harness.Spoken) ([]harness.Spoken, error) { return nil, nil }
func (*listed) DeletedByYou() bool                                 { return true }

func (l *listed) ReadSaid(_ context.Context, s harness.Spoken, _ int64, take func(harness.SaidPart) error) error {
	return take(harness.SaidPart{Folder: "/w", Offset: 1, End: true, Said: []harness.Said{{Record: "0.0", Kind: model.RecordPrompt, Text: l.said[s.Session]}}})
}
