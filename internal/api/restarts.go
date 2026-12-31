package api

import (
	"context"
	"errors"
	"net/http"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// Restarts. POST /v1/agents/{id}/restart takes a restart of an agent's Claude
// onto the installed version, recorded as waiting for the agent's safe
// point, and answers with its operation at once, since the restart may wait
// long; DELETE cancels it while it waits or saves. POST /v1/restarts takes
// one for every hosted agent on an older Claude.
//
// RunRestarts takes each restart's steps as they come due, independently of
// the others and a few at a time: it sends the save prompt as a reply is
// sent, then, at the agent's next safe point, ends its Claude and resumes
// the conversation in its run, in your login shell's environment, as
// recovery does. A reload of the chief's desk (desk.go) is a restart attn
// asked for: it resumes with the desk's current recipe (chiefSpec), never the
// run's arguments, and writes a line on the desk's pane saying why.

const (
	// maxRestartBody caps a restart's request: one flag.
	maxRestartBody = 4 << 10
	// restartConcurrency is how many restart steps run at once: each start waits
	// for its Claude to exit and the new one to be listed, as a resume does, and
	// restart all can have many due together.
	restartConcurrency = resumeConcurrency
	// restartWait bounds how long a restart's start waits for Claude to list its
	// new process: the old one's shutdown, including its SessionEnd hooks, then
	// the new one's start. After that the poll settles it: started once it shows
	// the new process, failed once judging finds the run ended (the new Claude
	// exited, or the old one outlived the run's wait, 75s without your own
	// SessionEnd budget).
	restartWait = 20 * time.Second
)

// Causes of a failed restart, as the log names them (state.Reason), besides
// those shared with a resume and those the state finds itself.
const (
	causeNoRun      = "no_run"
	causeRestartCut = "exited"
)

// chiefActor is whom the chief's attn mcp says it acts for (X-Attn-Actor).
const chiefActor = "chief"

// restart takes a restart of agent id's Claude onto the installed version,
// saving first unless the body's no_save says not to: 201 with its waiting
// operation; 409 cant-restart saying why. The Idempotency-Key header is
// required: a request under an already taken key gets 200 with that
// operation as it is now.
func (s *Server) restart(w http.ResponseWriter, r *http.Request) {
	key, req, ok := restartRequest(w, r)
	if !ok {
		return
	}
	// A restart is judged on what the agent does now, as a reply is.
	s.refresh(r)
	op, taken, err := s.opts.State.BeginRestart(r.PathValue("id"), req, key, s.opts.Now())
	s.hub.publish(s.opts.State.Seq())
	if err != nil {
		s.restartRefused(w, r, err)
		return
	}
	status := http.StatusOK
	if taken {
		status = http.StatusCreated
	}
	s.writeJSONStatus(w, r, status, op)
}

// restartAll takes a restart, as restart does, of every hosted agent on an
// older Claude than the installed one with none open: 201 with their
// operations; 409 cant-restart when there are none.
func (s *Server) restartAll(w http.ResponseWriter, r *http.Request) {
	key, req, ok := restartRequest(w, r)
	if !ok {
		return
	}
	s.refresh(r)
	ops, err := s.opts.State.RestartAll(req, key, s.opts.Now())
	s.hub.publish(s.opts.State.Seq())
	if err != nil {
		s.restartRefused(w, r, err)
		return
	}
	s.writeJSONStatus(w, r, http.StatusCreated, model.Restarts{Operations: ops})
}

// cancelRestart cancels agent id's open restart while it waits or saves: 200
// with the skipped operation; 409 cant-restart when none is open, or it is
// ending the Claude now.
func (s *Server) cancelRestart(w http.ResponseWriter, r *http.Request) {
	op, err := s.opts.State.CancelRestart(r.PathValue("id"), s.opts.Now())
	s.hub.publish(s.opts.State.Seq())
	if err != nil {
		s.restartRefused(w, r, err)
		return
	}
	s.writeJSON(w, r, op)
}

// restartRequest reads a restart's idempotency key and body, answering 400
// when either is malformed.
func restartRequest(w http.ResponseWriter, r *http.Request) (string, model.RestartRequest, bool) {
	key := r.Header.Get("Idempotency-Key")
	if !idempotencyKey.MatchString(key) {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest,
			"an Idempotency-Key header of 1 to 128 letters, digits and ._:- is required")
		return "", model.RestartRequest{}, false
	}
	var req model.RestartRequest
	body, err := readBody(w, r, maxRestartBody)
	if err == nil && len(body) > 0 {
		err = decodeBody(r, body, &req)
	}
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return "", model.RestartRequest{}, false
	}
	return key, req, true
}

// restartRefused answers a restart the state refused.
func (s *Server) restartRefused(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, state.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
	case errors.Is(err, state.ErrKeyReused):
		writeProblem(w, r, http.StatusUnprocessableEntity, problemKeyReused, err.Error())
	case errors.Is(err, state.ErrCantRestart):
		writeProblem(w, r, http.StatusConflict, problemCantRestart, err.Error())
	default:
		s.serverError(w, r, err)
	}
}

// RunRestarts takes restart steps as they come due until ctx ends: at once
// for restarts a previous daemon left, and whenever the state signals one, at
// most restartConcurrency at a time; it returns once all have finished.
func (s *Server) RunRestarts(ctx context.Context) {
	var g errgroup.Group
	g.SetLimit(restartConcurrency)
	defer func() { _ = g.Wait() }() // every one returns nil
	for {
		s.takeRestartSteps(ctx, &g)
		select {
		case <-ctx.Done():
			return
		case <-s.opts.State.Restarts():
		}
	}
}

// takeRestartSteps runs the due steps in g as g has room: sending each save
// prompt, and each start in your login shell's environment, read once for
// them all.
func (s *Server) takeRestartSteps(ctx context.Context, g *errgroup.Group) {
	steps := s.opts.State.RestartSteps()
	var (
		env    []string
		envErr error
	)
	for _, step := range steps {
		if step.Start != nil {
			env, envErr = s.recoveryEnv(ctx)
			break
		}
	}
	for _, step := range steps {
		g.Go(func() error {
			s.working.Add(1)
			defer s.working.Add(-1)
			if step.Save != nil {
				s.sendSave(ctx, step)
			} else {
				s.startRestart(ctx, step, env, envErr)
			}
			s.hub.publish(s.opts.State.Seq())
			return nil
		})
	}
}

// sendSave sends step's save prompt to its agent, as a reply is sent, and
// records the outcome; Claude may have taken it as it was typed, which what the
// node heard since says. A stopping daemon sends nothing: the save prompt,
// recorded as typing, is confirmed by nothing once the next daemon starts, and
// its restart fails, so nothing is sent twice.
func (s *Server) sendSave(ctx context.Context, step state.RestartStep) {
	if cutShort(ctx) {
		return
	}
	typing, cancel := context.WithTimeout(ctx, typeTimeout)
	defer cancel()
	err := s.opts.Node.Send(typing, step.Save.Op.Run, node.Reply{ID: step.Save.Op.ID, Text: step.Save.Text})
	s.opts.State.SaveTyped(step.Op.ID, err, s.opts.Now())
	s.Sync()
}

// startRestart ends step's agent's Claude and resumes its conversation in its
// run, in env (or not, for envErr), once the state says the agent is still at
// its safe point, and records the outcome. It is started, or still starting
// while Claude hasn't listed the new process, which the poll settles (as it
// does for a run that ended while the hung-up Claude ran on,
// node.ErrNotExited, and for one that may be hung up yet, node.ErrMaybeHungUp).
// It fails leaving the Claude as it was if nothing was
// ended (no environment, folder gone, no transcript); otherwise the agent
// needs you, as after a failed resume. It is put off while attn can't look at
// the session anew. Cut short by the daemon stopping, it
// is left for the next daemon: waiting for its safe point again if the state
// hadn't begun it yet, else for the poll to settle, which fails it where the
// Claude it was to end runs on.
func (s *Server) startRestart(ctx context.Context, step state.RestartStep, env []string, envErr error) {
	res := *step.Start
	switch {
	case cutShort(ctx):
		return
	case envErr != nil:
		why := "attn couldn't read your login shell's environment to start it in: " + firstLine(envErr.Error())
		s.opts.State.RestartFailed(step.Op.ID, state.Reason{Cause: causeLoginShell, Text: why}, s.opts.Now())
		return
	}
	afresh, why := s.resumeCheck(ctx, res)
	switch {
	case cutShort(ctx):
		return
	case why.Text != "":
		s.opts.State.RestartFailed(step.Op.ID, why, s.opts.Now())
		return
	}
	spec := node.RestartSpec{ID: res.Op.Run, Harness: res.Harness, Dir: res.Dir, Args: res.Args, Env: env, Resume: res.Session, Replace: step.Replace}
	if afresh {
		spec.Resume, spec.Begin, spec.Prompt = "", res.Session, s.firstMessage(res)
	}
	restart := func(ctx context.Context) (node.Started, error) { return s.opts.Node.Restart(ctx, spec) }
	if r, ok := s.opts.Node.(node.Readier); ok && step.Desk == nil { // a desk's recipe is written last
		readying, cancel := context.WithTimeout(ctx, restartWait)
		ready, err := r.ReadyRestart(readying, spec)
		cancel()
		switch {
		case cutShort(ctx):
			return
		case err != nil:
			s.opts.State.RestartFailed(step.Op.ID, restartFailure(err, res, false, spec.RunSpec), s.opts.Now())
			return
		}
		restart = ready
	}
	// Nothing that can take a while comes after this look, or a turn begun meanwhile
	// would end with the Claude.
	if !s.seenAnew(ctx, step.Op.ID, res.Harness) {
		return
	}
	if step.Desk != nil {
		// A reload waiting for a terminal ends Claude only on a key read now, never
		// one read a look before.
		s.readDeskKey(ctx)
	}
	res, _, ok := s.opts.State.BeginStart(step.Op.ID, s.opts.Now()) // replacing step.Replace still
	if !ok {
		return
	}
	s.hub.publish(s.opts.State.Seq())
	var before chief.StartRecord
	if step.Desk != nil {
		// Write the desk's current recipe, configuration and started.json only once
		// its Claude is about to end: written earlier, they would claim it runs what
		// it doesn't yet. The previous start is restored if the new Claude doesn't
		// start.
		before = s.opts.Chief.StartRecord()
		run, err := s.chiefSpecFor(ctx, spec.RunSpec, res.Op.Agent, env)
		if err != nil {
			// Nothing was ended: the desk runs on, and the chief's view says why.
			s.opts.State.RestartFailed(step.Op.ID, state.Reason{Cause: causeChiefRefused, Text: chiefStartWords(err)}, s.opts.Now())
			return
		}
		spec.RunSpec, spec.Note = run, reloadNote(*step.Desk)
		s.opts.State.RestartCommand(step.Op.ID, deskCommand(run))
	}
	starting, cancel := context.WithTimeout(ctx, restartWait)
	defer cancel()
	started, err := restart(starting)
	if started.Says != "" {
		s.opts.State.RestartSays(step.Op.ID, started.Says, s.opts.Now())
	}
	// Judge once what the node saw is recorded: a run that ended while its
	// hung-up Claude runs on fails the restart once that Claude ends.
	defer signal(s.judgeSoon)
	if err != nil && step.Desk != nil {
		s.putStartBack(before)
	}
	open := errors.Is(err, node.ErrNotExited) || step.Desk == nil && errors.Is(err, node.ErrMaybeHungUp)
	switch {
	case cutShort(ctx):
		return
	case err != nil && !open:
		s.opts.State.RestartFailed(step.Op.ID, restartFailure(err, res, step.Desk != nil, spec.RunSpec), s.opts.Now())
		return
	case step.Desk != nil && err == nil:
		// The hung-up Claude's attn mcp went with it; the new one runs the daemon's
		// binary.
		s.builds.forget(chiefActor)
	}
	// The new process the node saw is news to the agent the state shows.
	s.Sync()
	s.opts.State.StartTaken(step.Op.ID, err, s.opts.Now())
}

// putStartBack restores before, the desk's start record from before a reload
// that didn't start its new Claude: the old Claude runs on if nothing was
// ended, or none does and attn chief starts one afresh. Its causes are then
// found again and asked again as a failed reload's are: when another comes,
// or you ask.
func (s *Server) putStartBack(before chief.StartRecord) {
	err := s.opts.Chief.Restore(before)
	if err == nil {
		return
	}
	// Log only the system's error: the os package's error names the desk's path.
	var attrs []any
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		attrs = append(attrs, "err", errno.Error())
	}
	s.log.Warn("couldn't put back the chief's desk's start as a reload didn't start its Claude", attrs...)
}

// restartFailure says why the node didn't start res's restart: err is its
// error, spec the run asked for. A reload of the chief's desk (desk) says so
// in the chief's words with its recipe's command, never an agent's own, which
// would start one with all of your configuration.
func restartFailure(err error, res state.Resume, desk bool, spec node.RunSpec) state.Reason {
	harness := model.HarnessWordsOf(res.Harness)
	switch {
	case errors.Is(err, node.ErrExited) && desk:
		return state.Reason{Cause: causeRestartCut, Text: "the chief's Claude exited as attn reloaded the desk; to see why, run this in a terminal: " + deskCommand(spec)}
	case errors.Is(err, node.ErrExited):
		return state.Reason{Cause: causeRestartCut, Text: harness.Word + " exited as attn restarted it" + harness.SeeWhy(res.Dir, res.Session, false)}
	case errors.Is(err, node.ErrNoRun):
		return state.Reason{Cause: causeNoRun, Text: "attn's tmux no longer ran its " + harness.Word + " as attn went to restart it, so nothing was ended: " + firstLine(err.Error())}
	case errors.Is(err, node.ErrInUse):
		return inUse(err, "restart")
	case errors.Is(err, node.ErrMayBeInUse):
		return state.Reason{Cause: causeMayBeInUse, Text: firstLine(err.Error()) + "; try again in a moment"}
	case errors.Is(err, node.ErrNoConversation):
		return state.Reason{Cause: state.CauseNoConversation, Text: firstLine(err.Error())}
	case errors.Is(err, node.ErrCantStart):
		return state.Reason{Cause: causeCantStart, Text: firstLine(err.Error())}
	}
	return state.Reason{Cause: causeTmux, Text: "attn's tmux failed: " + firstLine(err.Error())}
}
