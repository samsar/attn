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
)

// The desk keeps itself current. RunDesk looks at the chief's desk at start
// and after every poll while one runs, comparing the build that started it
// (started.json) with the daemon's, and the recipe attn would write now with
// the one it started with. A recipe change counts once it holds for two
// polls, so a prompt.local.md caught mid-save never reloads twice. The state
// adds Claude's version and asks for the reload (state.ReloadDesk), whose
// steps are a restart's (restarts.go).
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
	for {
		s.keepDesk(ctx)
		select {
		case <-ctx.Done():
			return
		case <-s.deskSoon:
		}
	}
}

// keepDesk looks at the desk once: begins a new desk if due, asks a reload
// for what changed, reads the last key of a terminal showing it while a
// reload waits on that, and updates its status line.
func (s *Server) keepDesk(ctx context.Context) {
	s.takeNewDesk(ctx)
	s.opts.State.ReloadDesk(s.deskCauses(), s.opts.Build.Version, s.opts.Now())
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

// deskCauses is what changed under the running desk: attn's build, when the
// one that started it isn't the daemon's or isn't on record (logged once per
// run at WARN); and its prompt or the rest of its recipe, once the recipe attn
// would write now has differed for two looks. None while no desk runs.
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
	if !started.Build.Same(s.opts.Chief.Build()) {
		causes = append(causes, model.ReloadBuild)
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

// deskBehind reports whether the desk runs on a build other than the
// daemon's: the one that started it (started.json) differs or isn't on
// record.
func (s *Server) deskBehind() bool {
	if s.opts.Chief == nil {
		return false
	}
	desk, err := s.opts.State.Chief()
	if err != nil || desk.Run == nil {
		return false
	}
	started, err := s.opts.Chief.LastStarted()
	return err != nil || started.Run != desk.Run.ID || !started.Build.Same(s.opts.Chief.Build())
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
// (state.NewDeskDue), one start at a time with attn chief's.
func (s *Server) takeNewDesk(ctx context.Context) {
	s.chiefMu.Lock()
	defer s.chiefMu.Unlock()
	key, desk, ok := s.opts.State.NewDeskDue(s.opts.Now())
	if !ok {
		return
	}
	if _, err := s.replaceDesk(ctx, key, desk); err != nil {
		s.log.Warn("the new chief's desk didn't start; the one running runs on", "err", firstLine(err.Error()))
	}
}

// askNewDesk takes a new desk asked for under key while one runs, in env
// (your login shell's when empty), and answers: 201 with the new desk if the
// running one was at its safe point; 202 with the running desk, the new one
// waiting for its turn to end; or why the new one didn't start, the old one
// still running. It returns false, answering nothing, when no desk runs any
// more, so the caller starts one as usual. Callers hold chiefMu.
func (s *Server) askNewDesk(ctx context.Context, w http.ResponseWriter, r *http.Request, key string, env []string) bool {
	if _, running := s.opts.State.AskNewDesk(key, s.opts.Now()); !running {
		return false
	}
	s.keeper.newKey, s.keeper.newEnv = key, env
	s.hub.publish(s.opts.State.Seq())
	_, desk, due := s.opts.State.NewDeskDue(s.opts.Now())
	if !due {
		s.answerChief(w, r, http.StatusAccepted)
		return true
	}
	spec, err := s.replaceDesk(ctx, key, desk)
	if err != nil {
		s.chiefStartFailed(w, r, err, spec)
		return true
	}
	s.answerChief(w, r, http.StatusCreated)
	return true
}

// replaceDesk begins the new desk asked for under key, then ends desk, the
// running one ("" for none), as done ends a hosted agent: Claude hung up,
// its conversation kept for attn chief to resume. The new one starts first
// because a tmux server hosting nothing would exit under the new start. It
// returns the run it started or asked for, and why it didn't start, leaving
// the old one running.
func (s *Server) replaceDesk(ctx context.Context, key, desk string) (node.RunSpec, error) {
	starting, cancel := context.WithTimeout(context.WithoutCancel(ctx), resumeWait)
	defer cancel()
	stopWatching := context.AfterFunc(s.stopping, cancel)
	defer stopWatching()
	var env []string
	if s.keeper.newKey == key {
		env = s.keeper.newEnv
	}
	spec, err := s.startNewDesk(starting, key, env)
	if err != nil {
		s.opts.State.NewDeskEnded(key, chiefStartWords(err), s.opts.Now())
		return spec, err
	}
	if desk != "" {
		end := model.ActionRequest{Process: model.ProcessEnd}
		if _, err := s.opts.State.Act(desk, model.ActionDone, end, "new-desk:"+key, s.opts.Now()); err != nil {
			s.log.Warn("couldn't end the chief's desk a new one began in place of", "err", firstLine(err.Error()))
		}
		signal(s.judgeSoon)
	}
	s.opts.State.NewDeskEnded(key, "", s.opts.Now())
	s.keeper.newKey, s.keeper.newEnv = "", nil
	s.log.Info("began a new chief's desk in place of the one running", "run", spec.ID)
	return spec, nil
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
