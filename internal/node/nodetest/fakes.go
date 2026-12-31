package nodetest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// harnessID is the fake harness's id, which specs and queries name.
const harnessID = "fake"

// fakeHarness is a harness whose sessions, transcripts, work and facts the
// suite sets. It lists its sessions plus a run for each session the fake
// runtime hosts; its server, once set, runs every session.
type fakeHarness struct {
	rt    *fakeRuntime // nil for a node without a runtime
	procs *fakeProcesses

	mu       sync.Mutex
	runs     []node.Run
	server   platform.Proc
	records  map[string][]model.Record // by session
	appended chan struct{}             // closed and replaced when a record is added
	// slow hides the runtime's sessions, like a harness slow to list a run
	// just started.
	slow bool
}

// secondID is the second harness's id, on a node that runs two.
const secondID = "second"

// secondHarness is a harness beside the fake one: not installed until
// installed says so, then listing runs, or failing with err.
type secondHarness struct {
	mu        sync.Mutex
	installed bool
	runs      []node.Run
	err       error
}

func (*secondHarness) ID() string            { return secondID }
func (*secondHarness) Name() string          { return "Second" }
func (*secondHarness) Matches([]string) bool { return false }

func (*secondHarness) Launch(node.RunSpec) (harness.Command, error) {
	return harness.Command{}, node.ErrNotInstalled
}

func (h *secondHarness) Observe(context.Context) (harness.Observation, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.err != nil:
		return harness.Observation{}, h.err
	case !h.installed:
		return harness.Observation{}, nil
	}
	return harness.Observation{Runs: slices.Clone(h.runs), Path: "/opt/fake/bin/second"}, nil
}

func (h *secondHarness) now(installed bool, err error, runs ...node.Run) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.installed, h.err, h.runs = installed, err, runs
}

func newHarness(rt *fakeRuntime, procs *fakeProcesses) *fakeHarness {
	return &fakeHarness{rt: rt, procs: procs, records: map[string][]model.Record{}, appended: make(chan struct{})}
}

func (*fakeHarness) ID() string            { return harnessID }
func (*fakeHarness) Name() string          { return "Fake" }
func (*fakeHarness) Matches([]string) bool { return false }

func (*fakeHarness) Launch(spec node.RunSpec) (harness.Command, error) {
	return harness.Command{Argv: []string{"/opt/fake/bin/fake"}, Env: spec.Env}, nil
}

// list adds r to the harness's sessions and makes its process (or, without
// one, its pane's) live.
func (h *fakeHarness) list(r node.Run) {
	if r.PID > 0 {
		h.procs.add(r.PID, r.StartedAt, 1, "fake")
	} else {
		h.procs.add(r.Pane.PID, r.Pane.StartedAt, 1, "fake")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.runs = append(h.runs, r)
}

// serve starts the harness's server, which runs every session.
func (h *fakeHarness) serve(pid int, start time.Time) {
	h.procs.add(pid, start, 1, "fake-server")
	h.mu.Lock()
	defer h.mu.Unlock()
	h.server = platform.Proc{PID: pid, Start: start}
}

func (h *fakeHarness) Server(string) (int, time.Time, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.server.PID, h.server.Start, h.server.PID > 0
}

func (h *fakeHarness) Observe(context.Context) (harness.Observation, error) {
	h.mu.Lock()
	runs, slow := slices.Clone(h.runs), h.slow
	h.mu.Unlock()
	if h.rt != nil && !slow {
		for _, s := range h.rt.hosted() {
			start := h.procs.started(s.PID)
			runs = append(runs, node.Run{
				Key: node.ProcessKey(s.PID, start), Harness: harnessID, PID: s.PID, StartedAt: start,
				Kind: model.KindInteractive, Cwd: "/work/hosted", Terminal: model.TerminalTmux,
				Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone,
			})
		}
	}
	return harness.Observation{Runs: runs, Path: "/opt/fake/bin/fake"}, nil
}

// End says the fake's processes end on SIGTERM within a second.
func (*fakeHarness) End() (syscall.Signal, time.Duration) { return syscall.SIGTERM, time.Second }

// write adds a record to session's transcript.
func (h *fakeHarness) write(session string, r model.Record) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records[session] = append(h.records[session], r)
	close(h.appended)
	h.appended = make(chan struct{})
}

// Read reads a window of a session's transcript as Claude's reader does,
// waiting up to q.Wait on an After read. A cursor is "c" plus a record index.
func (h *fakeHarness) Read(ctx context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	before, err := cursor(q.Before)
	if err != nil {
		return model.Transcript{}, err
	}
	after, err := cursor(q.After)
	if err != nil {
		return model.Transcript{}, err
	}
	limit := q.Limit
	if limit == 0 {
		limit = 100
	}
	wait := time.NewTimer(q.Wait)
	defer wait.Stop()
	for {
		h.mu.Lock()
		records, known := h.records[q.SessionID]
		appended := h.appended
		h.mu.Unlock()
		if !known {
			return model.Transcript{SessionID: q.SessionID, Records: []model.Record{}, Missing: true}, nil
		}
		from, to := max(0, len(records)-limit), len(records)
		switch {
		case q.Before != "":
			from, to = max(0, min(before, to)-limit), min(before, to)
		case q.After != "":
			from = min(after, to)
		}
		if q.After == "" || from < to || q.Wait == 0 {
			return model.Transcript{SessionID: q.SessionID, Records: slices.Clone(records[from:to]), Start: mark(from), End: mark(to)}, nil
		}
		select {
		case <-appended:
		case <-wait.C:
			return model.Transcript{SessionID: q.SessionID, Records: []model.Record{}, End: mark(to)}, nil
		case <-ctx.Done():
			return model.Transcript{}, ctx.Err()
		}
	}
}

// slowWord is a search the fake harness goes on with until it is given up on.
const slowWord = "slow"

// Search searches a session's transcript as an adapter does.
func (h *fakeHarness) Search(ctx context.Context, q node.SearchQuery) (model.Matches, error) {
	after, err := cursor(q.After)
	if err != nil {
		return model.Matches{}, err
	}
	if q.Search == slowWord {
		<-ctx.Done()
		return model.Matches{}, ctx.Err()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	records, known := h.records[q.SessionID]
	out := model.Matches{SessionID: q.SessionID, Item: q.Item, Matches: []model.Match{}, Missing: !known, End: mark(len(records))}
	if !known {
		return out, nil
	}
	m := harness.NewMatcher(q.Search, harness.SearchTime)
	for _, r := range records[min(max(after, 0), len(records)):] {
		m.Look(r)
	}
	m.Into(&out)
	return out, nil
}

// cursor parses a fake cursor, -1 for none; anything else is ErrBadCursor.
func cursor(c string) (int, error) {
	if c == "" {
		return -1, nil
	}
	n, err := strconv.Atoi(strings.TrimPrefix(c, "c"))
	if !strings.HasPrefix(c, "c") || err != nil || n < 0 {
		return 0, fmt.Errorf("%w: %q", node.ErrBadCursor, c)
	}
	return n, nil
}

func mark(i int) string { return "c" + strconv.Itoa(i) }

func (*fakeHarness) Running(node.WorkQuery) (model.WorkCounts, []string) {
	return model.WorkCounts{}, nil
}
func (*fakeHarness) KeepWork(int) {}

// Work is one running subagent for a session with a transcript.
func (h *fakeHarness) Work(_ context.Context, q node.WorkQuery) (model.Work, error) {
	if !h.known(q.SessionID) {
		return model.Work{SessionID: q.SessionID, Items: []model.WorkItem{}, Missing: true}, nil
	}
	items := []model.WorkItem{{ID: "agent-1", Kind: model.WorkSubagent, Label: "look around", Status: model.WorkRunning}}
	return model.Work{SessionID: q.SessionID, Items: items, Running: model.CountRunning(items)}, nil
}

// Facts is a prompt, a count of tool calls and a recap, for a session with a
// transcript.
func (h *fakeHarness) Facts(_ context.Context, q node.FactsQuery) (model.Facts, error) {
	if !h.known(q.SessionID) {
		return model.Facts{SessionID: q.SessionID, Since: q.Since, Missing: true}, nil
	}
	return model.Facts{
		SessionID: q.SessionID, Since: q.Since, Prompt: &model.Fact{Text: "fix the build"}, ToolCalls: model.Fact{Count: 3},
		Recap: &model.Fact{Text: "the build is fixed", From: model.FromRecap},
	}, nil
}

func (h *fakeHarness) known(session string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.records[session]
	return ok
}

// fakeServer is the fake runtime's server.
var fakeServer = tmux.Host{PID: 7, Started: time.Unix(1791858682, 0)}

// fakeRuntime is attn's tmux as the suite sets it: the sessions it hosts,
// each with its own process, and how typing into each goes.
type fakeRuntime struct {
	procs *fakeProcesses

	mu       sync.Mutex
	sessions []tmux.Session
	nextPID  int
	// quits are the runs that quit on ctrl+c, on the first, and killed those
	// that got a hangup.
	quits  map[string]bool
	killed []string
	// exits makes a created run exit at once, leaving no session.
	exits bool
	// sendErr is how typing into each run fails, by run id.
	sendErr map[string]error
	sent    []string
	hinted  map[string]string
	lines   []model.StatusLine
	views   []model.View
}

func newRuntime(procs *fakeProcesses) *fakeRuntime {
	procs.add(fakeServer.PID, fakeServer.Started, 1, "tmux")
	return &fakeRuntime{procs: procs, nextPID: 5000, quits: map[string]bool{}, sendErr: map[string]error{}}
}

// Create starts a session with a new process for spec's run, unless one
// already exists: a run id starts once.
func (r *fakeRuntime) Create(_ context.Context, spec tmux.Spec) (tmux.Host, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.exits || slices.ContainsFunc(r.sessions, func(s tmux.Session) bool { return s.ID == spec.ID }) {
		return fakeServer, nil
	}
	r.nextPID++
	r.procs.add(r.nextPID, time.UnixMicro(time.Now().UnixMicro()), fakeServer.PID, "fake")
	r.sessions = append(r.sessions, tmux.Session{ID: spec.ID, PID: r.nextPID})
	r.quits[spec.ID] = spec.Quits
	return fakeServer, nil
}

// Respawn finds no session: the suite only asks it of ended runs.
func (*fakeRuntime) Respawn(context.Context, tmux.Spec) (tmux.Host, error) {
	return tmux.Host{}, tmux.ErrNoSession
}

func (r *fakeRuntime) Has(_ context.Context, id string) (tmux.Host, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return fakeServer, slices.ContainsFunc(r.sessions, func(s tmux.Session) bool { return s.ID == id }), nil
}

func (r *fakeRuntime) List(context.Context) (tmux.Listing, error) {
	return tmux.Listing{Host: fakeServer, Version: "3.8", Sessions: r.hosted()}, nil
}

func (*fakeRuntime) Clients(context.Context) ([]tmux.Viewer, error) { return nil, nil }

func (r *fakeRuntime) hosted() []tmux.Session {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sessions)
}

func (r *fakeRuntime) Send(_ context.Context, id, text string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.sendErr[id]; err != nil {
		return err
	}
	r.sent = append(r.sent, id+" "+text)
	return nil
}

// SendGuarded is for no harness of the suite's.
func (r *fakeRuntime) SendGuarded(ctx context.Context, id, text string, _ func(context.Context, bool) error) error {
	return r.Send(ctx, id, text)
}

func (*fakeRuntime) Took(context.Context, string) error { return nil }

func (r *fakeRuntime) Kill(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.end(id)
	r.killed = append(r.killed, id)
	return nil
}

// end ends run id's session and reports whether it was there. Callers hold mu.
func (r *fakeRuntime) end(id string) bool {
	n := len(r.sessions)
	r.sessions = slices.DeleteFunc(r.sessions, func(s tmux.Session) bool { return s.ID == id })
	return len(r.sessions) < n
}

func (r *fakeRuntime) Ending(_ context.Context, id string) (tmux.Ending, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return tmux.Ending{Host: fakeServer, Quits: r.quits[id]}, nil
}

func (r *fakeRuntime) Interrupt(_ context.Context, id string, _ int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.end(id) {
		return tmux.ErrNoSession
	}
	return nil
}

func (*fakeRuntime) HangUp(context.Context, string, int) error { return tmux.ErrNoSession }

// EndIdle ends the server once it hosts nothing.
func (r *fakeRuntime) EndIdle(context.Context) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sessions) == 0, nil
}

func (r *fakeRuntime) SetHints(_ context.Context, hints map[string]string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hinted = maps.Clone(hints)
	return nil
}

func (*fakeRuntime) LastKey(context.Context, string) (time.Time, error) { return time.Time{}, nil }

func (*fakeRuntime) SetNote(context.Context, string, string) error { return nil }

func (*fakeRuntime) AtRest(context.Context, string, tmux.Rest) error { return nil }

func (*fakeRuntime) SendAtRest(context.Context, string, string, tmux.Rest) error { return nil }

func (*fakeRuntime) Empty(context.Context, string, time.Time, time.Time) (bool, error) {
	return true, nil
}

func (*fakeRuntime) Answered(context.Context, string, time.Time) error { return nil }

func (r *fakeRuntime) SetStatusLines(_ context.Context, setting model.StatusLine, view model.View) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines, r.views = append(r.lines, setting), append(r.views, view)
	return nil
}

// fakeProcesses is the machine's process table as the suite sets it.
type fakeProcesses struct {
	mu    sync.Mutex
	procs map[int]platform.Proc
	env   map[int][]string
}

func newProcesses() *fakeProcesses {
	return &fakeProcesses{procs: map[int]platform.Proc{}, env: map[int][]string{}}
}

func (p *fakeProcesses) add(pid int, start time.Time, ppid int, comm string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.procs[pid] = platform.Proc{PID: pid, PPID: ppid, Start: start, Comm: comm}
}

func (p *fakeProcesses) started(pid int) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.procs[pid].Start
}

func (p *fakeProcesses) List() ([]platform.Proc, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Collect(maps.Values(p.procs)), nil
}

func (p *fakeProcesses) Usage(pid int) (platform.Usage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.procs[pid]; !ok {
		return platform.Usage{}, platform.ErrNoProcess
	}
	return platform.Usage{CPU: time.Second, Memory: 64 << 20}, nil
}

func (p *fakeProcesses) Info(pid int) (platform.Proc, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	proc, ok := p.procs[pid]
	if !ok {
		return platform.Proc{}, platform.ErrNoProcess
	}
	return proc, nil
}

func (p *fakeProcesses) Start(pid int) (time.Time, error) {
	proc, err := p.Info(pid)
	return proc.Start, err
}

func (*fakeProcesses) Args(int) ([]string, error) { return nil, platform.ErrNoProcess }

func (p *fakeProcesses) Env(pid int) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.procs[pid]; !ok {
		return nil, platform.ErrNoProcess
	}
	env, ok := p.env[pid]
	if !ok {
		return nil, platform.ErrNoEnv
	}
	return env, nil
}

// Signal ends the process at once, whatever the signal.
func (p *fakeProcesses) Signal(pid int, _ syscall.Signal) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.procs[pid]; !ok {
		return platform.ErrNoProcess
	}
	delete(p.procs, pid)
	return nil
}

func (*fakeProcesses) ClockMoved() (time.Duration, error) { return 0, nil }

// queuedHarness is the fake harness as one that keeps a queue of messages for
// each session, as Codex does, and takes none; each run is on session.
type queuedHarness struct {
	*fakeHarness
	refusal error
	queue   map[string]string // by its id there: "<session> <text>"
}

func (h *queuedHarness) refuse(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.refusal = err
}

func (h *queuedHarness) on() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Collect(maps.Values(h.queue))
}

func (h *queuedHarness) Enqueue(_ context.Context, session, id, text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.refusal != nil {
		return h.refusal
	}
	h.queue = map[string]string{id: session + " " + text}
	return nil
}

func (h *queuedHarness) Dequeue(_ context.Context, _, id string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, on := h.queue[id]
	delete(h.queue, id)
	return on, nil
}

func (h *queuedHarness) Observe(ctx context.Context) (harness.Observation, error) {
	obs, err := h.fakeHarness.Observe(ctx)
	for i := range obs.Runs {
		obs.Runs[i].Conversation.SessionID = session
	}
	return obs, err
}

// servedHarness is the fake harness as one whose sessions live in a server
// apart from the TUIs that show them, as OpenCode's do: each pane the
// runtime hosts shows its run's session on screen, and a second session
// among its tabs, neither with a process of its own. It begins sessions
// under ids it mints, gets ready before each start, and stops a turn
// while its server runs.
type servedHarness struct {
	*fakeHarness
	minted   int
	sessions map[string]string // by run id: the session it was launched on
	readied  []string          // the run ids Ready was asked for
}

func (h *servedHarness) NewSession() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.minted++
	return fmt.Sprintf("ses_minted%d", h.minted)
}

func (h *servedHarness) Launch(spec node.RunSpec) (harness.Command, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sessions[spec.ID] = spec.Resume + spec.Begin
	return harness.Command{Argv: []string{"/opt/fake/bin/fake", "--session", spec.Resume + spec.Begin}, Env: spec.Env}, nil
}

func (h *servedHarness) Ready(_ context.Context, spec node.RunSpec) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.readied = append(h.readied, spec.ID)
	return nil
}

// Interrupt stops the turn of the paned session alone, the one running.
func (h *servedHarness) Interrupt(_ context.Context, session string) (bool, error) {
	if _, _, ok := h.Server(session); !ok {
		return false, node.ErrNoProcess
	}
	return session == paned().Conversation.SessionID, nil
}

func (h *servedHarness) Observe(ctx context.Context) (harness.Observation, error) {
	obs, err := h.fakeHarness.Observe(ctx)
	if err != nil {
		return obs, err
	}
	obs.Runs = slices.DeleteFunc(obs.Runs, func(r node.Run) bool { return r.Cwd == "/work/hosted" })
	for _, s := range h.rt.hosted() {
		h.mu.Lock()
		session := h.sessions[s.ID]
		h.mu.Unlock()
		start := h.procs.started(s.PID)
		pane := node.Pane{Key: node.ProcessKey(s.PID, start), PID: s.PID, StartedAt: start}
		onScreen, tab := pane, pane
		onScreen.Screen = true
		obs.Runs = append(obs.Runs,
			node.Run{Key: "fake:" + session, Harness: harnessID, Kind: model.KindInteractive, Cwd: "/work/hosted", Terminal: model.TerminalTmux,
				Pane: onScreen, Conversation: node.Conversation{SessionID: session}, Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone},
			node.Run{Key: "fake:tab-" + session, Harness: harnessID, Kind: model.KindInteractive, Cwd: "/work/hosted", Terminal: model.TerminalTmux,
				Pane: tab, Conversation: node.Conversation{SessionID: "tab-" + session}, Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone})
	}
	return obs, nil
}
