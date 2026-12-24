package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
)

// The desk keeps itself current. RunDesk looks at the chief's desk at start
// and after every poll while one runs, comparing the relay version its attn
// mcp speaks (started.json) with those the daemon serves, and the recipe
// attn would write now with the one it started with. Its attn mcp relaying
// the daemon's tools, a new build's tools reach it with no reload; only a
// desk an older attn started, whose attn mcp serves its own, reloads for
// the build. A recipe change counts once it holds for two polls, so a
// prompt.local.md caught mid-save never reloads twice. The state adds
// Claude's version and asks for the reload (state.ReloadDesk), whose steps
// are a restart's (restarts.go).
//
// While a reload waits for a terminal showing the desk, RunDesk reads when
// that terminal last had a key (as the reload does again just before it ends
// Claude) and puts that on the desk's status line. A new desk asked for while
// one runs begins at the old one's safe point: started first, then the old
// one ended as done ends a hosted agent, so attn's tmux never empties
// between them.

// deskWait bounds RunDesk's queries to attn's tmux, which answers in
// milliseconds.
const deskWait = time.Second

// deskKeeper is what RunDesk keeps between looks: the last recipe
// fingerprint seen (a change counts once it holds for two looks), the run it
// already warned has no start on record, and the last note on the desk's
// status line, with its run. newKey and newEnv are the key and environment
// of a new desk asked for while one runs, under chiefMu.
type deskKeeper struct {
	seen    chief.Fingerprint
	warned  string
	noteRun string
	note    string
	newKey  string
	newEnv  []string
}

// RunDesk keeps the chief's desk current until ctx ends: once at start, and
// after every poll (Follow).
func (s *Server) RunDesk(ctx context.Context) {
	if s.opts.Chief == nil {
		return
	}
	defer s.background.Wait()
	s.firstDesks(ctx)
	for {
		s.keepDesk(ctx)
		select {
		case <-ctx.Done():
			return
		case <-s.deskSoon:
		}
	}
}

// firstDesks records a row for each desk conversation begun before attn kept
// memory, so each has its view's size and handoff.
func (s *Server) firstDesks(ctx context.Context) {
	desks, err := s.desks(ctx)
	if err != nil || s.opts.Memory == nil {
		return
	}
	known := map[string]bool{}
	for _, d := range desks {
		known[d.Agent] = true
	}
	if err := s.opts.State.FirstDesks(known, s.opts.Now()); err != nil {
		s.log.Warn("attn couldn't record the desks from before memory", "err", err)
	}
}

// keepDesk looks at the desk once: judges its shift change, begins a new
// desk if due, asks a reload for what changed, releases the attn mcp lists
// held where the chief's changed, reads the last key of a terminal showing
// it while a reload or a shift change waits on that, and updates its status
// line.
func (s *Server) keepDesk(ctx context.Context) {
	s.judgeShift(ctx)
	s.takeNewDesk(ctx)
	s.opts.State.ReloadDesk(s.deskCauses(), s.opts.Build.Version, s.opts.Now())
	s.lookAtTools()
	s.readDeskKey(ctx)
	s.tellDeskNote(ctx)
	s.hub.publish(s.opts.State.Seq())
}

// readDeskKey reads when a terminal showing the desk last had a key, while a
// reload waits on that (state.DeskKeys), and tells the state. It runs at
// each look and again just before the reload ends Claude, which happens only
// on a key read then.
func (s *Server) readDeskKey(ctx context.Context) {
	run, ok := s.opts.State.DeskKeys()
	if !ok || s.opts.Terminals == nil {
		return
	}
	asking, cancel := context.WithTimeout(ctx, deskWait)
	at, err := s.opts.Terminals.LastKey(asking, run)
	cancel()
	if err != nil {
		// Treated as no key: the reload waits for the terminal to leave.
		s.log.Debug("can't tell when a terminal showing the chief's desk last had a key", "err", err)
	}
	s.opts.State.DeskKeyAt(at, s.opts.Now())
}

// deskCauses is what changed under the running desk: attn's build, when its
// attn mcp serves its own tools (ownTools) or its start isn't on record
// (logged once per run at WARN); and its prompt or the rest of its recipe,
// once the recipe attn would write now has differed for two looks. None
// while no desk runs.
func (s *Server) deskCauses() []model.ReloadCause {
	desk, err := s.opts.State.Chief()
	if err != nil || desk.Run == nil || desk.Desk == nil || desk.Desk.RunID != desk.Run.ID {
		s.keeper.seen = chief.Fingerprint{}
		return nil
	}
	started, err := s.opts.Chief.LastStarted()
	if err != nil || started.Run != desk.Run.ID {
		if s.keeper.warned != desk.Run.ID {
			s.keeper.warned = desk.Run.ID
			s.log.Warn("the chief's desk's start isn't on record, so attn can't tell which build started it: it reloads it once it can")
		}
		return []model.ReloadCause{model.ReloadBuild}
	}
	var causes []model.ReloadCause
	if s.ownTools(started) {
		causes = append(causes, model.ReloadBuild)
	}
	if s.forgets.held(desk.Run.ID) {
		causes = append(causes, model.ReloadMemory)
	}
	now, err := s.opts.Chief.Fingerprint()
	if err != nil {
		s.keeper.seen = chief.Fingerprint{}
		return causes
	}
	held := now == s.keeper.seen
	s.keeper.seen = now
	switch {
	case !held:
	case now.Prompt != started.Prompt:
		causes = append(causes, model.ReloadPrompt)
	case now.Recipe != started.Recipe:
		causes = append(causes, model.ReloadRecipe)
	}
	return causes
}

// deskBehind reports whether the desk's tools may not be the daemon's: its
// attn mcp serves its own (ownTools), or its start isn't on record.
func (s *Server) deskBehind() bool {
	if s.opts.Chief == nil {
		return false
	}
	desk, err := s.opts.State.Chief()
	if err != nil || desk.Run == nil {
		return false
	}
	started, err := s.opts.Chief.LastStarted()
	return err != nil || started.Run != desk.Run.ID || s.ownTools(started)
}

// ownTools reports whether the attn mcp of the desk started thus serves its
// own tools, not the daemon's: started.json names a relay version the
// daemon doesn't serve (an attn before the relay started it), or an attn mcp
// acting for the chief was heard since on another build without relaying
// (one that got no list as it started, serving its own). A same build's is
// never heard: its own tools are the daemon's, until another build's
// daemon hears its next call.
func (s *Server) ownTools(started chief.Started) bool {
	return !servesRelay(started.Relay) || s.heardOwnTools(started)
}

// heardOwnTools reports whether an attn mcp acting for the chief was heard
// on another build than the daemon's, not relaying, since the desk started
// thus.
func (s *Server) heardOwnTools(started chief.Started) bool {
	return s.builds.heardSince(mcpClient, chiefActor, started.At, s.opts.Now())
}

// tellDeskNote has the desk's status line say, wherever it shows, that a
// reload waits for you to leave, and clears it once none does. It tells only
// on a change, and again after a failure.
func (s *Server) tellDeskNote(ctx context.Context) {
	if s.opts.Terminals == nil {
		return
	}
	desk, err := s.opts.State.Chief()
	if err != nil || desk.Run == nil {
		s.keeper.noteRun, s.keeper.note = "", ""
		return
	}
	note := ""
	if l := s.opts.State.DeskLifecycle(s.opts.Now()); l != nil && l.Reload.Waiting != nil && l.Reload.Waiting.Waits == state.WaitsLeave {
		note = reloadAhead(*l.Reload.Waiting)
	}
	if desk.Run.ID == s.keeper.noteRun && note == s.keeper.note {
		return
	}
	telling, cancel := context.WithTimeout(ctx, deskWait)
	defer cancel()
	if err := s.opts.Terminals.Note(telling, desk.Run.ID, note); err != nil {
		s.log.Debug("can't say on the chief's desk's status line that a reload waits", "err", err)
		return
	}
	s.keeper.noteRun, s.keeper.note = desk.Run.ID, note
}

// takeNewDesk begins the new desk asked for while one ran, once it is due
// (state.NewDeskDue), one start at a time with attn chief's. While memory's
// errands run it hands off first, off this goroutine, one change at a time.
func (s *Server) takeNewDesk(ctx context.Context) {
	change, ok := s.opts.State.NewDeskDue(s.opts.Now())
	if !ok {
		return
	}
	if s.memoryOn() {
		if !s.changing.TryLock() {
			return
		}
		s.background.Go(func() {
			defer s.changing.Unlock()
			s.changeDesk(ctx, change)
			s.hub.publish(s.opts.State.Seq())
		})
		return
	}
	s.chiefMu.Lock()
	defer s.chiefMu.Unlock()
	if change, ok = s.opts.State.NewDeskDue(s.opts.Now()); !ok {
		return
	}
	if _, err := s.replaceDesk(ctx, change, model.HandoffOff, ""); err != nil {
		s.log.Warn("the new chief's desk didn't start; the one running runs on", "err", firstLine(err.Error()))
	}
}

// askNewDesk takes a new desk asked for under key while one runs, in env
// (your login shell's when empty), resuming the earlier desk of agent
// resume where it names one, and answers: 201 with the new desk if the
// running one was at its safe point with nothing left to hand off; 202 with
// the running desk, the new one waiting for its turn to end or its
// handoff; or why the new one didn't start, the old one still running. It
// returns false, answering nothing, when no desk runs any more, so the
// caller starts one as usual. Callers hold chiefMu.
func (s *Server) askNewDesk(ctx context.Context, w http.ResponseWriter, r *http.Request, key string, env []string, resume string) bool {
	if _, running := s.opts.State.AskNewDesk(key, resume, s.opts.Now()); !running {
		return false
	}
	s.keeper.newKey, s.keeper.newEnv = key, env
	s.hub.publish(s.opts.State.Seq())
	change, due := s.opts.State.NewDeskDue(s.opts.Now())
	if !due || !s.nothingLeft(ctx) {
		signal(s.deskSoon)
		s.answerChief(w, r, http.StatusAccepted)
		return true
	}
	spec, err := s.replaceDesk(ctx, change, s.handedAll(), "")
	if err != nil {
		s.chiefStartFailed(w, r, err, spec)
		return true
	}
	s.answerChief(w, r, http.StatusCreated)
	return true
}

// shiftAtOnce begins, at your look, the new desk a shift change due now
// asks for, where it can go at once (the desk at its safe point, nothing
// left to hand off), and answers 201 with it; else, where a handoff must
// run first, it marks the shift under way, so the client waits for the new
// desk within the handoff's time, and reports false. During the pause or
// past memory's share of the day the shift change waits, as its handoff
// would, and the old desk opens. Callers hold chiefMu.
func (s *Server) shiftAtOnce(ctx context.Context, w http.ResponseWriter, r *http.Request) bool {
	s.judgeShift(ctx)
	change, due := s.opts.State.NewDeskDue(s.opts.Now())
	switch {
	case !due || !change.Auto || s.errands.ShiftWaits() != "":
		return false
	case !s.nothingLeft(ctx):
		s.opts.State.ShiftHanding(change.Key, s.opts.Now())
		signal(s.deskSoon)
		return false
	}
	if _, err := s.replaceDesk(ctx, change, model.HandoffDone, ""); err != nil {
		s.log.Warn("the new chief's desk didn't start; the one running runs on", "err", firstLine(err.Error()))
		return false
	}
	s.answerChief(w, r, http.StatusCreated)
	return true
}

// nothingLeft reports whether a new desk may begin with no handoff to run:
// memory's errands off, or the desk's conversation handed off to its last
// record.
func (s *Server) nothingLeft(ctx context.Context) bool {
	return !s.memoryOn() || s.errands.NothingLeft(ctx)
}

// handedAll is how the desk's handoff stands when nothing is left to hand
// off: done, or off while memory's errands are.
func (s *Server) handedAll() model.Handoff {
	if s.memoryOn() {
		return model.HandoffDone
	}
	return model.HandoffOff
}

// replaceDesk begins the new desk change asks for, then ends change.Desk,
// the running one ("" for none), as done ends a hosted agent: Claude hung
// up, its conversation kept for attn chief to resume, its handoff recorded
// as h (why, where it didn't go). The new one starts first because a tmux
// server hosting nothing would exit under the new start. It returns the
// run it started or asked for, and why it didn't start, leaving the old one
// running.
func (s *Server) replaceDesk(ctx context.Context, change state.DeskChange, h model.Handoff, why string) (node.RunSpec, error) {
	starting, cancel := context.WithTimeout(context.WithoutCancel(ctx), resumeWait)
	defer cancel()
	stopWatching := context.AfterFunc(s.stopping, cancel)
	defer stopWatching()
	var env []string
	if s.keeper.newKey == change.Key {
		env = s.keeper.newEnv
	}
	var (
		spec node.RunSpec
		err  error
	)
	if change.Resume != "" {
		err = s.resumeEarlier(starting, change.Key, change.Resume, env)
	} else {
		spec, err = s.startNewDesk(starting, change.Key, env, change.Why, chief.HandoffWords(h, why))
	}
	if err != nil {
		s.opts.State.NewDeskEnded(change.Key, chiefStartWords(err), s.opts.Now())
		return spec, err
	}
	if change.Desk != "" {
		s.endDesk(ctx, change, h, why)
	}
	s.opts.State.NewDeskEnded(change.Key, "", s.opts.Now())
	s.keeper.newKey, s.keeper.newEnv = "", nil
	s.log.Info("began a new chief's desk in place of the one running", "why", change.Why, "handoff", h, "resumed", change.Resume != "")
	return spec, nil
}

// endDesk ends change.Desk, the desk a new one began in place of, as done
// ends a hosted agent, and records its handoff and its end. A shift change
// ends it as attn's own act, never yours.
func (s *Server) endDesk(ctx context.Context, change state.DeskChange, h model.Handoff, why string) {
	end := model.ActionRequest{Process: model.ProcessEnd}
	by := store.SourceYou
	if change.Auto {
		by = store.SourceAttn
	}
	if _, err := s.opts.State.ActAs(by, change.Desk, model.ActionDone, end, "new-desk:"+change.Key, s.opts.Now()); err != nil {
		s.log.Warn("couldn't end the chief's desk a new one began in place of", "err", firstLine(err.Error()))
	}
	signal(s.judgeSoon)
	if s.opts.Memory == nil {
		return
	}
	row, ok := s.deskRow(ctx, change.Desk)
	if ok {
		if err := s.opts.Memory.HandOff(ctx, row.Run, h, why); err != nil {
			s.log.Warn("attn couldn't record how the desk handed off", "err", err)
		}
	}
	if err := s.opts.Memory.EndChiefDesk(ctx, change.Desk, s.opts.Now()); err != nil {
		s.log.Warn("attn couldn't record that a desk ended", "err", err)
	}
}

// resumeEarlier resumes the earlier desk of agent under key, in env (your
// login shell's when empty), as attn chief resumes the last: a new desk a
// change to it begins.
func (s *Server) resumeEarlier(ctx context.Context, key, agent string, env []string) error {
	if len(env) == 0 {
		var err error
		if env, err = s.loginEnv(ctx); err != nil {
			return &loginShellError{err: err}
		}
	}
	res, ok, err := s.opts.State.BeginChiefResume(agent, key, s.opts.Now())
	switch {
	case err != nil:
		return err
	case !ok:
		// Its Claude runs on still: ending the desk running for it would leave
		// none. The chief's view says this until you ask again, by when a pid may
		// be another process's, so it says where to find how to end one that
		// doesn't exit.
		s.lookAtUnexited(ctx)
		if s.opts.State.NotExited(agent) != "" {
			return &chief.Refusal{Reason: "attn ended that desk's Claude, but it hasn't exited; attn agent show " + agent + " says how to end it"}
		}
		return &chief.Refusal{Reason: "that desk's Claude hasn't ended yet: ask again in a moment"}
	case !res.New:
		return nil
	}
	op, err := s.startResume(ctx, res, env, nil)
	switch {
	case err != nil:
		return err
	case op.State == model.OperationFailed || op.State == model.OperationSkipped:
		return &chief.Refusal{Reason: "attn couldn't resume that desk's conversation: " + op.Detail}
	}
	s.resumedEarlier(ctx, agent)
	return nil
}

// chiefStartWords is why the desk didn't start, for the chief's view: attn's
// own words for a refusal, else the first line of the error.
func chiefStartWords(err error) string {
	if refusal, ok := errors.AsType[*chief.Refusal](err); ok {
		return refusal.Reason
	}
	return firstLine(err.Error())
}

// reloadNote is the line attn exec-run writes on the desk's pane before its
// Claude starts again, e.g. "attn restarted the desk onto build v2 (attn's
// build changed); your conversation continues".
func reloadNote(d state.DeskStep) string {
	line := "attn restarted the desk"
	if onto := model.ReloadOnto(d.Causes, d.Build, d.Claude); onto != "" {
		line += " onto " + onto
	}
	if why := model.ReloadReasons(d.Causes); why != "" {
		line += " (" + why + ")"
	}
	return line + "; your conversation continues"
}

// reloadAhead is the desk's status line while a reload waits for you to
// leave, e.g. "attn restarts the desk onto build v2 once you leave it, or
// after 2 minutes without a key"; it names the causes when the reload is onto
// neither a build nor a Claude.
func reloadAhead(w model.ReloadWaiting) string {
	line := "attn restarts the desk"
	if onto := model.ReloadOnto(w.Causes, w.Build, w.Claude); onto != "" {
		line += " onto " + onto
	} else if why := model.ReloadReasons(w.Causes); why != "" {
		line += " (" + why + ")"
	}
	return line + " once you leave it, or after 2 minutes without a key"
}
