package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// Moves. GET /v1/agents/{id}/move says what moving a session you started into
// attn's tmux would leave behind: the names of the variables its Claude began
// with that your login shell's environment, which the resumed one gets,
// lacks or sets differently. POST takes a move, recorded as waiting for the
// agent's safe point, and answers with its operation at once, since the move
// may wait long; DELETE cancels it while it waits. RunMoves takes each move's
// step when due: once your login shell, the agent's folder and its
// transcript say it can be resumed here, it ends your Claude (node.End) and
// resumes the conversation in attn's tmux as recovery does, a few at a time. A
// move of a harness whose server runs a session for several clients ends nothing,
// and waits for nothing.

const (
	// maxMoveBody caps a move's request, which takes no body.
	maxMoveBody = 4 << 10
	// moveConcurrency is how many move steps run at once: each waits for your
	// Claude to exit and the new one to be listed, as a resume does.
	moveConcurrency = resumeConcurrency
	// previewWait bounds a move preview: your login shell, which gets 5s at
	// most, then a read of one process.
	previewWait = 8 * time.Second
	// lookWait bounds the look right before a move or a restart ends a session:
	// one takes a second or two, and a machine under load several.
	lookWait = 15 * time.Second
)

// movePreview answers what moving agent id into attn's tmux now would leave
// behind: 200 with the variable names, read from its Claude's process, or
// unknown when the node finds no environment to read, and the server that
// starting it there replaces; 409 cant-move saying
// why, for an agent attn can't move or whose process has ended.
func (s *Server) movePreview(w http.ResponseWriter, r *http.Request) {
	s.refresh(r)
	run, harness, err := s.opts.State.MoveSource(r.PathValue("id"))
	if err != nil {
		s.moveRefused(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), previewWait)
	defer cancel()
	env, err := s.loginEnv(ctx)
	if err != nil {
		writeProblem(w, r, http.StatusConflict, problemCantMove,
			"attn couldn't read your login shell's environment, which it would resume it in: "+firstLine(err.Error()))
		return
	}
	names, err := s.opts.Node.LeftBehind(ctx, run, env)
	switch {
	case errors.Is(err, node.ErrNoProcess):
		writeProblem(w, r, http.StatusConflict, problemCantMove, "its process has ended: resume brings it back, in attn's tmux")
		return
	case err != nil && !errors.Is(err, node.ErrNoEnv):
		s.serverError(w, r, err)
		return
	}
	preview := model.MovePreview{Variables: append([]string{}, names...), Unknown: err != nil}
	if replaces, ok := s.replacing(model.HostLocal, harness); ok {
		preview.Replaces = &replaces
	}
	s.writeJSON(w, r, preview)
}

// move takes a move of agent id into attn's tmux: 201 with its waiting
// operation; 409 cant-move saying why. The Idempotency-Key header is
// required: a request under an already taken key gets 200 with that
// operation as it is now.
func (s *Server) move(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Idempotency-Key")
	if !idempotencyKey.MatchString(key) {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest,
			"an Idempotency-Key header of 1 to 128 letters, digits and ._:- is required")
		return
	}
	if _, err := readBody(w, r, maxMoveBody); err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	// A move is judged on what the agent does now, as a restart is.
	s.refresh(r)
	op, taken, err := s.opts.State.BeginMove(r.PathValue("id"), key, s.opts.Now())
	s.hub.publish(s.opts.State.Seq())
	if err != nil {
		s.moveRefused(w, r, err)
		return
	}
	status := http.StatusOK
	if taken {
		status = http.StatusCreated
	}
	s.writeJSONStatus(w, r, status, op)
}

// cancelMove cancels agent id's open move while it waits, or once the Claude
// it ended outlived attn's wait: 200 with the skipped operation; 409
// cant-move when none is open, or it is ending or resuming the Claude now.
func (s *Server) cancelMove(w http.ResponseWriter, r *http.Request) {
	op, err := s.opts.State.CancelMove(r.PathValue("id"), s.opts.Now())
	s.hub.publish(s.opts.State.Seq())
	if err != nil {
		s.moveRefused(w, r, err)
		return
	}
	s.writeJSON(w, r, op)
}

// moveRefused answers a move the state refused.
func (s *Server) moveRefused(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, state.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
	case errors.Is(err, state.ErrKeyReused):
		writeProblem(w, r, http.StatusUnprocessableEntity, problemKeyReused, err.Error())
	case errors.Is(err, state.ErrCantMove):
		writeProblem(w, r, http.StatusConflict, problemCantMove, err.Error())
	default:
		s.serverError(w, r, err)
	}
}

// RunMoves takes move steps as they come due until ctx ends: at once for
// moves a previous daemon left, and whenever the state signals one, at most
// moveConcurrency at a time; it returns once all have finished.
func (s *Server) RunMoves(ctx context.Context) {
	var g errgroup.Group
	g.SetLimit(moveConcurrency)
	defer func() { _ = g.Wait() }() // every one returns nil
	for {
		s.takeMoveSteps(ctx, &g)
		select {
		case <-ctx.Done():
			return
		case <-s.opts.State.Moves():
		}
	}
}

// takeMoveSteps runs the due steps in g as g has room, in your login shell's
// environment, read once for them all. One whose Claude a look merely missed is
// put off first.
func (s *Server) takeMoveSteps(ctx context.Context, g *errgroup.Group) {
	steps := slices.DeleteFunc(s.opts.State.MoveSteps(), func(step state.MoveStep) bool { return step.Gone && !s.hasEnded(step) })
	if len(steps) == 0 {
		return
	}
	env, envErr := s.recoveryEnv(ctx)
	for _, step := range steps {
		g.Go(func() error {
			s.working.Add(1)
			defer s.working.Add(-1)
			s.moveStep(ctx, step, env, envErr)
			s.hub.publish(s.opts.State.Seq())
			return nil
		})
	}
}

// moveStep ends step's agent's Claude and resumes its conversation in attn's
// tmux, in env (or not, for envErr), and records the outcome. It puts the step
// off when attn can't look at the session anew, which it doesn't do for one that
// has ended already: that one is only resumed, nothing signalled. It fails,
// leaving the Claude as is, when the environment is missing, the folder is gone,
// there is no transcript, its conversation couldn't go on in a new process, or the
// node couldn't end it. All that it checks comes before its last look at the Claude,
// or a turn begun meanwhile would end with it. It stays ending while that
// Claude outlives End's wait, which the poll settles. Otherwise it resumes as
// recovery does. Cut short by the daemon stopping, it is left for the next daemon.
// A step that ends nothing (state.MoveStep's Beside) only resumes.
func (s *Server) moveStep(ctx context.Context, step state.MoveStep, env []string, envErr error) {
	switch {
	case cutShort(ctx):
		return
	case envErr != nil:
		why := "attn couldn't read your login shell's environment to resume it in: " + firstLine(envErr.Error())
		s.opts.State.MoveFailed(step.Op.ID, state.Reason{Cause: causeLoginShell, Text: why}, s.opts.Now())
		return
	}
	_, why := s.resumeCheck(ctx, step.Resume)
	switch {
	case cutShort(ctx):
		return
	case why.Text != "":
		s.opts.State.MoveFailed(step.Op.ID, why, s.opts.Now())
		return
	}
	ends := !step.Gone && !step.Beside
	if r, ok := s.opts.Node.(node.Readier); ok && ends {
		err := r.ReadyEnd(ctx, step.Run)
		switch {
		case cutShort(ctx):
			return
		case err != nil:
			why := "attn left its " + model.HarnessWord(step.Resume.Harness) + " as it is: " + firstLine(err.Error())
			s.opts.State.MoveFailed(step.Op.ID, state.Reason{Cause: state.CauseCantEnd, Text: why}, s.opts.Now())
			return
		}
	}
	if ends && !s.seenAnew(ctx, step.Op.ID, step.Resume.Harness) {
		return
	}
	run, ok := s.opts.State.BeginEnd(step.Op.ID, s.opts.Now())
	if !ok {
		return
	}
	s.hub.publish(s.opts.State.Seq())
	var err error
	if run != "" {
		err = s.opts.Node.End(ctx, run)
	} else if !step.Beside && !s.hasEnded(step) {
		return
	}
	res, ok := s.opts.State.MoveEnded(step.Op.ID, err, s.opts.Now())
	s.hub.publish(s.opts.State.Seq())
	if !ok {
		return
	}
	// The operation and the agent record how it went.
	_, _ = s.startResume(ctx, res, env, nil)
}

// hasEnded has the node confirm, by pid and start, that the process step's move
// ends has ended, as the last look didn't find it: a look can miss one, whose
// session must neither end mid-turn nor run twice. Where it runs on, or the node
// can't tell, it puts the step off until a later look, and is false.
func (s *Server) hasEnded(step state.MoveStep) bool {
	pid, start, ok := node.ParseProcessKey(step.Run)
	ended, err := false, node.ErrNoRun
	if ok {
		ended, err = s.opts.Node.ServerGone(node.ServerName(pid, start))
	}
	if ended && err == nil {
		return true
	}
	s.log.Debug("not resuming a session that the last look didn't find and whose process may run on; trying again after the next", "operation", step.Op.ID, "err", err)
	s.opts.State.PutOff(step.Op.ID, s.opts.Now())
	s.hub.publish(s.opts.State.Seq())
	return false
}

// seenAnew has the state show what the sessions of harness do now, before
// operation op ends one: a turn begun since the last look, which only a look
// tells of where no hook does, would end with its process. Where attn can't look
// it puts op's step off, until the agent is next seen at its safe point, and is
// false.
func (s *Server) seenAnew(ctx context.Context, op, harness string) bool {
	looking, cancel := context.WithTimeout(ctx, lookWait)
	defer cancel()
	err := errors.ErrUnsupported
	if l, ok := s.opts.Node.(node.Looker); ok {
		err = l.Look(looking, harness)
	}
	s.Sync()
	if err == nil {
		return true
	}
	if !cutShort(ctx) {
		s.log.Debug("not ending a session that attn can't look at now; trying again once it can", "operation", op, "err", err)
	}
	s.opts.State.PutOff(op, s.opts.Now())
	return false
}
