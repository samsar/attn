package search

import (
	"context"
	"errors"
	"io"
	"regexp"
	"slices"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/textutil"
)

// What was said on hosts. The index asks each host's node for what its
// transcripts say, one pass at a time and beside those of this machine, over the
// connection attn has to it anyway: it connects to none, so a machine that is
// asleep stays so, and what the index has of it is found all the same.

// hostEvery is how often a host is asked for what was said there.
const hostEvery = 5 * time.Second

const (
	whyApart = "attn isn't connected to it"
	whyOlder = "its attn is too old to give what was said there"
)

// Host is a host attn has: Node, which gives what was said there, nil while attn
// isn't connected to it, or with Older, one that is too old to; and the ids of
// the harnesses attn takes from it.
type Host struct {
	Name      string
	Node      node.Speaks
	Older     bool
	Harnesses []string
}

// host is a host's conversations, and how a pass over them goes. The first are
// that pass's own; those after are guarded by Index.mu.
type host struct {
	*machine
	lists map[string]*node.SpokenList

	stop   context.CancelFunc // of the pass under way, nil for none
	next   time.Time          // when to begin one again
	read   bool               // whether every transcript there was read once
	why    string             // what kept the last pass from its end
	unread int
}

// machine is what passes remember of the conversations on name, of which "" is
// here.
func (o *opened) machine(here *machine, name string) *machine {
	if name == "" {
		return here
	}
	return o.host(name).machine
}

// host is the host name's. Callers hold Index.mu once o is in use.
func (o *opened) host(name string) *host {
	h, ok := o.hosts[name]
	if !ok {
		h = &host{machine: newMachine(name), lists: map[string]*node.SpokenList{}}
		o.hosts[name] = h
	}
	return h
}

// PassHosts begins a pass over each host attn is connected to whose last ended a
// while ago, and deletes what was said on those it no longer has. It waits for no
// pass.
func (ix *Index) PassHosts(ctx context.Context) {
	if ix.o.Hosts == nil {
		return
	}
	if s, read := ix.o.Setting(); !read || s == model.SearchOff {
		return
	}
	hosts, known := ix.o.Hosts()
	now := ix.o.Now()
	ix.mu.Lock()
	defer ix.mu.Unlock()
	in := ix.open
	if in == nil || in.damaged != nil || ix.rebuilds > 0 {
		return
	}
	in.named = hosts
	for _, h := range hosts {
		m := in.host(h.Name)
		if h.Node == nil || h.Older || m.stop != nil || now.Before(m.next) {
			continue
		}
		within, stop := context.WithCancel(ctx)
		m.stop = stop
		ix.begin(in, func() { ix.passHost(within, in, m, h) })
	}
	if !known {
		return // one missing may only not be readable now
	}
	removed := false
	for name, m := range in.hosts {
		switch {
		case slices.ContainsFunc(hosts, func(h Host) bool { return h.Name == name }):
		case m.stop != nil:
			m.stop() // to be deleted once it ended
			return
		default:
			removed = true
		}
	}
	if removed {
		ix.begin(in, func() { ix.keepHosts(ctx, in, hosts) })
	}
}

// begin runs fn, which uses in, beside all else. Callers hold mu.
func (ix *Index) begin(in *opened, fn func()) {
	in.using.Add(1)
	ix.beside.Go(func() {
		defer in.using.Done()
		fn()
	})
}

// keepHosts deletes what was said on any host but hosts.
func (ix *Index) keepHosts(ctx context.Context, in *opened, hosts []Host) {
	names := make([]string, len(hosts))
	for i, h := range hosts {
		names[i] = h.Name
	}
	err := in.KeepHosts(ctx, names)
	var n store.SearchStats
	if err == nil {
		n, err = in.SearchStats(ctx)
	}
	if err != nil {
		ix.hostFailed(ctx, in, err)
		return // to be tried again
	}
	ix.mu.Lock()
	for name, h := range in.hosts {
		if h.stop == nil && !slices.Contains(names, name) {
			delete(in.hosts, name)
		}
	}
	ix.mu.Unlock()
	ix.setStatus(func(s *model.SearchStatus) { counted(s, n) })
}

// passHost brings the index up to date with h's conversations once.
func (ix *Index) passHost(ctx context.Context, in *opened, m *host, h Host) {
	from := make([]Source, len(h.Harnesses))
	for i, id := range h.Harnesses {
		if m.lists[id] == nil {
			m.lists[id] = &node.SpokenList{}
		}
		from[i] = Source{Harness: id, Files: &hostFiles{ctx: ctx, node: h.Node, harness: id, list: m.lists[id]}}
	}
	p := pass{Index: ix, machine: m.machine, from: from, ctx: ctx, index: in}
	err := p.run()
	why := ""
	switch {
	case err == nil:
	case ctx.Err() != nil, errors.Is(err, errTurnedOff), errors.Is(err, node.ErrNotAnswering):
		// It went, or attn is stopping or turning search off.
	case errors.Is(err, node.ErrOlder):
		why = whyOlder
	default:
		why = textutil.Clean(err.Error(), maxWhyRunes)
		ix.hostFailed(ctx, in, err)
	}
	for _, l := range m.lists {
		p.unread += l.Unread
	}
	ix.mu.Lock()
	m.stop()
	m.stop, m.next = nil, ix.o.Now().Add(hostEvery)
	m.read, m.why, m.unread = m.whole, why, p.unread
	ix.mu.Unlock()
}

// maxWhyRunes caps why a host isn't searched.
const maxWhyRunes = 200

// hostFailed takes in what ended a write of a host's: damage of the index, which the
// next pass repairs, or anything else, tried again.
func (ix *Index) hostFailed(ctx context.Context, in *opened, err error) {
	switch {
	case ctx.Err() != nil:
	case errors.Is(err, store.ErrSearchDamaged):
		ix.damage(in, err)
	default:
		ix.o.Log.Warn("the search index isn't up to date with a host", "err", err)
	}
}

// standing is how o stands with the conversations of each host attn has, and how many
// transcripts there couldn't be read. Callers hold Index.mu.
func (o *opened) standing() (hosts []model.SearchHost, unread int) {
	for _, h := range o.named {
		m := o.host(h.Name)
		hosts, unread = append(hosts, m.standing(h)), unread+m.unread
	}
	return hosts, unread
}

func (m *host) standing(h Host) model.SearchHost {
	out := model.SearchHost{Host: h.Name, State: model.SearchBuilding, Why: m.why}
	switch {
	case h.Older:
		out.State, out.Why = model.SearchFailed, whyOlder
	case m.why != "":
	case m.read:
		out.State = model.SearchReady
	case h.Node == nil:
		out.Why = whyApart
	}
	return out
}

// hostFiles is a harness's conversations on a host, as its node gives them: list is
// the last it gave. The node may be anyone's, so nothing it says is taken as it is.
type hostFiles struct {
	ctx     context.Context
	node    node.Speaks
	harness string
	list    *node.SpokenList
}

var _ harness.Searched = (*hostFiles)(nil)

func (f *hostFiles) Conversations() ([]harness.Spoken, error) {
	list, err := f.node.Spoken(f.ctx, node.SpokenQuery{Harness: f.harness, Known: f.list.Mark})
	switch {
	case errors.Is(err, node.ErrNoHarness), errors.Is(err, node.ErrNotSearched):
		return nil, harness.ErrNoTranscripts
	case err != nil:
		return nil, err
	case !list.Same:
		list.Spoken = slices.DeleteFunc(list.Spoken, func(s node.Spoken) bool {
			return !spokenID.MatchString(s.Session) || s.Item != "" && !spokenID.MatchString(s.Item)
		})
		*f.list = list
	}
	if f.list.None {
		return nil, harness.ErrNoTranscripts
	}
	var out []harness.Spoken
	for _, s := range f.list.Spoken {
		if s.Item == "" {
			out = append(out, s)
		}
	}
	if f.list.Missed != "" {
		err = errors.New(textutil.Clean(f.list.Missed, maxWhyRunes))
	}
	return out, err
}

func (f *hostFiles) Subagents(c harness.Spoken) ([]harness.Spoken, error) {
	var out []harness.Spoken
	for _, s := range f.list.Spoken {
		if s.Item != "" && s.Session == c.Session {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *hostFiles) ReadSaid(ctx context.Context, s harness.Spoken, from int64, take func(harness.SaidPart) error) error {
	q := node.SaidQuery{Harness: f.harness, Session: s.Session, Item: s.Item, Device: s.Device, Inode: s.Inode, From: from}
	return f.node.ReadSaid(ctx, q, func(part node.SaidPart) error { return take(cleanPart(part)) })
}

func (*hostFiles) ReadSaidCopy(context.Context, io.Reader, int64, func(harness.SaidPart) error) error {
	return errors.New("attn keeps no copies of a host's transcripts")
}

func (f *hostFiles) DeletedByYou() bool { return f.list.DeletedByYou }

// spokenID is the shape of a conversation's id and of a subagent's, and saidRecord
// that of a transcript's record.
var (
	spokenID   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	saidRecord = regexp.MustCompile(`^[0-9]{1,18}\.[0-9]{1,6}$`)
)

const (
	maxSaidRunes  = 64 << 10
	maxTitleRunes = 200
)

// cleanPart is a part a host gave as one of this machine's reads: text a terminal
// can show, records that can be asked for, no more of each than a read here gives.
func cleanPart(part node.SaidPart) node.SaidPart {
	part.Title, part.Named = textutil.Clean(part.Title, maxTitleRunes), textutil.Clean(part.Named, maxTitleRunes)
	part.Folder, part.Offset = textutil.OneLine(part.Folder), max(part.Offset, 0)
	part.Said = slices.DeleteFunc(part.Said, func(s node.Said) bool {
		return !saidRecord.MatchString(s.Record) || s.Kind != model.RecordPrompt && s.Kind != model.RecordText
	})
	for i, s := range part.Said {
		part.Said[i].Text, _ = textutil.Text(s.Text, maxSaidRunes)
	}
	return part
}
