package api

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// Recovery. At start, and whenever the hosted runs need judging (an agent
// ended, the poll found a run attn.db didn't know, a run started, you
// archived an agent), the daemon judges them against what attn's tmux hosts,
// host by host: this Mac's, then each host's that answers. It resumes the
// agents whose runs were lost with this Mac's server, a few at a time (a
// host's lost runs wait for you to resume them there); stops the runs attn
// ends (resumes skipped because you archived the agent meanwhile, and the
// Claudes that done or drop ends); then ends a server once it hosts nothing.
// Resume on an agent whose process has ended works the same way, on its own
// host.
//
// A resume starts in your login shell's environment, since no shell of yours
// launched it: on this Mac, read here; on a host, read there by its node. A
// conversation that never began, so Claude keeps no transcript of it, is
// begun afresh. A resume cut short by the daemon stopping is left starting,
// for the next daemon to start again under its run id.

const (
	// resumeConcurrency is how many resumes start at once: each waits up to
	// startWait for Claude to list its session, and a reboot can bring back many
	// agents.
	resumeConcurrency = 3
	// hostingTimeout bounds listing the runtime that runs are judged against;
	// tmux answers in milliseconds.
	hostingTimeout = 5 * time.Second
	// resumeWait bounds a resume you ask for: your login shell (5s at most),
	// then the start, which waits up to startWait for Claude to list it, within
	// the client's own request timeout.
	resumeWait = 13 * time.Second
)

// Causes of a failed resume, as the log names them (state.Reason).
const (
	causeLoginShell       = "login_shell"
	causeFolderGone       = "folder_gone"
	causeFolderUnreadable = "folder_unreadable"
	causeNotAFolder       = "not_a_folder"
	causeNoTranscript     = "no_transcript"
	causeCantPutBack      = "cant_put_back"
	causeCantStart        = "cant_start"
	causeInUse            = "in_use"
	causeMayBeInUse       = "maybe_in_use"
	causeHostOffline      = "host_offline"
	causeTmux             = "tmux_error"
	causeChiefRefused     = "chief_refused"
	causeChiefHome        = "chief_home"
)

// RunRecovery recovers the agents attn hosts until ctx ends: at once and
// whenever the hosted runs need judging. It restarts the resumes a previous
// daemon left starting, judges the runs, resumes the lost ones, and ends an
// idle server. The state judges nothing lost and offers no resume to restart
// until it has observed the agents (the first successful poll), which then
// has the runs judged.
func (s *Server) RunRecovery(ctx context.Context) {
	for {
		s.resume(ctx, s.opts.State.OpenResumes(s.opts.Now()))
		s.recover(ctx)
		select {
		case <-ctx.Done():
			return
		case <-s.opts.State.Hosting():
		case <-s.judgeSoon:
		}
	}
}

// recover judges the hosted runs of each host whose runtime answers, this
// Mac's first.
func (s *Server) recover(ctx context.Context) {
	for _, host := range s.runtimes() {
		s.recoverOn(ctx, host)
	}
}

// runtimes is each host whose hosted runs are judged now: this Mac, then
// each host that answers.
func (s *Server) runtimes() []string {
	hosts := []string{model.HostLocal}
	for _, h := range s.hostList() {
		if h.Kind != model.HostKindLocal && h.State == model.HostConnected {
			hosts = append(hosts, h.Name)
		}
	}
	return hosts
}

// recoverOn judges host's hosted runs, resumes the lost ones (this Mac's
// alone), then judges again, which notes the server of the runs it started.
// It stops the runs attn ends and judges again, which ends their records
// (or, while a stopped Claude is still exiting, leaves them for the poll
// that sees it end). It ends host's server when it hosts nothing.
func (s *Server) recoverOn(ctx context.Context, host string) {
	n, ok := s.hostNode(host)
	if !ok {
		return
	}
	judged, ok := s.judgeHosting(ctx, host, n)
	if ok && len(judged.Resumes) > 0 {
		s.log.Info("resuming the agents attn's tmux lost", "agents", len(judged.Resumes))
		s.resume(ctx, judged.Resumes)
		judged, ok = s.judgeHosting(ctx, host, n)
		s.resume(ctx, judged.Resumes)
	}
	if ok && len(judged.Stop) > 0 {
		s.stop(ctx, judged.Stop)
		judged, ok = s.judgeHosting(ctx, host, n)
	}
	if ok {
		s.forgetStops()
	}
	if !ok || !judged.Idle {
		return
	}
	if _, err := n.EndIdle(ctx); err != nil && ctx.Err() == nil {
		s.log.Warn("can't end attn's tmux server, which hosts nothing", "host", host, "err", err)
	}
}

// hostNode is host's node: this Mac's own, or a host's the daemon holds.
func (s *Server) hostNode(host string) (node.Node, bool) {
	if s.opts.Hosts == nil {
		return s.opts.Node, host == model.HostLocal
	}
	return s.opts.Hosts.For(host)
}

// runHost is the host a run key or id is on: the one it names, else this
// Mac.
func runHost(run string) string {
	if host, _, ok := strings.Cut(run, "/"); ok {
		return host
	}
	return model.HostLocal
}

// startLock is host's start lock (Server.starts).
func (s *Server) startLock(host string) *sync.RWMutex {
	s.startsMu.Lock()
	defer s.startsMu.Unlock()
	l, ok := s.starts[host]
	if !ok {
		l = &sync.RWMutex{}
		s.starts[host] = l
	}
	return l
}

// stop stops runs that should not run: those of resumes skipped as they
// started, and those whose Claude you had attn end. One that takes its time to
// quit (harness.Quits) is asked of again at every poll meanwhile, and so is one
// that won't stop (tmux refused or didn't answer), until it ends (forgetStops).
// Each is logged once, and as it changes from the one to the other. The state's
// log says why each is stopped.
func (s *Server) stop(ctx context.Context, runs []string) {
	for _, run := range runs {
		failed, asked := s.stops[run]
		err := s.opts.Node.Stop(ctx, run)
		if err != nil && ctx.Err() != nil {
			return
		}
		s.stops[run] = err != nil
		switch {
		case err == nil && (failed || !asked):
			s.log.Info("ending a run in attn's tmux", "run", run)
		case err != nil && !failed:
			s.log.Warn("can't stop a run attn ends; trying again at every poll until it stops", "run", run, "err", err)
		}
	}
}

// forgetStops forgets each run that attn no longer stops, its record having
// ended, and logs one that ended some other way than by a stop, each of which
// failed (its server seen gone, say).
func (s *Server) forgetStops() {
	for run, failed := range s.stops {
		if s.opts.State.Stopping(run) {
			continue
		}
		delete(s.stops, run)
		if failed {
			s.log.Info("no longer stopping a run attn ends: it ended", "run", run)
		}
	}
}

// judgeHosting lists host's runtime, n's, and judges its hosted runs against
// it while no run starts there, so the listing has every started run. A run
// whose server the listing doesn't name is judged lost once n says that
// server is gone.
func (s *Server) judgeHosting(ctx context.Context, host string, n node.Node) (state.Judged, bool) {
	starts := s.startLock(host)
	starts.Lock()
	defer starts.Unlock()
	listing, cancel := context.WithTimeout(ctx, hostingTimeout)
	defer cancel()
	h, err := n.Hosting(listing)
	switch {
	case errors.Is(err, node.ErrCantStart):
		return state.Judged{}, false
	case err != nil:
		if ctx.Err() == nil {
			s.log.Warn("can't list attn's tmux to judge the runs it hosts; judging them when it next can", "host", host, "err", err)
		}
		return state.Judged{}, false
	}
	judged := s.opts.State.JudgeHosting(host, listedOn(host, h), n.ServerGone, s.opts.Now())
	s.hub.publish(s.opts.State.Seq())
	return judged, true
}

// madeRunID matches the run ids attn makes (state.RunID): a host's listing
// names no other run attn judges.
var madeRunID = regexp.MustCompile(`^r-[0-9a-f]{12}$`)

// listedOn is h, host's listing, its run ids named as the state names
// them: as is on this Mac, after the host's name elsewhere, where only the
// run ids attn makes count.
func listedOn(host string, h node.Hosting) node.Hosting {
	if host == model.HostLocal {
		return h
	}
	runs := make([]string, 0, len(h.Runs))
	for _, run := range h.Runs {
		if madeRunID.MatchString(run) {
			runs = append(runs, node.OnHost(host, run))
		}
	}
	return node.Hosting{Server: h.Server, Runs: runs}
}

// resume starts resumes, at most resumeConcurrency at once, this Mac's in
// your login shell's environment (read once for them all), a host's in its
// own (read there), and logs how they went.
func (s *Server) resume(ctx context.Context, resumes []state.Resume) {
	if len(resumes) == 0 {
		return
	}
	var env []string
	var envErr error
	if slices.ContainsFunc(resumes, func(res state.Resume) bool { return res.Host == model.HostLocal }) {
		env, envErr = s.recoveryEnv(ctx)
	}
	var (
		mu    sync.Mutex
		ended = map[model.OperationState]int{}
		g     errgroup.Group
	)
	g.SetLimit(resumeConcurrency)
	for _, res := range resumes {
		g.Go(func() error {
			// The operation and the agent record how each went.
			op, _ := s.startResume(ctx, res, env, envErr)
			mu.Lock()
			ended[op.State]++
			mu.Unlock()
			return nil
		})
	}
	_ = g.Wait() // every one returns nil
	s.log.Info("how the resumes went", "started", ended[model.OperationStarted],
		"starting", ended[model.OperationStarting], "failed", ended[model.OperationFailed], "skipped", ended[model.OperationSkipped])
}

// recoveryEnv is your login shell's environment for a recovery's resumes,
// read a second time if your shell timed out, as it may right after the Mac
// starts.
func (s *Server) recoveryEnv(ctx context.Context) ([]string, error) {
	env, err := s.loginEnv(ctx)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		s.log.Info("your login shell ran out of time; reading it once more")
		env, err = s.loginEnv(ctx)
	}
	return env, err
}

// loginEnv is your login shell's environment, or an error when the daemon
// has no way to read it.
func (s *Server) loginEnv(ctx context.Context) ([]string, error) {
	if s.opts.LoginEnv == nil {
		return nil, errors.New("this daemon can't read your login shell's environment")
	}
	return s.opts.LoginEnv(ctx)
}

// startResume starts res in its host's runtime, this Mac's in env (or not,
// for envErr), a host's in its own, and records the outcome: started; still
// starting while Claude hasn't listed its run, which the poll settles;
// failed with a reason (no environment, folder gone, no conversation to
// resume, Claude exiting as it starts, tmux missing, its host offline);
// skipped, starting nothing, because you archived its agent meanwhile; or,
// cut short by the daemon stopping, still starting for the next daemon. err
// is the node's error, which the caller may answer with. The conversation its lost run
// had is looked for even where nothing can start for want of an environment: no later
// try looks for it, and with none on record you couldn't resume the agent.
func (s *Server) startResume(ctx context.Context, res state.Resume, env []string, envErr error) (model.Operation, error) {
	switch {
	case cutShort(ctx):
		return res.Op, ctx.Err()
	case res.Host != model.HostLocal:
		env, envErr = nil, nil
	}
	if res.Session == "" {
		var why state.Reason
		switch res.Session, why = s.recall(ctx, res); {
		case cutShort(ctx):
			return res.Op, ctx.Err()
		case why.Text != "":
			return s.resumeFailed(res, why), nil
		}
	}
	if envErr != nil {
		why := "attn couldn't read your login shell's environment to start it in: " + firstLine(envErr.Error())
		return s.resumeFailed(res, state.Reason{Cause: causeLoginShell, Text: why}), envErr
	}
	afresh, why := s.resumeCheck(ctx, res)
	switch {
	case cutShort(ctx):
		return res.Op, ctx.Err()
	case why.Text != "":
		return s.resumeFailed(res, why), nil
	}
	s.opts.State.ResumeAfresh(res.Op.ID, afresh, s.opts.Now())
	s.hub.publish(s.opts.State.Seq())
	starting, cancel := context.WithTimeout(ctx, waitOn(res.Host))
	defer cancel()
	op, spec, started, err := s.startResumeRun(starting, res, env, afresh)
	if !started {
		return s.resumeEnded(op), nil
	}
	if cutShort(ctx) {
		// Whatever the node did, the next daemon starts the run again under
		// its run id, which never starts anything twice.
		return res.Op, ctx.Err()
	}
	signal(s.judgeSoon)
	if err != nil {
		return s.resumeFailed(res, s.resumeFailure(err, res, spec, afresh)), err
	}
	// The run the node saw is news to the agent the state shows.
	s.Sync()
	return s.resumeEnded(s.opts.State.ResumeStarted(res.Op.ID, s.opts.Now())), nil
}

// recall is the conversation that res, whose agent has none on record, goes on with:
// the one its lost run had after all, as the node finds by what that left; "" for
// none, or where the node can't tell. The agent's card says how it starts. The reason
// is why it can't start on the one found.
func (s *Server) recall(ctx context.Context, res state.Resume) (string, state.Reason) {
	var got node.Recalled
	err := errors.ErrUnsupported
	if n, ok := s.opts.Node.(node.Recaller); ok {
		got, err = n.Recall(ctx, node.LostRun{Harness: res.Harness, Key: res.Lost, Args: res.Args})
	}
	if cutShort(ctx) {
		return "", state.Reason{}
	}
	why := s.opts.State.ResumeRecalled(res.Op.ID, got, err, s.opts.Now())
	s.hub.publish(s.opts.State.Seq())
	if err != nil || why.Text != "" {
		return "", why
	}
	return got.Session, state.Reason{}
}

// startResumeRun starts res's run, resuming its conversation or beginning it
// afresh, unless the resume was skipped meanwhile because you archived its
// agent. It reports whether it started; it returns the resume as is when it
// didn't, and the run it asked the node for when it did. The chief's desk
// resumes with its current recipe (chiefSpec), never what it last started
// with.
//
// It checks under the lock every start holds shared and judging holds
// exclusively, so a resume skipped before then starts nothing and the run of
// one skipped after is in the listing the next judging stops it by. It notes
// the run's server before any judging, which judges the run by it, and what the
// start says for the agent's card.
func (s *Server) startResumeRun(ctx context.Context, res state.Resume, env []string, afresh bool) (model.Operation, node.RunSpec, bool, error) {
	starts := s.startLock(res.Host)
	starts.RLock()
	defer starts.RUnlock()
	if op, open := s.opts.State.Starting(res.Op.ID); !open {
		return op, node.RunSpec{}, false, nil
	}
	spec := node.RunSpec{ID: res.Op.Run, Harness: res.Harness, Dir: res.Dir, Args: res.Args, Env: env, Resume: res.Session}
	if afresh {
		spec.Resume, spec.Begin, spec.Prompt = "", res.Session, s.firstMessage(res)
	}
	if s.isChief(res.Dir) {
		var err error
		if spec, err = s.chiefSpecFor(ctx, spec, res.Op.Agent, env); err != nil {
			return res.Op, node.RunSpec{}, true, err
		}
	}
	started, err := s.opts.Node.Start(ctx, spec)
	s.opts.State.StartedOn(res.Op.Run, started.Server, s.opts.Now())
	if started.Says != "" {
		s.opts.State.ResumeSays(res.Op.ID, started.Says, s.opts.Now())
	}
	return res.Op, spec, true, s.wordStart(err, res.Harness, res.Host, "")
}

// cutShort reports whether ctx was canceled. Only the daemon stopping
// cancels a resume (a request's own deadline expires instead), and a resume
// cut short is left starting for the next daemon.
func cutShort(ctx context.Context) bool { return errors.Is(ctx.Err(), context.Canceled) }

// resumeFailed records that res didn't start, and why.
func (s *Server) resumeFailed(res state.Resume, why state.Reason) model.Operation {
	return s.resumeEnded(s.opts.State.ResumeFailed(res.Op.ID, why, s.opts.Now()))
}

// resumeEnded tells the watch streams that op, a resume, ended.
func (s *Server) resumeEnded(op model.Operation) model.Operation {
	s.hub.publish(s.opts.State.Seq())
	return op
}

// resumeCheck says how res starts, or why it can't: its folder is gone, or
// is the chief of staff's home via a link or in other case (the state
// refuses that path, as it records the desk's), or Claude keeps no transcript
// of its conversation and would refuse to resume it. A transcript Claude
// deleted that attn has a copy of is put back first. Without a transcript, a
// conversation that never began (no message sent, so Claude wrote none) is
// begun afresh (afresh is true); one that had begun can't be. An agent with no
// conversation at all starts afresh, and one whose harness names a conversation itself
// (model.HarnessFacts.IDAtPrompt) is resumed whatever its transcript says, also with no
// prompt yet: there is nothing to begin under that id. A move runs this check
// before it ends its Claude. On a host, the folder is its node's to check, as it
// starts the run, and the transcript is read there. Cut short, it says nothing, and
// callers go no further.
func (s *Server) resumeCheck(ctx context.Context, res state.Resume) (afresh bool, why state.Reason) {
	n, ok := s.hostNode(res.Host)
	if !ok {
		return false, state.Reason{Cause: causeHostOffline, Text: fmt.Sprintf("%s isn't a host attn holds now", res.Host)}
	}
	if res.Host == model.HostLocal {
		if why := s.folderCheck(res); why.Text != "" {
			return false, why
		}
	}
	if res.Session == "" {
		return true, state.Reason{}
	}
	if res.Host == model.HostLocal {
		if why := s.putBack(ctx, res); why.Text != "" || cutShort(ctx) {
			return false, why
		}
	}
	if model.HarnessFactsOf(res.Harness).IDAtPrompt {
		return false, state.Reason{}
	}
	t, err := n.Transcript(ctx, node.TranscriptQuery{Harness: res.Harness, SessionID: res.Session, Cwd: res.Dir, Limit: 1})
	switch {
	case err != nil || (!t.Missing && t.KeptAt.IsZero()):
		return false, state.Reason{}
	case res.Begun:
		return false, state.Reason{Cause: causeNoTranscript, Text: state.WhyNoTranscript}
	}
	return true, state.Reason{}
}

// putBack puts the transcript res goes on from back where Claude looks for
// it, if Claude deleted it and attn kept a copy, and says why it couldn't.
func (s *Server) putBack(ctx context.Context, res state.Resume) state.Reason {
	if s.opts.Transcripts == nil {
		return state.Reason{}
	}
	_, err := s.opts.Transcripts.Restore(ctx, res.Dir, res.Session)
	if err == nil || cutShort(ctx) {
		return state.Reason{}
	}
	return state.Reason{Cause: causeCantPutBack, Text: firstLine(err.Error())}
}

// folderCheck says why res can't start in its folder on this Mac, or
// nothing: the folder is gone, unreadable or not a folder, or the chief of
// staff's home.
func (s *Server) folderCheck(res state.Resume) state.Reason {
	switch info, err := os.Stat(res.Dir); {
	case errors.Is(err, fs.ErrNotExist):
		return state.Reason{Cause: causeFolderGone, Text: fmt.Sprintf("its folder, %s, is gone", res.Dir)}
	case err != nil:
		return state.Reason{Cause: causeFolderUnreadable, Text: fmt.Sprintf("attn can't look at its folder, %s: %s", res.Dir, firstLine(err.Error()))}
	case !info.IsDir():
		return state.Reason{Cause: causeNotAFolder, Text: fmt.Sprintf("its folder, %s, isn't a folder any more", res.Dir)}
	case !s.isChief(res.Dir) && s.opts.State.ChiefFolder(res.Dir):
		return state.Reason{Cause: causeChiefHome, Text: state.WhyInChiefHome}
	}
	return state.Reason{}
}

// resumeFailure says why the node didn't start res: err is its error, spec
// the run asked for, afresh whether it began the conversation afresh. When
// the desk's Claude exits it says so in the chief's words, then gives the
// command that shows why (deskCommand), which the state can't build.
func (s *Server) resumeFailure(err error, res state.Resume, spec node.RunSpec, afresh bool) state.Reason {
	if refusal, ok := errors.AsType[*chief.Refusal](err); ok {
		return state.Reason{Cause: causeChiefRefused, Text: refusal.Reason}
	}
	switch {
	case errors.Is(err, node.ErrExited) && s.isChief(res.Dir):
		why := s.opts.State.WhyExited(res.Harness, res.Dir, res.Session, afresh) + "; to see why, run this in a terminal: " + deskCommand(spec)
		return state.Reason{Cause: state.CauseExited, Text: why}
	case errors.Is(err, node.ErrExited):
		return state.Reason{Cause: state.CauseExited, Text: s.opts.State.WhyExited(res.Harness, res.Dir, res.Session, afresh)}
	case errors.Is(err, node.ErrInUse):
		return inUse(err, "resume")
	case errors.Is(err, node.ErrMayBeInUse):
		return state.Reason{Cause: causeMayBeInUse, Text: firstLine(err.Error()) + "; try again in a moment"}
	case errors.Is(err, node.ErrNoConversation):
		return state.Reason{Cause: state.CauseNoConversation, Text: firstLine(err.Error())}
	case errors.Is(err, node.ErrCantStart):
		return state.Reason{Cause: causeCantStart, Text: firstLine(err.Error())}
	case errors.Is(err, node.ErrNoFolder):
		return state.Reason{Cause: causeFolderGone, Text: fmt.Sprintf("its folder on %s, %s, is gone", res.Host, res.Dir)}
	case errors.Is(err, node.ErrNotAnswering):
		return state.Reason{Cause: causeHostOffline, Text: firstLine(err.Error())}
	}
	return state.Reason{Cause: causeTmux, Text: "attn's tmux failed: " + firstLine(err.Error())}
}

// inUse is why attn doesn't resume a conversation that is open in another process:
// err (node.ErrInUse), which says where, and what to do, then being what you asked of
// attn ("resume"). It never gives a command: one that resumes the conversation by hand
// would open it a second time.
func inUse(err error, then string) state.Reason {
	return state.Reason{Cause: causeInUse, Text: firstLine(err.Error()) + "; end it there, then " + then + " it here"}
}

// resumeHosted resumes an agent whose process has ended in the node's runtime
// (u, attn agent resume) and answers with the agent and the resume once its
// run starts (or as it starts, if Claude hasn't listed it yet), or why not:
// 409 cant-resume (it failed, or was skipped because you archived the agent),
// or, when the node can't start runs, 409 process-ended with how to pick it
// up yourself. It returns false, answering nothing, for an agent whose
// process lives, which Act resumes. The start outlives the request, bounded,
// and a request already taken under its key is answered from its operation.
func (s *Server) resumeHosted(w http.ResponseWriter, r *http.Request, key string) bool {
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), resumeWait)
	defer cancel()
	stopWatching := context.AfterFunc(s.stopping, cancel)
	defer stopWatching()
	if host, err := s.opts.State.HostOf(id); err == nil && host != model.HostLocal && !s.resumesOn(ctx, w, r, id, host) {
		return true
	}
	res, ok, err := s.opts.State.BeginResume(id, key, s.opts.Now())
	s.hub.publish(s.opts.State.Seq())
	switch {
	case errors.Is(err, state.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
		return true
	case errors.Is(err, state.ErrEnded):
		writeProblem(w, r, http.StatusConflict, problemProcessEnded, err.Error())
		return true
	case errors.Is(err, state.ErrCantResume):
		writeProblem(w, r, http.StatusConflict, problemCantResume, err.Error())
		return true
	case errors.Is(err, state.ErrKeyReused):
		writeProblem(w, r, http.StatusUnprocessableEntity, problemKeyReused, err.Error())
		return true
	case err != nil:
		s.serverError(w, r, err)
		return true
	case !ok:
		return false
	}
	op := res.Op
	if res.New {
		var env []string
		var envErr error
		if res.Host == model.HostLocal {
			env, envErr = s.loginEnv(ctx)
		}
		op, err = s.startResume(ctx, res, env, envErr)
		if errors.Is(err, node.ErrCantStart) {
			writeProblem(w, r, http.StatusConflict, problemProcessEnded, s.cantHostRefusal(id, res.Host, err))
			return true
		}
	} else if op, err = s.opts.State.WaitOperation(ctx, op.ID); err != nil {
		s.serverError(w, r, err)
		return true
	}
	if op.State == model.OperationFailed || op.State == model.OperationSkipped {
		writeProblem(w, r, http.StatusConflict, problemCantResume, op.Detail)
		return true
	}
	d, err := s.opts.State.Agent(id)
	if err != nil {
		s.serverError(w, r, err)
		return true
	}
	s.writeJSON(w, r, model.ActionResult{Agent: d.Agent, Operation: &op})
	return true
}

// resumesOn reports whether agent id's host, another than this Mac, can
// resume it now, answering why not when it can't: the host isn't
// answering, or its harness there still says it isn't signed in. An agent whose
// process lives is resumed as any other is (Act).
func (s *Server) resumesOn(ctx context.Context, w http.ResponseWriter, r *http.Request, id, host string) bool {
	d, err := s.opts.State.Agent(id)
	if err != nil || d.Agent.Activity != model.ActivityEnded {
		return true
	}
	switch on, found := s.hostStatus(host); {
	case !found || on.State != model.HostConnected:
		on.Name = host
		s.notAnswering(w, r, fmt.Errorf("%w: %s", node.ErrNotAnswering, offlineWords(on)))
	case s.signedOutStill(ctx, on, d.Agent.Harness):
		writeProblem(w, r, http.StatusConflict, problemSignedOut, s.signedOutWords(on.Name, d.Agent.Harness))
	default:
		return true
	}
	return false
}

// cantHostRefusal says why attn can't resume agent id on host (err from
// its node: tmux missing or too old, or its harness), and how to pick it up
// yourself there.
func (s *Server) cantHostRefusal(id, host string, err error) string {
	why := strings.TrimPrefix(firstLine(err.Error()), node.ErrCantStart.Error()+": ")
	d, aerr := s.opts.State.Agent(id)
	if aerr != nil {
		return why
	}
	where := "here"
	if host != model.HostLocal {
		where = "on " + host
	}
	back := ""
	if model.HarnessFactsOf(d.Agent.Harness).OneProcess && d.Agent.SessionID != "" {
		back = ", and u brings it back once that is put right"
	}
	return fmt.Sprintf("its process has ended, and attn can't start %s %s (%s)%s%s",
		model.HarnessWord(d.Agent.Harness), where, why, d.Agent.PickUpWords(onHostWords(host)), back)
}

// firstLine is the first line of s, as a problem or a card quotes an error.
func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// signal wakes whoever waits on ch without blocking: ch has room for one
// signal, and a pending one already says everything.
func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}
