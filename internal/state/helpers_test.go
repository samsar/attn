package state

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

var (
	t0      = time.Date(2026, 10, 2, 12, 0, 0, 0, time.Local)
	healthy = nodeHealth(15*time.Second, node.HarnessHealth{LastAttempt: t0, LastSuccess: t0, Path: "/opt/test/claude"})
)

// recorder is a store that keeps every event it commits, fails writes while
// failing is set, counts its reads of archived agents, and records the kind of
// each backup taken, which fail while backupErr is set.
type recorder struct {
	store.Store
	mu            sync.Mutex
	events        []store.Event
	failing       error
	archivedReads int
	backups       []string
	backupErr     error
	// versionsRead, when set, is called when a card's versions are read, and
	// fails the read with what it returns.
	versionsRead func() error
	// proposalsFail, when set, fails each proposal's write within its
	// transaction, after what was written before it.
	proposalsFail error
	// lost are the agents whose reads fail, and how.
	lost map[string]error
}

func (r *recorder) Agent(ctx context.Context, id string) (store.Agent, error) {
	r.mu.Lock()
	err := r.lost[id]
	r.mu.Unlock()
	if err != nil {
		return store.Agent{}, fmt.Errorf("agent %s: %w", id, err)
	}
	return r.Store.Agent(ctx, id)
}

// lose makes agent id's reads find nothing, as if attn.db had dropped its row.
func (r *recorder) lose(id string) { r.failReads(id, store.ErrNotFound) }

// failReads makes agent id's reads fail with err.
func (r *recorder) failReads(id string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lost == nil {
		r.lost = map[string]error{}
	}
	r.lost[id] = err
}

// find undoes lose and failReads.
func (r *recorder) find(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.lost, id)
}

func (r *recorder) CardVersions(ctx context.Context, agentID string, limit int) ([]store.CardVersion, error) {
	r.mu.Lock()
	hook := r.versionsRead
	r.mu.Unlock()
	if hook != nil {
		if err := hook(); err != nil {
			return nil, err
		}
	}
	return r.Store.CardVersions(ctx, agentID, limit)
}

func (r *recorder) onVersionsRead(fn func() error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.versionsRead = fn
}

func (r *recorder) Backup(ctx context.Context, kind string, now time.Time) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.backupErr != nil {
		return "", r.backupErr
	}
	name, err := r.Store.Backup(ctx, kind, now)
	if err == nil {
		r.backups = append(r.backups, kind)
	}
	return name, err
}

func (r *recorder) backupKinds() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.backups)
}

func (r *recorder) failBackups(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.backupErr = err
}

func (r *recorder) Archived(ctx context.Context) ([]store.Archived, error) {
	r.mu.Lock()
	r.archivedReads++
	r.mu.Unlock()
	return r.Store.Archived(ctx)
}

func (r *recorder) archivedReadCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.archivedReads
}

func (r *recorder) Write(ctx context.Context, fn func(store.Tx) error) error {
	r.mu.Lock()
	failing, proposals := r.failing, r.proposalsFail
	r.mu.Unlock()
	if failing != nil {
		return failing
	}
	var appended []store.Event
	err := r.Store.Write(ctx, func(tx store.Tx) error {
		return fn(recordingTx{Tx: tx, appended: &appended, proposalsFail: proposals})
	})
	if err == nil {
		r.mu.Lock()
		r.events = append(r.events, appended...)
		r.mu.Unlock()
	}
	return err
}

func (r *recorder) fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failing = err
}

// eventsOf returns the committed events of agent id of the given types (all
// types when none are given).
func (r *recorder) eventsOf(id string, types ...string) []store.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []store.Event
	for _, e := range r.events {
		if e.AgentID == id && (len(types) == 0 || slices.Contains(types, e.Type)) {
			out = append(out, e)
		}
	}
	return out
}

type recordingTx struct {
	store.Tx
	appended      *[]store.Event
	proposalsFail error
}

func (t recordingTx) PutProposal(p store.Proposal) error {
	if t.proposalsFail != nil {
		return t.proposalsFail
	}
	return t.Tx.PutProposal(p)
}

func (r *recorder) failProposals(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.proposalsFail = err
}

func (t recordingTx) Append(e store.Event) (int64, error) {
	seq, err := t.Tx.Append(e)
	e.Seq = seq
	*t.appended = append(*t.appended, e)
	return seq, err
}

// fixture is a State over a recorder over a fresh database, which restart
// reopens. hosts says its node starts runs, harnesses which it runs (Claude
// when nil), and running names the servers still alive whether listed or not.
// chiefHome is the chief's home, if any, and chief config.yaml's chief: setting.
type fixture struct {
	t         *testing.T
	rec       *recorder
	logs      strings.Builder
	hosts     bool
	harnesses []node.HarnessInfo
	running   map[string]bool
	chiefHome string
	chief     model.ChiefSetting
	// began is when restart starts the next daemon: an hour before t0 for zero.
	began time.Time
	*State
}

// JudgeHosting judges this Mac's hosted runs against h as the State does,
// treating a server h doesn't name as gone unless running says its process
// runs.
func (f *fixture) JudgeHosting(h node.Hosting, now time.Time) Judged {
	return f.JudgeOn("local", h, now)
}

// JudgeOn judges host's hosted runs against h, as JudgeHosting does.
func (f *fixture) JudgeOn(host string, h node.Hosting, now time.Time) Judged {
	return f.State.JudgeHosting(host, h, func(server string) (bool, error) { return !f.running[server], nil }, now)
}

// judgeThrough judges host's runs against h at each poll from from until to, as
// the daemon does with no board open.
func (f *fixture) judgeThrough(host string, h node.Hosting, from, to time.Time) {
	for at := from; at.Before(to); at = at.Add(15 * time.Second) {
		f.JudgeOn(host, h, at)
	}
	f.JudgeOn(host, h, to)
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}}
	f.restart()
	return f
}

// restart replaces the State with a new one over the same store, as a restarted
// daemon has.
func (f *fixture) restart() {
	f.t.Helper()
	began := f.began
	if began.IsZero() {
		began = t0.Add(-time.Hour)
	}
	f.restartAt(began)
}

// restartAt is restart by a daemon that starts at start.
func (f *fixture) restartAt(start time.Time) {
	f.t.Helper()
	harnesses := f.harnesses
	if harnesses == nil {
		harnesses = []node.HarnessInfo{{ID: "claude", Name: "Claude Code", Capabilities: []string{"hooks", "transcripts", "restart", "move", "reply"}}}
	}
	st, err := New(Options{
		Start:           start,
		NodeID:          "local",
		HomeDir:         "/Users/test",
		Daemon:          model.DaemonInfo{PID: 42, Version: "test", StartedAt: t0.Add(-time.Hour), Home: "/tmp/attn", Socket: "/tmp/attn/attn.sock"},
		ClaudeConfigDir: "/Users/test/.claude",
		Hosts:           f.hosts,
		Harnesses:       harnesses,
		DefaultHarness:  harnesses[0].ID,
		ChiefHome:       f.chiefHome,
		ChiefSetting:    func() model.ChiefSetting { return f.chief },
		Scrub:           scrubSecret,
		Store:           f.rec,
		Log:             slog.New(slog.NewJSONHandler(&f.logs, nil)),
	})
	if err != nil {
		f.t.Fatal(err)
	}
	f.State = st
}

// scrubSecret is the tests' scrubber: it knows one secret, sk-secret.
func scrubSecret(s string) (string, int) {
	return strings.ReplaceAll(s, "sk-secret", "[removed]"), strings.Count(s, "sk-secret")
}

// claudes is why, one of the reasons that name a harness, as said of Claude's
// agents.
func claudes(why string) string { return fmt.Sprintf(why, "Claude") }

// claudesPrompt is the save prompt attn types to Claude's agents.
var claudesPrompt = SavePrompt("Claude Code", "Claude")

func run(key string, a model.Activity, b model.Because) node.Run {
	return node.Run{
		Key: key, Harness: "claude", PID: 100, Kind: model.KindInteractive, Cwd: "/Users/test/projects/" + key, Name: key + "-name",
		Conversation: node.Conversation{SessionID: "session-" + key, Title: "title " + key},
		Activity:     a, Because: b, Detail: string(a),
	}
}

// nodeHealth returns the health of a node observing Claude every interval, its
// observations going as h says.
func nodeHealth(interval time.Duration, h node.HarnessHealth) node.Health {
	h.Harness = "claude"
	return node.Health{Interval: interval, Harnesses: []node.HarnessHealth{h}}
}

// withClaude returns h with its Claude health changed by change, on a copy of
// its harnesses' health so h itself is unchanged.
func withClaude(h node.Health, change func(*node.HarnessHealth)) node.Health {
	h.Harnesses = slices.Clone(h.Harnesses)
	for i := range h.Harnesses {
		if h.Harnesses[i].Harness == "claude" {
			change(&h.Harnesses[i])
		}
	}
	return h
}

func snapshot(runs ...node.Run) node.Snapshot {
	return node.Snapshot{Runs: runs, Health: healthy}
}

func staleSnapshot(runs ...node.Run) node.Snapshot {
	h := withClaude(healthy, func(c *node.HarnessHealth) { c.Stale, c.ConsecutiveFailures, c.LastError = true, 3, "boom" })
	for i := range runs {
		runs[i].Activity, runs[i].Because, runs[i].Detail = model.ActivityUnknown, "", "unknown: boom"
	}
	return node.Snapshot{Runs: runs, Health: h}
}

func withHint(r node.Run, at time.Time) node.Run { r.ChangedAt = at; return r }
func inITerm2(r node.Run) node.Run {
	r.TTY, r.Terminal = "/dev/ttys003", model.TerminalITerm2
	return r
}
func withDetail(r node.Run, d string) node.Run { r.Detail = d; return r }
func withTitle(r node.Run, title string) node.Run {
	r.Conversation.Title = title
	return r
}
func withSession(r node.Run, id string) node.Run {
	r.Conversation.SessionID = id
	return r
}

// agent returns the agent whose first run was key, from /v1/agents.
func (f *fixture) agent(key string) model.Agent {
	f.t.Helper()
	a, ok := f.find(key)
	if !ok {
		f.t.Fatalf("no agent for %s", key)
	}
	return a
}

func (f *fixture) find(key string) (model.Agent, bool) {
	id := AgentID("local", key)
	for _, a := range f.Agents().Agents {
		if a.ID == id {
			return a, true
		}
	}
	return model.Agent{}, false
}

// act takes action on the agent whose first run was key, under a fresh
// idempotency key, failing the test on error.
func (f *fixture) act(key, action string, req model.ActionRequest, now time.Time) model.ActionResult {
	f.t.Helper()
	res, err := f.Act(AgentID("local", key), action, req, nextKey(), now)
	if err != nil {
		f.t.Fatalf("%s %s: %v", action, key, err)
	}
	return res
}

// pausedUntil pauses the agent whose first run was key until until, set at at,
// directly in attn.db as an older attn's park_until left it, then restarts the
// state, as after an upgrade: no action sets such a pause now, but the state
// still loads one.
func (f *fixture) pausedUntil(key string, until, at time.Time) {
	f.t.Helper()
	ctx := f.t.Context()
	rec, err := f.rec.Agent(ctx, AgentID("local", key))
	if err != nil {
		f.t.Fatal(err)
	}
	rec.Intent = store.Intent{Kind: model.IntentPaused, Until: until, At: at, By: store.SourceYou}
	if err := f.rec.Write(ctx, func(tx store.Tx) error { return tx.PutAgent(rec) }); err != nil {
		f.t.Fatal(err)
	}
	f.restart()
}

var keys struct {
	mu sync.Mutex
	n  int
}

func nextKey() string {
	keys.mu.Lock()
	defer keys.mu.Unlock()
	keys.n++
	return "test-key-" + time.Duration(keys.n).String()
}

// column returns the ids in the board's column id, in order.
func (f *fixture) column(id model.ColumnID) []string {
	f.t.Helper()
	for _, c := range f.Board("").Columns {
		if c.ID == id {
			ids := make([]string, 0, len(c.Rows))
			for _, a := range c.Rows {
				ids = append(ids, a.ID)
			}
			return ids
		}
	}
	f.t.Fatalf("no column %s", id)
	return nil
}

func ids(keys ...string) []string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, AgentID("local", k))
	}
	return out
}

var errDiskFull = errors.New("database or disk is full")

// sessionIDs returns the session ids of cs, in order.
func sessionIDs(cs []store.Conversation) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.SessionID
	}
	return out
}
