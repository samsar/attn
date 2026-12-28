package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/textutil"
)

// The chief of staff's desk. GET /v1/chief says where it is, what memory
// holds and, while it runs, its lifecycle. POST /v1/chief starts it, one at a time, or answers
// with the one running: it resumes the last conversation or, asked for a new
// one (or with none to resume), begins another, as a run of attn's tmux in
// its home, through the node's Start with its harness's recipe. A new desk
// asked for while one runs begins once that one ends its turn (desk.go).
// Recovery (recover.go) and reloads (restarts.go) resume it with the same
// recipe.

// causeCantResume is the log's cause for a desk that didn't start because
// its last conversation couldn't be resumed, beside the causes a resume
// fails for (recover.go).
const causeCantResume = "cant_resume"

func (s *Server) chiefView(w http.ResponseWriter, r *http.Request) {
	if s.opts.Chief == nil {
		writeProblem(w, r, http.StatusNotFound, problemNotFound, "this daemon hosts no chief of staff")
		return
	}
	c, err := s.chiefNow(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.writeJSON(w, r, c)
}

// chiefNow is the desk as GET /v1/chief serves it.
func (s *Server) chiefNow(ctx context.Context) (model.Chief, error) {
	d := s.opts.Chief
	desk, err := s.opts.State.Chief()
	if err != nil {
		return model.Chief{}, fmt.Errorf("read the chief's desk: %w", err)
	}
	running := ""
	if desk.Run != nil && desk.Desk != nil {
		running = desk.Desk.ID
	}
	desks, desksErr := s.desks(ctx)
	var lines map[string]int
	if desksErr == nil && len(desks) > 0 {
		lines = s.handoffLines(ctx)
	} else {
		lines = map[string]int{}
	}
	sessions := map[string]string{}
	sessionOf := func(agent string) string {
		if sid, ok := sessions[agent]; ok {
			return sid
		}
		sid := s.opts.State.SessionID(agent)
		sessions[agent] = sid
		return sid
	}
	c := model.Chief{
		Seq: s.opts.State.Seq(), Off: d.Off(), Harness: d.Harness(), Home: d.Home(), Config: d.Config(), CantStart: d.CantStart(),
		Running: desk.Run != nil, Run: desk.Run, Desk: desk.Desk, Paused: s.errands.Paused(), Lifecycle: s.deskLifecycle(desk),
		Memory: s.memoryNow(ctx), Desks: s.pastDesksFrom(ctx, running, desks, desksErr, lines, sessionOf),
	}
	proposals := s.opts.State.ProposalsNow(s.opts.Now())
	c.Proposals = &proposals
	if c.Lifecycle != nil {
		c.Lifecycle.Shift = s.shiftFrom(desk, desks, desksErr, lines, sessionOf)
	}
	return c, nil
}

// deskLifecycle is the running desk's lifecycle: the state's, plus when attn
// last started it and with which build (from started.json, if it names this
// run), whether that build is the daemon's, and whether its tools are the
// daemon's: that build's, or its attn mcp a relay the daemon serves, and no
// attn mcp of the chief's heard serving its own since.
func (s *Server) deskLifecycle(desk state.ChiefDesk) *model.ChiefLifecycle {
	l := s.opts.State.DeskLifecycle(s.opts.Now())
	if l == nil || desk.Run == nil {
		return l
	}
	if started, err := s.opts.Chief.LastStarted(); err == nil && started.Run == desk.Run.ID {
		l.StartedAt, l.Build, l.BuildCurrent = started.At, started.Build.Version, started.Build.Same(s.opts.Chief.Build())
		l.ToolsCurrent = (l.BuildCurrent || servesRelay(started.Relay)) && !s.heardOwnTools(started)
	}
	return l
}

// looked takes r in as a look of yours, unless the chief sent it: asking
// for the desk and starting an agent are looks, as your acts are.
func (s *Server) looked(r *http.Request) {
	if actorOf(r) != chiefActor {
		s.opts.State.Look(s.opts.Now())
	}
}

// startChief is POST /v1/chief, under a required Idempotency-Key as POST
// /v1/runs: 200 with the desk running, or 201 started, once its harness
// lists it or after startWait. A new desk asked again under its key gets the
// desk it began. A new desk asked for while one runs is 202 with the running
// desk (the new one waits for its turn to end), or 201 with the new one if
// the old was at its safe point (askNewDesk). Asking for the running desk
// counts as you asking, so its next reload waits out no pause; every ask is
// a look of yours, so a first look after you were away finds a shift change
// due (shiftAtOnce).
//
// Refusals: 409 cant-start-chief saying why (chief: off, a harness that
// can't keep its rules, or one installed too old); 409 cant-resume when its
// last conversation can't be resumed; 422 idempotency-key-reused; 503 when
// attn can't start runs here; 422 when its harness exited as it started.
func (s *Server) startChief(w http.ResponseWriter, r *http.Request) {
	if s.opts.Chief == nil {
		writeProblem(w, r, http.StatusNotFound, problemNotFound, "this daemon hosts no chief of staff")
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if !idempotencyKey.MatchString(key) {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest,
			"an Idempotency-Key header of 1 to 128 letters, digits and ._:- is required")
		return
	}
	var req model.ChiefRequest
	body, err := readBody(w, r, maxRunBody)
	if err == nil && len(body) > 0 {
		err = decodeBody(r, body, &req)
	}
	if err == nil {
		err = checkEnv(req.Env)
	}
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	s.looked(r)
	// One desk at a time: a start waits for the one before, then finds its desk
	// running.
	s.chiefMu.Lock()
	defer s.chiefMu.Unlock()
	desk, err := s.opts.State.Chief()
	switch {
	case err != nil:
		s.serverError(w, r, fmt.Errorf("read the chief's desk: %w", err))
		return
	case desk.Run != nil && (req.New || req.Desk != "") && desk.Run.ID != state.RunID(key):
		if desk.Desk != nil && req.Desk == desk.Desk.ID {
			s.opts.State.AskDesk(s.opts.Now())
			s.answerChief(w, r, http.StatusOK)
			return
		}
		if s.askNewDesk(r.Context(), w, r, key, req.Env, req.Desk) {
			return
		}
	case desk.Run != nil:
		s.opts.State.AskDesk(s.opts.Now())
		if s.shiftAtOnce(r.Context(), w, r) {
			return
		}
		s.answerChief(w, r, http.StatusOK)
		return
	}
	if err := s.opts.Chief.Check(); err != nil {
		s.chiefRefused(w, r, err)
		return
	}
	// The start continues, bounded, when its client leaves, so a retry finds the
	// desk it began. A resume whose context is canceled is left starting for the
	// next daemon (cutShort), so only the daemon stopping cancels it. A resume
	// reads your login shell first.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), resumeWait)
	defer cancel()
	stopWatching := context.AfterFunc(s.stopping, cancel)
	defer stopWatching()
	resume := ""
	switch {
	case req.Desk != "":
		resume = req.Desk
	case !req.New && desk.Desk != nil && desk.Desk.SessionID != "":
		resume = desk.Desk.ID
	}
	if resume == "" {
		why := model.BeganAsked
		if desk.Desk == nil {
			why = model.BeganFirst
		}
		spec, err := s.startNewDesk(ctx, key, req.Env, why, "")
		if err != nil {
			s.chiefStartFailed(w, r, err, spec)
			return
		}
		s.answerChief(w, r, http.StatusCreated)
		return
	}
	env := req.Env
	if len(env) == 0 {
		if env, err = s.loginEnv(ctx); err != nil {
			s.chiefNotStarted(causeLoginShell)
			writeProblem(w, r, http.StatusServiceUnavailable, problemCantStart,
				"attn couldn't read your login shell's environment to start the chief in: "+firstLine(err.Error()))
			return
		}
	}
	s.resumeChief(ctx, w, r, resume, key, env, req.Desk != "")
}

// resumeChief resumes the desk's last conversation, or with earlier an
// earlier desk's (agent id's), in env, as resume brings back any hosted
// agent (startResume) but with the desk's own recipe (startResumeRun), and
// answers.
func (s *Server) resumeChief(ctx context.Context, w http.ResponseWriter, r *http.Request, id, key string, env []string, earlier bool) {
	res, ok, err := s.opts.State.BeginChiefResume(id, key, s.opts.Now())
	s.hub.publish(s.opts.State.Seq())
	switch {
	case errors.Is(err, state.ErrCantResume), errors.Is(err, state.ErrEnded):
		s.chiefNotStarted(causeCantResume)
		writeProblem(w, r, http.StatusConflict, problemCantResume, err.Error()+"; attn chief --new begins another")
		return
	case errors.Is(err, state.ErrKeyReused):
		writeProblem(w, r, http.StatusUnprocessableEntity, problemKeyReused, err.Error())
		return
	case err != nil:
		s.serverError(w, r, err)
		return
	case !ok || !res.New:
		// Its process lives, or a resume under key was already taken.
		s.lookAtUnexited(ctx)
		if why := s.opts.State.NotExited(id); !ok && why != "" {
			s.chiefNotStarted(causeCantResume)
			// The command that ends it goes last, to be copied by itself.
			writeProblem(w, r, http.StatusConflict, problemCantResume, "attn chief --new begins another; this one can't be resumed: "+why)
			return
		}
		s.answerChief(w, r, http.StatusOK)
		return
	}
	op, err := s.startResume(ctx, res, env, nil)
	switch {
	case errors.Is(err, node.ErrCantStart):
		s.chiefNotStarted(causeCantStart)
		writeProblem(w, r, http.StatusServiceUnavailable, problemCantStart, err.Error())
		return
	case op.State == model.OperationFailed || op.State == model.OperationSkipped:
		// The state's log says why, as for any failed resume; a desk whose Claude
		// exited gives the command that shows why (resumeFailure) before --new.
		writeProblem(w, r, http.StatusConflict, problemCantResume, "attn couldn't resume the chief's last conversation: "+op.Detail+"; attn chief --new begins another")
		return
	}
	if earlier {
		s.resumedEarlier(ctx, id)
	}
	attrs := []any{"run", res.Op.Run, "resumed", true, "harness", s.opts.Chief.Harness()}
	if op.State == model.OperationStarted {
		s.log.Info("started the chief's desk", attrs...)
	} else {
		// Claude hadn't listed the run by startWait, which the poll settles, or the
		// daemon began to stop and left it for the next.
		s.log.Info("the chief's desk is starting", append(attrs, "state", op.State)...)
	}
	s.answerChief(w, r, http.StatusCreated)
}

// resumedEarlier records that agent's earlier desk begins again now, as you
// asked: its shift is judged from now.
func (s *Server) resumedEarlier(ctx context.Context, agent string) {
	if s.opts.Memory == nil {
		return
	}
	if err := s.opts.Memory.ResumeChiefDesk(ctx, agent, s.opts.Now()); err != nil {
		s.log.Warn("attn couldn't record that an earlier desk resumed", "err", err)
	}
}

// startNewDesk starts a desk in a new conversation, begun for why, in env
// (your login shell's when empty), recording the run and its conversation
// first under the run id key makes. Its prompt's memory is the view of your
// notes as it begins, with handoff, the line on how the desk before it
// handed off where that didn't go. It returns the run, or the one it asked
// for, and why it didn't start.
func (s *Server) startNewDesk(ctx context.Context, key string, env []string, why model.BeganWhy, handoff string) (node.RunSpec, error) {
	if len(env) == 0 {
		var err error
		if env, err = s.loginEnv(ctx); err != nil {
			return node.RunSpec{}, &loginShellError{err: err}
		}
	}
	desk := store.ChiefDesk{BeganWhy: why}
	mem := ""
	if s.memory != nil {
		desk.WakeThrough = s.youNotes(ctx)
		mem = s.memory.DeskPrompt(ctx, desk.WakeThrough, handoff)
	}
	spec, err := s.opts.Chief.Prepare(env, state.RunID(key), mem)
	if err != nil {
		return node.RunSpec{}, err
	}
	spec.Note = chief.ShiftNote(why)
	starting, cancel := context.WithTimeout(ctx, startWait)
	defer cancel()
	started, err := s.startChiefRun(starting, spec, &desk)
	if err != nil {
		return spec, err
	}
	attrs := []any{"run", spec.ID, "resumed", false, "harness", spec.Harness}
	if started.Key != "" {
		s.log.Info("started the chief's desk", attrs...)
	} else {
		// Claude hadn't listed it by startWait, so Start returns only the run.
		s.log.Info("the chief's desk is starting", attrs...)
	}
	return spec, nil
}

// loginShellError is a failure to read your login shell's environment, which
// a desk starts in when the request sent none.
type loginShellError struct{ err error }

func (e *loginShellError) Error() string {
	return "attn couldn't read your login shell's environment to start the chief in: " + firstLine(e.err.Error())
}

func (e *loginShellError) Unwrap() error { return e.err }

// chiefStartFailed answers why a new desk, spec, didn't start: 409 for an
// attn refusal, 503 when it can't start runs here or your login shell
// couldn't be read, 422 when its Claude exited as it started, with the
// command that shows why.
func (s *Server) chiefStartFailed(w http.ResponseWriter, r *http.Request, err error, spec node.RunSpec) {
	_, refused := errors.AsType[*chief.Refusal](err)
	_, noShell := errors.AsType[*loginShellError](err)
	switch {
	case refused, errors.Is(err, node.ErrCantStart):
		s.chiefRefused(w, r, err)
	case noShell:
		s.chiefNotStarted(causeLoginShell)
		writeProblem(w, r, http.StatusServiceUnavailable, problemCantStart, err.Error())
	case errors.Is(err, node.ErrExited):
		s.chiefNotStarted(state.CauseExited, "run", spec.ID)
		writeProblem(w, r, http.StatusUnprocessableEntity, problemExited,
			"the chief's Claude exited as it started; to see why, run it in a terminal: "+deskCommand(spec))
	default:
		s.serverError(w, r, fmt.Errorf("start the chief's run %s: %w", spec.ID, err))
	}
}

// deskCommand is the command to start spec, a desk run, by hand in a
// terminal to see why its Claude exited: in its home, Claude's resume or
// fresh-start arguments as Claude's adapter puts them first, then the
// recipe's, which a resume keeps. It never includes the environment. A bare
// claude there would be an ordinary agent with all of your configuration.
func deskCommand(spec node.RunSpec) string {
	args := make([]string, 0, 2+len(spec.Args))
	switch {
	case spec.Resume != "":
		args = append(args, "--resume", spec.Resume)
	case spec.Begin != "":
		args = append(args, "--session-id", spec.Begin)
	}
	return model.RunRequest{Dir: spec.Dir, Args: append(args, spec.Args...)}.Command()
}

// startChiefRun records the desk's run and the conversation it begins,
// then starts it, as startHosted does for any other.
func (s *Server) startChiefRun(ctx context.Context, run node.RunSpec, desk *store.ChiefDesk) (node.Started, error) {
	starts := s.startLock(model.HostLocal)
	starts.RLock()
	defer starts.RUnlock()
	defer signal(s.judgeSoon)
	if err := s.opts.State.BeginChief(run, desk, s.opts.Now()); err != nil {
		return node.Started{}, err
	}
	started, err := s.opts.Node.Start(ctx, run)
	s.opts.State.StartedOn(run.ID, started.Server, s.opts.Now())
	return started, err
}

// chiefSpec is spec, a resume of the desk's conversation, with the desk's
// current recipe in place of what it last started with: its home and
// configuration rewritten, mem its prompt's memory, its arguments and
// environment (from env) the harness's now. A conversation keeps its
// harness, so one from a harness other than the desk's current one is
// refused (a *chief.Refusal) with nothing written.
func (s *Server) chiefSpec(spec node.RunSpec, env []string, mem string) (node.RunSpec, error) {
	if on := s.opts.Chief.Harness(); spec.Harness != "" && spec.Harness != on {
		return node.RunSpec{}, &chief.Refusal{Reason: fmt.Sprintf("its conversation is %s's, and the chief runs on %s now", spec.Harness, on)}
	}
	desk, err := s.opts.Chief.Prepare(env, spec.ID, mem)
	if err != nil {
		return node.RunSpec{}, err
	}
	spec.Harness, spec.Dir, spec.Args, spec.Env = desk.Harness, desk.Dir, desk.Args, desk.Env
	return spec, nil
}

// isChief reports whether dir, a hosted run's folder, is the chief's home,
// where a run is the desk.
func (s *Server) isChief(dir string) bool {
	return s.opts.Chief != nil && s.opts.State.IsChiefHome(dir)
}

// answerChief answers the desk as it is now, with status, after taking in
// the node's last observation.
func (s *Server) answerChief(w http.ResponseWriter, r *http.Request, status int) {
	s.Sync()
	c, err := s.chiefNow(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.writeJSONStatus(w, r, status, c)
}

// chiefRefused answers why attn won't start the desk: 409 for an attn
// refusal, 503 when it can't start runs here.
func (s *Server) chiefRefused(w http.ResponseWriter, r *http.Request, err error) {
	if refusal, ok := errors.AsType[*chief.Refusal](err); ok {
		s.chiefNotStarted(causeChiefRefused, "why", refusal.Reason)
		writeProblem(w, r, http.StatusConflict, problemCantStartChief, refusal.Reason)
		return
	}
	if errors.Is(err, node.ErrCantStart) {
		s.chiefNotStarted(causeCantStart)
		writeProblem(w, r, http.StatusServiceUnavailable, problemCantStart, err.Error())
		return
	}
	s.serverError(w, r, err)
}

// chiefNotStarted logs that the desk didn't start, with cause and attrs:
// attn's own words for a refusal, never a path or an agent's text. The desk
// is on no board, so the log is the only trail its starts leave.
func (s *Server) chiefNotStarted(cause string, attrs ...any) {
	clean := make([]any, 0, 2+len(attrs))
	clean = append(clean, "cause", textutil.LogValue(cause))
	for i := range attrs {
		if i%2 == 1 {
			switch v := attrs[i].(type) {
			case string:
				clean = append(clean, textutil.LogValue(v))
				continue
			case error:
				clean = append(clean, textutil.LogError(v))
				continue
			}
		}
		clean = append(clean, attrs[i])
	}
	s.log.Warn("the chief's desk didn't start", clean...)
}
