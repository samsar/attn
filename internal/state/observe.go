package state

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// detailEnded is the activity detail of an agent whose run is gone.
const detailEnded = "ended"

// detailNotSeen is that of one on this Mac whose run, from before the daemon
// started, its harness hasn't been able to look for since; notSeen words a
// host's.
const detailNotSeen = "unknown: attn hasn't been able to see it since it started"

// Apply takes in a node snapshot observed at now and reports whether anything a
// client shows changed, advancing the sequence only then. Events are recorded
// and runs ended only for agents the snapshot observes (observes). If the store
// can't take the changes, agents still show their activity and the rest waits
// for a write that works.
func (s *State) Apply(snap node.Snapshot, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	s.health, s.hosts = snap.Health, snap.Hosts
	s.noteFound()
	s.noteSleeps(snap)
	usageChanged := s.takeUsage(snap.Usage)
	observed := s.observingAny()
	snap.Runs = s.placed(snap.Runs, "")

	var (
		next map[string]agent
		b    *batch
	)
	for {
		var err error
		next, b, err = s.observe(snap, "", now)
		if err != nil {
			s.stored(err, now)
			return s.settle(usageChanged, now)
		}
		if len(b.merges) == 0 || s.mergeBackedUp {
			break
		}
		s.mu.Unlock()
		err = s.ensureMergeBackup(now)
		s.mu.Lock()
		if err != nil {
			s.stored(err, now)
			shown := s.withActivity(next)
			s.updateSeen(&s.observed, shown)
			return s.replace(shown, usageChanged, now)
		}
	}
	// Only a view the agents took in counts as answered, and they take it
	// whether or not attn.db does.
	s.noteAnswers(snap, now)
	b.samples = s.samples
	s.hostPositions(b, snap.Hosts, now)
	if err := s.commitMerging(b, now); err != nil {
		shown := s.withActivity(next)
		s.updateSeen(&s.observed, shown)
		return s.replace(shown, usageChanged, now)
	}
	s.samples = nil
	for id, rec := range b.agents {
		if a, ok := next[id]; ok {
			a.rec = rec
			next[id] = a
		}
	}
	s.updateSeen(&s.fresh, next)
	s.updateSeen(&s.observed, next)
	if observed {
		s.forgetHeard(next)
	}
	changed := s.replace(next, usageChanged, now)
	s.heardPrompts(snap, now)
	s.movedOn(now)
	if s.confirm(snap, now) {
		s.settle(true, now)
		changed = true
	}
	if s.heardDesk(now) {
		s.settle(true, now)
		changed = true
	}
	if observed && s.observedHosting(now) {
		changed = true
	}
	if observed && s.advanceRestarts(now) {
		s.settle(true, now)
		changed = true
	}
	if observed && s.advanceMoves(now) {
		s.settle(true, now)
		changed = true
	}
	return changed
}

// placed drops runs naming no harness their node runs, a node bug attn won't
// guess at: each is logged once, counted as skipped and its agent left alone. A
// new agent for one would fail attn.db's CHECK. Callers hold mu.
func (s *State) placed(runs []node.Run, only string) []node.Run {
	var strays map[string]bool
	if len(s.strays) > 0 && only != "" {
		strays = make(map[string]bool, len(s.strays))
		for key := range s.strays {
			if !strings.HasPrefix(key, node.OnHost(only, "")) {
				strays[key] = true
			}
		}
	}
	var kept []node.Run
	for i, r := range runs {
		if s.runsHarness(s.hostOf(r), r.Harness) {
			if of := s.hosted[cmp.Or(r.RunID, r.Pane.RunID)].Harness; of != "" && of != r.Harness { // launched in the pane of a run its node doesn't look at
				if kept == nil {
					kept = slices.Clone(runs[:i])
				}
				r.RunID, r.Attached, r.AttachedIn, r.Pane.RunID = "", false, "", ""
				kept = append(kept, r)
				continue
			}
			if kept != nil {
				kept = append(kept, r)
			}
			continue
		}
		if kept == nil {
			kept = make([]node.Run, i, len(runs))
			copy(kept, runs[:i])
		}
		if !s.strays[r.Key] {
			s.log.Warn("skipped a run of no harness the node runs", "run", r.Key, "harness", r.Harness)
		}
		if strays == nil {
			strays = map[string]bool{}
		}
		strays[r.Key] = true
	}
	s.strays = strays
	if kept == nil {
		return runs
	}
	return kept
}

// commitMerging commits b, an observation's writes, as commit does. Callers
// must ensure ensureMergeBackup has run before calling commitMerging with a
// non-empty b.merges. Callers hold mu.
func (s *State) commitMerging(b *batch, now time.Time) error {
	if err := s.commit(b, now); err != nil {
		return err
	}
	for _, m := range b.merges {
		s.log.Info("merged agent", "from", m.from, "into", m.into, "run", m.run)
		s.moveReplies(m.from, m.into)
		s.moveProposals(m.from, m.into)
		s.moveTasks(m.from, m.into)
		s.moveHosted(m.from, m.into)
		s.moveRestarts(m.from, m.into)
		s.mergeMoves(m.from, m.into)
	}
	return nil
}

// ensureMergeBackup copies attn.db before the daemon's first merge without
// holding mu. Callers must NOT hold mu.
func (s *State) ensureMergeBackup(now time.Time) error {
	s.mergeBackupMu.Lock()
	defer s.mergeBackupMu.Unlock()
	s.mu.RLock()
	done := s.mergeBackedUp
	s.mu.RUnlock()
	if done {
		return nil
	}
	ctx, cancel := storeCtx()
	defer cancel()
	name, err := s.store.Backup(ctx, store.BackupBeforeMerge, now)
	if err != nil {
		return fmt.Errorf("back up attn.db before merging agents: %w", err)
	}
	s.mu.Lock()
	s.mergeBackedUp = true
	s.mu.Unlock()
	s.log.Info("backed up attn.db", "backup", filepath.Base(name))
	return nil
}

// updateSeen advances *base in place to next for agents the snapshot observes,
// keeping *base for the rest, so a quiet harness or host changes nothing and
// steady-state polls avoid allocating map copies. Callers hold mu.
func (s *State) updateSeen(base *map[string]agent, next map[string]agent) {
	if *base == nil {
		*base = make(map[string]agent, len(next))
	}
	m := *base
	for id, a := range m {
		if s.observes(a.rec) && !s.neverSeen(a) {
			if _, ok := next[id]; !ok {
				delete(m, id)
			}
		}
	}
	for id, a := range next {
		if s.observes(a.rec) && !s.neverSeen(a) {
			if cur, ok := m[id]; !ok || cur != a {
				m[id] = a
			}
		}
	}
}

// neverSeen reports whether a's run is one from before its node began that
// hasn't been seen since, while its harness has some it can't see
// (node.HarnessHealth's Unseen), so that it may be one of them. This Mac's node
// began with the daemon; a host's, which its log outlives, says which those are
// (node.Host's Unseen). Callers hold mu.
func (s *State) neverSeen(a agent) bool {
	if a.rec.Host == s.opts.NodeID {
		return a.run != "" && a.unshown && s.healthOf(a.rec.Harness).Unseen
	}
	on := s.reachOf(a.rec.Host, a.rec.Harness)
	return on.observed && slices.Contains(on.host.Unseen, a.run)
}

// forgetHeard drops the last hook report times of runs no longer live. Callers
// hold mu.
func (s *State) forgetHeard(next map[string]agent) {
	if len(s.heard) == 0 {
		return
	}
	live := make(map[string]bool, len(next))
	for _, a := range next {
		live[a.run] = true
	}
	for key := range s.heard {
		if !live[key] {
			delete(s.heard, key)
		}
	}
}

// withActivity returns the agents with each run's activity from next, but
// identity, runs and intents as last saved and fresh unchanged, so the change
// events are written once a write works.
func (s *State) withActivity(next map[string]agent) map[string]agent {
	out := maps.Clone(s.agents)
	for id, a := range out {
		n, ok := next[id]
		if !ok || a.run == "" || n.run != a.run {
			continue
		}
		a.pid, a.process, a.tty, a.terminal, a.terminalID, a.runID = n.pid, n.process, n.tty, n.terminal, n.terminalID, n.runID
		a.attached, a.attachedIn, a.shownBy, a.tab = n.attached, n.attachedIn, n.shownBy, n.tab
		a.context, a.model, a.spent, a.spends, a.version = n.context, n.model, n.spent, n.spends, n.version
		a.activity, a.because, a.background, a.work, a.shellLeft, a.detail = n.activity, n.because, n.background, n.work, n.shellLeft, n.detail
		a.unsure = n.unsure
		a.since, a.sighted, a.known, a.turn, a.unshown, a.pending, a.startedBy, a.started = n.since, n.sighted, n.known, n.turn, n.unshown, n.pending, n.startedBy, n.started
		a.lastLive, a.machine, a.machineSince = n.lastLive, n.machine, n.machineSince
		out[id] = a
	}
	return out
}

// observe works out the agents snap shows and what that writes; unobserved
// agents end nothing, and a silent host's are held as unknown. With only, snap
// is that host's runs alone.
func (s *State) observe(snap node.Snapshot, only string, now time.Time) (map[string]agent, *batch, error) {
	found, err := s.resolve(snap.Runs)
	if err != nil {
		return nil, nil, err
	}
	var merged map[string]bool
	for _, f := range found {
		if f.merge != "" {
			if merged == nil {
				merged = map[string]bool{}
			}
			merged[f.merge] = true
		}
	}
	b := newBatch()
	next := make(map[string]agent, len(snap.Runs))
	for i, r := range snap.Runs {
		a, err := s.observeRun(b, found[i], r, now)
		if err != nil {
			return nil, nil, err
		}
		next[found[i].id] = a
	}
	for id, a := range s.agents {
		if _, live := next[id]; live || merged[id] {
			continue
		}
		if only != "" && a.rec.Host != only {
			next[id] = a
			continue
		}
		// A run placed skipped hasn't ended.
		if a.run != "" && !s.strays[a.run] {
			on := s.reachOf(a.rec.Host, a.rec.Harness)
			if !on.answers {
				next[id] = away(a, on.host, s.answeredAt[a.rec.Host])
				continue
			}
			a = a.back()
			switch {
			case on.host.StaleFor(a.rec.Harness):
				// Its node answers but hasn't looked: it just started and shows
				// none of the harness's runs yet.
				next[id] = asUnknown(a, notLooked(on.host))
				continue
			case s.neverSeen(a) && snap.Exits[a.run] == "":
				next[id] = asUnknown(a, notSeen(on.host))
				continue
			case s.observes(a.rec):
				ended, err := s.endRun(b, a, snap, now)
				if err != nil {
					return nil, nil, err
				}
				a = ended
			}
		}
		// An ended run leaves the board and the state unless you hold its agent
		// (then it stays in its column, marked ended), it is due, or attn is
		// resuming it.
		if s.follows(a) {
			next[id] = a
		}
	}
	if err := s.leftInPane(b, next, now); err != nil {
		return nil, nil, err
	}
	if err := s.observedProposals(b, next, now); err != nil {
		return nil, nil, err
	}
	return next, b, nil
}

// how records how a run's agent was found.
type how int

const (
	byRun    how = iota // the run is known: the same agent
	resumed             // its conversation is known, in a new process
	created             // neither: a new agent
	parked              // a background job its pane's session parked: that session's agent
	unparked            // a session Claude lists again after parking: its agent, whose job goes on as another
)

// resolution is the agent a run belongs to, how it was found, and any agent
// made of the run earlier, which merges into it. A job whose session was
// unparked is forked into an agent of its own.
type resolution struct {
	id     string
	how    how
	merge  string
	forked bool
}

// resolve finds each run's agent in two passes, known runs and parked jobs
// first, then the rest by the run attn started them in, by conversation or as
// new agents, so a resumed conversation never claims an agent whose own run is
// still live.
func (s *State) resolve(runs []node.Run) ([]resolution, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	byKey := make(map[string]string, len(s.agents))
	for id, a := range s.agents {
		if a.run != "" {
			byKey[a.run] = id
		}
		if a.pane != "" {
			byKey[a.pane] = id
		}
	}
	agentOf := func(key string) (string, error) {
		if id, ok := byKey[key]; ok {
			return id, nil
		}
		id, err := s.store.AgentForRun(ctx, key)
		if isNotFound(err) {
			return "", nil
		}
		return id, err
	}
	found := make([]resolution, len(runs))
	for i, r := range runs {
		id, err := agentOf(r.Key)
		if err != nil {
			return nil, err
		}
		if id != "" {
			found[i] = resolution{id: id, how: byRun}
		}
		if !r.Parked() {
			continue
		}
		if found[i], err = s.parkedIn(ctx, r.Pane, found[i], agentOf); err != nil {
			return nil, err
		}
	}
	unpark(runs, found)
	live := map[string]bool{}
	for _, f := range found {
		if f.id != "" {
			live[f.id] = true
		}
	}
	for i, r := range runs {
		switch {
		case found[i].id != "":
			continue
		case found[i].forked:
			// Not the id of the run it was first seen in, since the agent it
			// leaves may have that one.
			found[i] = resolution{id: AgentID(s.hostOf(r), "fork\x00"+r.Key), how: created}
			live[found[i].id] = true
			continue
		}
		id := s.startedFor(r)
		if id == "" || live[id] {
			var err error
			if id, err = s.resumed(ctx, r.Conversation.SessionID, s.hostOf(r), live); err != nil {
				return nil, err
			}
		}
		found[i] = resolution{id: id, how: resumed}
		if id == "" {
			found[i] = resolution{id: AgentID(s.hostOf(r), r.Key), how: created}
		}
		live[found[i].id] = true
	}
	return found, nil
}

// startedFor returns the agent attn started r's process for, in its tmux,
// whatever conversation it has: a harness may ask you something before it opens
// one, or begin another. "" for a run with no process of its own, a session of
// its harness's server that any TUI may show. Callers hold mu.
func (s *State) startedFor(r node.Run) string {
	if r.PID == 0 || r.RunID == "" {
		return ""
	}
	return s.hosted[r.RunID].AgentID
}

// parkedIn returns the agent of a job that pane's session parked: the session's
// agent, by its run or its conversation. An agent attn made of the job earlier
// merges into it.
func (s *State) parkedIn(ctx context.Context, pane node.Pane, f resolution, agentOf func(string) (string, error)) (resolution, error) {
	owner, err := agentOf(pane.Key)
	if err != nil {
		return resolution{}, err
	}
	if owner == "" && pane.SessionID != "" {
		switch owner, err = s.store.AgentForSession(ctx, pane.SessionID); {
		case isNotFound(err):
			owner = ""
		case err != nil:
			return resolution{}, err
		}
	}
	switch {
	case owner == "" || owner == f.id:
		return f, nil
	case f.id == "":
		return resolution{id: owner, how: parked}, nil
	}
	return resolution{id: owner, how: parked, merge: f.id}, nil
}

// unpark settles agents claimed by two runs, which only parking causes: the
// unparked session carries its agent again, and the job becomes a fork with an
// agent of its own.
func unpark(runs []node.Run, found []resolution) {
	first := map[string]int{}
	for i := range found {
		id := found[i].id
		if id == "" {
			continue
		}
		j, claimed := first[id]
		if !claimed {
			first[id] = i
			continue
		}
		keep, drop := j, i
		if runs[i].Kind == model.KindInteractive && runs[j].Kind != model.KindInteractive {
			keep, drop = i, j
		}
		if runs[keep].Kind == model.KindInteractive {
			found[keep].how = unparked
		}
		found[drop], first[id] = resolution{forked: true}, keep
	}
}

// resumed returns the agent whose conversation is sessionID on host, unless it
// already has a run in this snapshot, or "".
func (s *State) resumed(ctx context.Context, sessionID, host string, live map[string]bool) (string, error) {
	if sessionID == "" {
		return "", nil
	}
	id, err := s.store.AgentForSession(ctx, sessionID)
	switch {
	case isNotFound(err):
		return "", nil
	case err != nil:
		return "", err
	case live[id]:
		return "", nil
	}
	if same, err := s.sameHost(ctx, id, host); err != nil || !same {
		return "", err
	}
	return id, nil
}

// observeRun returns agent id as run r shows it, writing what changed and
// applying the run's intent rules; for an unobserved agent only the run is
// updated. An agent's harness and host never change.
func (s *State) observeRun(b *batch, found resolution, r node.Run, now time.Time) (agent, error) {
	id, isNew := found.id, found.how == created
	prev, known := s.agents[id]
	rec := prev.rec
	switch {
	case isNew:
		rec = store.Agent{ID: id, Host: s.hostOf(r), Harness: r.Harness, CreatedAt: bornAt(r, now), Intent: store.Intent{Kind: model.IntentActive, At: now}}
	case !known:
		var err error
		ctx, cancel := storeCtx()
		rec, err = s.store.Agent(ctx, id)
		cancel()
		if err != nil {
			return agent{}, err
		}
	}
	observed := s.observes(rec)
	a := agent{
		rec: rec, run: r.Key, pane: parkedOn(r), startedBy: r.StartedBy, started: stamp(r.StartedAt), pid: r.PID, process: r.Process(), tty: r.TTY, terminal: r.Terminal, terminalID: r.TerminalID, runID: r.RunID, attached: r.Attached, attachedIn: r.AttachedIn,
		shownBy: shownByOf(r.Pane), tab: tabOf(r),
		context: r.Conversation.Context, model: r.Conversation.Model, spent: spentOf(r), spends: r.Conversation.Spent != nil, version: r.Version,
		activity: r.Activity, because: r.Because, background: r.Background, work: r.Work, shellLeft: r.ShellLeft, unsure: r.Unsure, detail: r.Detail,
		pending: r.Pending, known: doingOf(r), cantMove: r.CantMove,
	}
	if found.merge != "" {
		b.merges = append(b.merges, merge{from: found.merge, into: id, run: r.Key})
		if err := s.keepCard(&a, found.merge); err != nil {
			return agent{}, err
		}
	}
	if !r.HeardAt.IsZero() {
		s.heard[r.Key] = r.HeardAt
	}
	if r.Activity == model.ActivityUnknown {
		a.known = doing{}
		if prev.run == r.Key {
			a.known = prev.known
		}
	}
	if prev.run == r.Key {
		a.turn = prev.turn
	}
	// An older one than that is of a conversation it has gone back to, or back in.
	if at := stamp(r.TurnAt); r.Activity != model.ActivityUnknown && at.After(a.turn) {
		a.turn = at
	}
	// A stale view shows its runs as unknown without observing a change; once
	// it recovers, since is judged against the last view that observed
	// something, so the gap doesn't restamp it.
	base := s.observed
	if s.viewStale(rec) {
		base = s.agents
	}
	was, seen := base[id]
	a.since = since(was, seen, turnBetween(was, a), r, now)
	if hint := stamp(r.ChangedAt); !hint.After(now) {
		a.changed = hint
	}
	a.sighted = !seen && a.changed.IsZero() || seen && was.sighted && a.since.Equal(was.since)

	newRun := prev.run != r.Key
	// Of a run that goes on, a look that can't tell what it does may not name its
	// conversation, title or folder either: each is as on record then.
	cantTell := !newRun && r.Activity == model.ActivityUnknown
	session := r.Conversation.SessionID
	if r.Opening || cantTell && session == "" {
		// One attn resumes keeps the conversation it is to go on with.
		session = rec.SessionID
	}
	if cantTell {
		r.Cwd = cmp.Or(r.Cwd, rec.Cwd)
	}
	// Another conversation doesn't go by the last one's title.
	untitled := cantTell && session == rec.SessionID && r.Conversation.Title == "" && r.Name == ""
	// A run of the agent's own that had ended is live again under its key: a
	// session keyed by itself rather than by a process (OpenCode's) that a TUI
	// shows again.
	again := found.how == byRun && newRun && prev.run == ""
	newConversation := !isNew && !newRun && session != "" && session != rec.SessionID
	a.rec.Kind, a.rec.Cwd, a.rec.SessionID = r.Kind, r.Cwd, session
	a.rec.Begun = session != "" && ((rec.Begun && session == rec.SessionID) || (observed && begun(r)))
	if rec.Title == "" || !r.Opening && !untitled {
		a.rec.Title, a.rec.TitleSource = s.title(r)
	}
	// A live run in sight: whatever came due, ended or failed to resume
	// meanwhile, the agent shows what it is doing again.
	a.rec.Due = a.rec.Due && !observed
	if observed {
		a.rec.Exit, a.rec.ResumeFailed = "", ""
	}
	s.hostedSeen(b, id, r, observed, now)
	if a.rec != rec || isNew || newRun || newConversation {
		b.save(a.rec)
	}
	if newRun {
		b.runs = append(b.runs, store.Run{Key: r.Key, AgentID: id, PID: r.PID, StartedAt: now})
	}
	if was, kept := s.argsKept[r.Key]; r.ArgsRead && (!kept || !slices.Equal(was, r.Args)) {
		b.args = append(b.args, runArgs{key: r.Key, args: r.Args})
	}
	// The session that parked its conversation in this job is a live run of the
	// agent's while its pane shows the job; it started before the job, so the
	// job stays the agent's latest run.
	if a.pane != "" && a.pane != prev.pane {
		b.runs = append(b.runs, store.Run{Key: a.pane, AgentID: id, PID: r.Pane.PID, StartedAt: startTime(r.Pane.StartedAt, now)})
	}
	if session != "" && (isNew || newRun || newConversation) {
		b.convs = append(b.convs, conversation{sessionID: session, agentID: id, at: now})
	}
	if !observed {
		return a, nil
	}
	// Resumed in a new process while the old run was followed: that run is
	// gone, or it would have claimed the agent first, unless it is the session
	// that parked the conversation in this job.
	if newRun && prev.run != "" && prev.run != a.pane && found.how != unparked {
		if err := writeRunEnded(b, prev, now, runPayload{Restart: s.restartEnds(prev), Move: s.moveEnds(prev)}); err != nil {
			return agent{}, err
		}
	}
	// The pane no longer shows the job: its session's process ended.
	if prev.pane != "" && prev.pane != a.pane && prev.pane != r.Key {
		if err := endPane(b, a.rec, prev.pane, now); err != nil {
			return agent{}, err
		}
	}
	if found.merge != "" {
		if err := b.event(a.rec, now, store.SourcePoll, store.EventMerged, mergedPayload{Agent: found.merge, Run: r.Key}); err != nil {
			return agent{}, err
		}
	}
	var err error
	switch {
	case isNew:
		err = b.event(a.rec, now, store.SourcePoll, store.EventAdopted, adoptedPayload{Run: r.Key, Activity: a.activity, Because: a.because, Background: a.background})
	case found.how == parked:
		err = b.event(a.rec, now, store.SourcePoll, store.EventRunParked, parkPayload{Run: a.pane, Job: r.Key})
	case found.how == unparked:
		err = b.event(a.rec, now, store.SourcePoll, store.EventRunUnparked, parkPayload{Run: r.Key, Job: prev.run})
	case newRun:
		err = b.event(a.rec, now, store.SourcePoll, store.EventRunStarted, runPayload{
			Run: r.Key, Afresh: s.startsAfresh(id, r.RunID), Again: again, Activity: a.activity, Because: a.because,
		})
	case newConversation:
		err = b.event(a.rec, now, store.SourcePoll, store.EventConversationStarted, conversationPayload{SessionID: session, First: rec.SessionID == ""})
	}
	if err != nil {
		return agent{}, err
	}
	// The activity changed since the last observation that saw this run, or a
	// turn began and ended since, which is told as one that was seen to run.
	if f, ok := s.fresh[id]; ok && f.run == r.Key {
		if between := turnBetween(f, a); between || f.doing() != a.doing() {
			source := store.SourcePoll
			if r.By == node.ByHook {
				source = store.SourceHook
			}
			told := []activityPayload{{Activity: a.activity, Because: a.because, Background: a.background}}
			if between {
				told = slices.Insert(told, 0, activityPayload{Activity: model.ActivityRunning})
			}
			for _, p := range told {
				if err := b.event(a.rec, now, source, store.EventActivity, p); err != nil {
					return agent{}, err
				}
			}
		}
	}
	if !isNew && s.wentOn(a) {
		rec, err := s.clearNeeds(b, a.rec, a.since, now)
		if err != nil {
			return agent{}, err
		}
		a.rec = rec
	}
	// A run live again undoes only what its end did: done because you ended its
	// session. Your own done or drop stays, since a TUI reopening its tabs is
	// no act of yours.
	back := again && a.rec.Intent.By == store.SourceHook
	return s.runRules(b, a, found.how, back, now)
}

// wentOn reports whether a's run is running now where it may have needed you
// before: it did as last known, or there is nothing to judge from (a run first
// seen by this daemon); or whether it ran since. Callers hold mu.
func (s *State) wentOn(a agent) bool {
	from, ok := s.before(a)
	return a.activity == model.ActivityRunning && (!ok || from.activity == model.ActivityNeedsYou) || turnBetween(s.fresh[a.rec.ID], a)
}

// turnBetween reports whether a's run began a turn since from, an earlier look at
// it, that neither shows it at. Where from knew of none, only one begun since it
// entered what it did then counts: an older one had only not been told.
func turnBetween(from, a agent) bool {
	own := func(d doing) bool { return d.activity == model.ActivityRunning && !d.background }
	return from.run == a.run && from.known != (doing{}) && !own(from.known) && a.activity != model.ActivityUnknown && !own(a.known) &&
		a.turn.After(from.turn) && (!from.turn.IsZero() || a.turn.After(from.since))
}

// runRules applies the intent rules a run sets off: a put-away agent goes back
// to active when a new turn starts after you set it, and a done or dropped one
// also when resumed, live again, or needing you again. Callers hold mu.
func (s *State) runRules(b *batch, a agent, found how, back bool, now time.Time) (agent, error) {
	if found == byRun && s.resumesInto(a.rec.ID, a.runID) {
		// A run keyed by its session (OpenCode's) is known by its key when
		// resumed: the run attn resumed it in says so.
		found = resumed
	}
	var why string
	switch _, stopping := s.stops(a); a.rec.Intent.Kind {
	case model.IntentWaiting, model.IntentPaused:
		if s.startedRunning(a) {
			why = "it started running again"
		}
	case model.IntentDone, model.IntentDropped:
		switch {
		case stopping:
			// A run attn stops: the resume archiving ended, or the Claude
			// archiving ends.
		case found == resumed && s.ranSkipped(a):
			// That run, as it is stopped.
		case found == resumed && s.startsAfresh(a.rec.ID, a.runID):
			why = "attn started it again"
		case found == resumed:
			why = "its conversation was resumed"
		case back:
			why = "its run is live again"
		case s.startedRunning(a):
			why = "it started running again"
		case s.needsYouAgain(a):
			why = "it needs you again"
		}
	case model.IntentActive:
	}
	if why == "" {
		return a, nil
	}
	rec, err := setIntent(b, a.rec, store.Intent{Kind: model.IntentActive, At: now}, now, store.SourcePoll, why)
	if err != nil {
		return agent{}, err
	}
	a.rec = rec
	return a, nil
}

// startedRunning reports whether a's run started a turn of its own since its
// last observation and after you set its intent. A turn already running, or
// begun before you set it, doesn't count.
func (s *State) startedRunning(a agent) bool { return s.beganTurn(a, a.rec.Intent.At) }

// beganTurn reports whether a's run started a turn of its own since its last
// observation and after after, though it may be over. Callers hold mu.
func (s *State) beganTurn(a agent, after time.Time) bool {
	if turnBetween(s.fresh[a.rec.ID], a) && a.turn.After(after) {
		return true
	}
	from, ok := s.before(a)
	ownTurn := a.activity == model.ActivityRunning && !a.background
	return ok && (from.activity != model.ActivityRunning || from.background) && ownTurn && a.since.After(after)
}

// needsYouAgain reports whether a's run came to need you since its last
// observation and after you set its intent. Without hooks a short turn can go
// unseen.
func (s *State) needsYouAgain(a agent) bool {
	from, ok := s.before(a)
	return ok && from != a.known && a.activity == model.ActivityNeedsYou && a.since.After(a.rec.Intent.At)
}

// before returns what a's run was last known doing, which rules judge moves
// from; unknown polls are skipped, so done, unknown, done never moved.
func (s *State) before(a agent) (doing, bool) {
	f, ok := s.fresh[a.rec.ID]
	if !ok || f.run != a.run || f.known == (doing{}) {
		return doing{}, false
	}
	return f.known, true
}

// endRun returns a once its run is gone. An end you made marks an active agent
// done, one you didn't leaves it needing you, and without hooks it just leaves;
// held agents, and ends a restart or move caused, stay put.
func (s *State) endRun(b *batch, a agent, snap node.Snapshot, now time.Time) (agent, error) {
	restarted, moved := s.restartEnds(a), s.moveEnds(a)
	exit := snap.Exits[a.run]
	if exit == "" && s.hooked(a.rec) && !s.heard[a.run].IsZero() {
		exit = model.ExitVanished
	}
	// The run of attn's tmux whose judging tells how its TUI closed.
	closing := ""
	how, judged := s.tuiEnds[a.rec.ID]
	delete(s.tuiEnds, a.rec.ID)
	// agy logs the same orderly shutdown for /exit and a hangup. Only
	// treat it as a quit when the run ended under a surviving attn server.
	// Native terminals, lost servers and crashes keep their recovery paths.
	if a.rec.Harness == model.HarnessAntigravity && exit == model.ExitClosed && a.runID != "" {
		if r, live := s.hosted[a.runID]; live && r.Server != "" && !r.Ending {
			closing = a.runID
		} else if judged && how == tuiQuit {
			exit = model.ExitOnPurpose
		}
	}
	if exit == model.ExitOnPurpose && s.goesOn(a.rec.Harness) {
		// Its TUI says it closed whether you quit it, attn's tmux ended or
		// attn ended it.
		closing, exit = s.closedHow(a, how, judged)
	}
	if _, stopping := s.stops(a); stopping && exit == model.ExitOnPurpose {
		// One that attn has quit says what it says as you quit it.
		exit = model.ExitClosed
	}
	if err := writeRunEnded(b, a, now, runPayload{Exit: exit, Restart: restarted, Move: moved}); err != nil {
		return agent{}, err
	}
	if err := s.endPanes(b, a, now); err != nil {
		return agent{}, err
	}
	if a.runID != "" {
		// The hosted runs say whether it ended or was lost with attn's tmux.
		signal(s.judge)
	}
	if !s.notePending(a.rec.ID, a.runID) {
		delete(s.notes, a.rec.ID)
	}
	a.run, a.pane, a.startedBy, a.started, a.pid, a.process = "", "", "", time.Time{}, 0, ""
	a.tty, a.terminal, a.terminalID, a.runID, a.attached, a.attachedIn, a.shownBy, a.tab = "", "", "", "", false, "", model.ShownBy{}, model.Tab{}
	a.pending, a.context, a.model, a.spent, a.spends, a.version = model.Pending{}, node.Context{}, "", model.Spent{}, false, ""
	a.activity, a.because, a.background, a.work, a.shellLeft, a.detail, a.since = model.ActivityEnded, "", false, model.WorkCounts{}, false, detailEnded, now
	a.changed, a.turn = time.Time{}, time.Time{}
	a.known = doing{activity: model.ActivityEnded}
	if restarted || moved || a.rec.Intent.Kind != model.IntentActive {
		return a, nil
	}
	if closing != "" {
		// Judging its run tells which (quitOnPurpose), as does its pane
		// showing another session (leftInPane); until then it closed.
		s.quit[closing], exit = a.rec.ID, model.ExitClosed
	}
	switch exit {
	case model.ExitOnPurpose:
		rec, err := youEnded(b, a.rec, now)
		if err != nil {
			return agent{}, err
		}
		a.rec = rec
	case model.ExitClosed, model.ExitVanished:
		a.rec.Exit = exit
		b.save(a.rec)
	}
	return a, nil
}

// youEnded writes to b that you ended rec's session, which marks it done.
func youEnded(b *batch, rec store.Agent, now time.Time) (store.Agent, error) {
	return setIntent(b, rec, store.Intent{Kind: model.IntentDone, At: now}, now, store.SourceHook, "you ended its session")
}

// leftInPane settles each closing that judging waits on (State.quit) whose
// pane a run in next shows: the TUI lives on, so it let that session go
// because you left it, as /new does, and its agent, still active with no
// run, is done as when you end a session; unless that run is the same
// session's, shown again. Callers hold mu.
func (s *State) leftInPane(b *batch, next map[string]agent, now time.Time) error {
	for _, shown := range next {
		id, ok := s.quit[shown.runID]
		if shown.runID == "" || !ok {
			continue
		}
		delete(s.quit, shown.runID)
		left, ok := next[id]
		if id == shown.rec.ID || !ok || left.run != "" || left.rec.Intent.Kind != model.IntentActive {
			continue
		}
		rec, err := youEnded(b, left.rec, now)
		if err != nil {
			return err
		}
		left.rec = rec
		next[id] = left
	}
	for run, id := range s.quit {
		left, ok := next[id]
		if !ok || left.run != "" || left.rec.Intent.Kind != model.IntentActive {
			delete(s.quit, run)
		}
	}
	return nil
}

// writeRunEnded writes that a's run ended, and how, as p says: as its hooks
// told, or as an attn restart ended it.
func writeRunEnded(b *batch, a agent, now time.Time, p runPayload) error {
	b.ended = append(b.ended, endedRun{key: a.run, at: now})
	p.Run = a.run
	if err := b.event(a.rec, now, store.SourcePoll, store.EventRunEnded, p); err != nil {
		return fmt.Errorf("end run %s: %w", a.run, err)
	}
	return nil
}

// endPanes writes that a's other open runs ended with its own: the session
// whose pane showed its job, or one that closed while the daemon was down. Only
// a pane is ever left open beside an agent's run. Callers hold mu.
func (s *State) endPanes(b *batch, a agent, now time.Time) error {
	ctx, cancel := storeCtx()
	defer cancel()
	keys, err := s.store.OpenRuns(ctx, a.rec.ID)
	if err != nil {
		return fmt.Errorf("end the runs of %s: %w", a.rec.ID, err)
	}
	for _, key := range keys {
		if key == a.run {
			continue
		}
		if err := endPane(b, a.rec, key, now); err != nil {
			return err
		}
	}
	return nil
}

// endPane writes that pane, a session that parked rec's conversation in a job,
// no longer shows it: the session's process ended, or the job did. The agent
// goes on in its job, or ended with it.
func endPane(b *batch, rec store.Agent, pane string, now time.Time) error {
	b.ended = append(b.ended, endedRun{key: pane, at: now})
	if err := b.event(rec, now, store.SourcePoll, store.EventRunEnded, runPayload{Run: pane, Pane: true}); err != nil {
		return fmt.Errorf("end pane %s: %w", pane, err)
	}
	return nil
}

// keepCard gives a the card of dup, the agent merging into it, as the merge
// moves it, when nothing was ever written on a's: what you wrote of the agent
// you saw is what you meant.
func (s *State) keepCard(a *agent, dup string) error {
	if a.rec.Card.Version != 0 {
		return nil
	}
	d, ok := s.agents[dup]
	rec := d.rec
	if !ok {
		ctx, cancel := storeCtx()
		defer cancel()
		var err error
		if rec, err = s.store.Agent(ctx, dup); err != nil {
			return fmt.Errorf("merge agent %s: %w", dup, err)
		}
	}
	a.rec.Card = rec.Card
	return nil
}

// title returns what a card calls r's agent: Claude's AI title, then the
// session name, then the folder.
func (s *State) title(r node.Run) (string, model.TitleSource) {
	switch {
	case r.Conversation.Title != "":
		return r.Conversation.Title, model.TitleFromAITitle
	case r.Name != "":
		return r.Name, model.TitleFromName
	}
	return folderOf(r.Cwd, s.opts.HomeDir), model.TitleFromFolder
}

// since returns when the agent entered its current activity: the node's
// ChangedAt for a sighting or change when plausible, else now. again says it
// left that activity since prev, and came back to it.
func since(prev agent, seen, again bool, r node.Run, now time.Time) time.Time {
	hint := stamp(r.ChangedAt)
	usable := !hint.IsZero() && !hint.After(now)
	switch {
	case !seen:
		if usable {
			return hint
		}
		return now
	case again, prev.doing() != doingOf(r):
		if usable && hint.After(prev.since) {
			return hint
		}
		return now
	}
	return prev.since
}

// bornAt returns when a new agent began: when the process attn first sees it in
// started, perhaps days before attn saw it, or now when the node can't say.
func bornAt(r node.Run, now time.Time) time.Time {
	return startTime(r.StartedAt, now)
}

// startTime returns started, when a process began, as the state keeps times, or
// now when it is unknown or not before now.
func startTime(started, now time.Time) time.Time {
	if started := stamp(started); !started.IsZero() && started.Before(now) {
		return started
	}
	return now
}

// begun reports whether r shows its conversation has begun: a turn, a tool's
// permission request, or transcript-only data. Waiting on you isn't enough,
// since Claude shows some dialogs before any message.
func begun(r node.Run) bool {
	return r.Activity == model.ActivityRunning || r.Pending.Tool != "" ||
		r.Conversation.Title != "" || r.Conversation.Model != ""
}

func held(i model.Intent) bool {
	return i == model.IntentWaiting || i == model.IntentPaused
}

// kept reports whether an agent stays followed once its run has ended: you hold
// it, it is due, it ended without you ending it, or resuming it failed.
func kept(rec store.Agent) bool {
	return held(rec.Intent.Kind) || rec.Due || rec.Exit != "" || rec.ResumeFailed != ""
}

func archived(rec store.Agent) bool {
	return rec.Intent.Kind == model.IntentDone || rec.Intent.Kind == model.IntentDropped
}

// follows reports whether the state follows a: its run lives, it is kept
// (kept), or attn is resuming, restarting or moving it and you haven't archived
// it, so it is on the board as it comes back. Callers hold mu.
func (s *State) follows(a agent) bool {
	return a.run != "" || kept(a.rec) || (s.comesBack(a.rec.ID) && !archived(a.rec))
}

// comesBack reports whether attn brings agent id back as its process ends, or
// has ended: it is resuming, restarting or moving it. Callers hold mu.
func (s *State) comesBack(id string) bool {
	return s.resumingNow(id) || s.restartingNow(id) || s.movingNow(id)
}

// parkedOn returns the key of the session whose pane shows r, a job it parked
// (node.Run's Parked), or "" for any other run, such as one a TUI shows among
// its tabs without parking it.
func parkedOn(r node.Run) string {
	if !r.Parked() {
		return ""
	}
	return r.Pane.Key
}
