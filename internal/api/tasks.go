package api

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// The chief's tasks over the API: listed for every client, given by the
// chief's attn mcp alone, and called off, while they wait, by anyone. Giving
// one only records it: RunTasks alone starts agents for tasks, whatever they
// waited for, so that a task has one start at a time and a daemon goes on with
// those its last one left. The request waits for it, to answer with the agent.

const (
	// maxTaskBody caps a task: its words' most (chief.NewTask), escaped.
	maxTaskBody = 256 << 10
	// taskWait bounds how long giving a task waits for its agent, within the
	// client's request timeout, after deskWait's two reads.
	taskWait = 7 * time.Second
	// taskAgain is how long RunTasks leaves a task whose start came to nothing
	// it can tell the chief: attn.db couldn't be written, or attn's tmux took
	// the run and hasn't shown it.
	taskAgain = 30 * time.Second
)

// tasks is GET /v1/tasks.
func (s *Server) tasks(w http.ResponseWriter, r *http.Request) {
	out, err := s.opts.State.Tasks(s.opts.Now())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.writeJSON(w, r, out)
}

// task is GET /v1/tasks/{id}.
func (s *Server) task(w http.ResponseWriter, r *http.Request) {
	out, err := s.opts.State.Task(r.PathValue("id"))
	switch {
	case errors.Is(err, state.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
		return
	case err != nil:
		s.serverError(w, r, err)
		return
	}
	s.writeJSON(w, r, out)
}

// startTask is POST /v1/tasks, the chief's alone, under a required
// Idempotency-Key: 201 with the task once its agent is on the board, it waits
// its turn, or its start failed, or after taskWait as it starts; 200 for one
// given already. Refusals: 400 for words, a folder or a task before it that
// attn can't take; 409 for a harness this Mac's node doesn't run, the chief's
// own folder, or chief: off; 422 for a key used for another task; 429 past the
// day's.
func (s *Server) startTask(w http.ResponseWriter, r *http.Request) {
	if actorOf(r) != chiefActor {
		writeProblem(w, r, http.StatusForbidden, problemChiefOnly, "only the chief of staff gives tasks; attn new starts an agent of your own")
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if !idempotencyKey.MatchString(key) {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest,
			"an Idempotency-Key header of 1 to 128 letters, digits and ._:- is required")
		return
	}
	var req model.StartTask
	body, err := readBody(w, r, maxTaskBody)
	if err == nil {
		err = decodeBody(r, body, &req)
	}
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	from, asked := s.askedOfDesk(r.Context())
	if state.IsReviewLine(asked) {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, "the person asked for nothing in this turn: a week of what they typed starts no task. Suggest what it teaches with propose_lesson or propose_library")
		return
	}
	n := state.NewTask{From: from}
	// In a turn that attn's news of a task began, it goes on with what you asked
	// for then.
	if goesOn, ok := s.opts.State.WokenBy(asked); ok {
		n.Request, asked = goesOn.ID, goesOn.Text
	}
	if n.StartTask, n.Prompt, n.Asked, err = chief.NewTask(req, asked, s.opts.UserHome); err == nil {
		err = taskFolder(n.Folder)
	}
	switch {
	case err != nil:
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	case !s.runs(n.Harness):
		writeProblem(w, r, http.StatusConflict, problemNoHarness, s.noHarness(n.Harness, model.HostLocal))
		return
	case s.opts.State.ChiefFolder(n.Folder):
		writeProblem(w, r, http.StatusConflict, problemChiefHome, "that folder is your own: a task's agent works in its project's")
		return
	}
	id, repeat, err := s.opts.State.StartTask(n, key, s.opts.Now())
	s.hub.publish(s.opts.State.Seq())
	if err != nil {
		s.taskRefused(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), taskWait)
	defer cancel()
	stopWatching := context.AfterFunc(s.stopping, cancel)
	defer stopWatching()
	t, err := s.opts.State.WaitTask(ctx, id)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if t.Phase == model.TaskEnded {
		s.opts.State.TaskTold(id, s.opts.Now()) // this answer says how
	}
	status := http.StatusCreated
	if repeat {
		status = http.StatusOK
	}
	s.writeJSONStatus(w, r, status, t)
}

// taskFolder refuses a folder that isn't there.
func taskFolder(dir string) error {
	switch info, err := os.Stat(dir); {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("folder: there is no %s", dir)
	case err != nil:
		return fmt.Errorf("folder: %w", err)
	case !info.IsDir():
		return fmt.Errorf("folder: %s isn't a folder", dir)
	}
	return nil
}

// askedOfDesk is the turn of the desk's that gives a task, and your words it
// answers, "" where attn can't read them: those of its newest prompt among the
// last records, else as its facts have them.
func (s *Server) askedOfDesk(ctx context.Context) (state.FromDesk, string) {
	from, asked := s.deskTurn(ctx)
	if from.Ref == "" || asked != "" {
		return from, asked
	}
	desk, ok := s.opts.State.RunningDesk()
	if !ok {
		return from, ""
	}
	q, err := s.opts.State.Facts(desk.Agent.ID)
	if err != nil {
		return from, ""
	}
	q.Since = from.Turn
	reading, cancel := context.WithTimeout(ctx, deskWait)
	defer cancel()
	f, err := s.opts.Node.Facts(reading, q)
	if err != nil || f.Prompt == nil {
		return from, ""
	}
	from.Prompt = f.Prompt.At
	return from, f.Prompt.Text
}

// cancelTask is POST /v1/tasks/{id}/cancel: 200 with the task called off, 409
// for one that doesn't wait any more.
func (s *Server) cancelTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.opts.State.CancelTask(id, s.opts.Now()); err != nil {
		s.taskRefused(w, r, err)
		return
	}
	s.hub.publish(s.opts.State.Seq())
	out, err := s.opts.State.Task(id)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.writeJSON(w, r, out.Task)
}

func (s *Server) taskRefused(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, state.ErrInvalid):
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
	case errors.Is(err, state.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
	case errors.Is(err, state.ErrTaskBegun), errors.Is(err, state.ErrWorking), errors.Is(err, state.ErrEnding), errors.Is(err, state.ErrCantEnd),
		errors.Is(err, state.ErrEnded):
		writeProblem(w, r, http.StatusConflict, problemTaskBegun, err.Error())
	case errors.Is(err, state.ErrChiefOff):
		writeProblem(w, r, http.StatusConflict, problemChiefOff, err.Error())
	case errors.Is(err, state.ErrKeyReused):
		writeProblem(w, r, http.StatusUnprocessableEntity, problemKeyReused, err.Error())
	case errors.Is(err, state.ErrTasksToday):
		writeProblem(w, r, http.StatusTooManyRequests, problemTaskCap, err.Error())
	default:
		s.serverError(w, r, err)
	}
}

// RunTasks starts the agents of the chief's tasks until ctx ends, each as its
// turn comes: one given now, one that a place or the task before it frees, and
// one that a daemon before this one left starting. It looks at every change to
// a task or to config.yaml, and after every poll. As ctx ends it waits for the
// starts under way, which leave their tasks to the next daemon.
func (s *Server) RunTasks(ctx context.Context) {
	var (
		g    sync.WaitGroup
		mu   sync.Mutex
		busy = map[string]bool{}      // the tasks whose starts are under way
		wait = map[string]time.Time{} // and until when another is left alone
	)
	defer g.Wait()
	for {
		due := s.opts.State.TasksDue(s.opts.Now())
		s.hub.publish(s.opts.State.Seq())
		var start []state.TaskStart
		mu.Lock()
		for _, t := range due {
			if !busy[t.ID] && !s.opts.Now().Before(wait[t.ID]) {
				busy[t.ID] = true
				start = append(start, t)
			}
		}
		mu.Unlock()
		if len(start) > 0 {
			env, envErr := s.recoveryEnv(ctx)
			for _, t := range start {
				g.Go(func() {
					told := s.startTaskRun(ctx, t, env, envErr)
					mu.Lock()
					defer mu.Unlock()
					delete(busy, t.ID)
					delete(wait, t.ID)
					if !told {
						wait[t.ID] = s.opts.Now().Add(taskAgain)
					}
				})
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-s.opts.State.TasksWait():
		case <-s.tasksSoon:
		}
	}
}

// startTaskRun starts t's agent in env (or not, for envErr), and records how
// that went: its agent, once attn sees it, or why it failed. It reports whether
// it could tell; where it couldn't, the task stays starting, its run on record,
// and is tried again under the same run, which attn's tmux starts once.
func (s *Server) startTaskRun(ctx context.Context, t state.TaskStart, env []string, envErr error) bool {
	s.working.Add(1)
	defer s.working.Add(-1)
	if cutShort(ctx) {
		return false
	}
	defer func() { s.hub.publish(s.opts.State.Seq()) }()
	if envErr != nil {
		s.taskFailed(t, causeLoginShell, "attn couldn't read your login shell's environment to start it in: "+firstLine(envErr.Error()))
		return true
	}
	starting, cancel := context.WithTimeout(ctx, startWait)
	defer cancel()
	started, err := s.startHostedTask(starting, t, env)
	if started {
		// The run the node saw brings the agent its task.
		s.Sync()
	}
	return err == nil
}

// startHostedTask records t's run and starts it, as startHosted does for any
// other. It reports whether it started; where the node says why it didn't, the
// task failed by the time the hosted runs are judged. An error is attn's own, or
// a start nothing is known of yet.
//
// A run started before and never reported on is in attn's tmux, which starts no
// second one under its id; or it ended there with nobody looking, or never
// started. Where the first left a conversation the agent goes on with that, its
// first message in it.
func (s *Server) startHostedTask(ctx context.Context, t state.TaskStart, env []string) (bool, error) {
	prompt, err := s.opts.State.TaskPrompt(t.ID)
	if err != nil {
		s.log.Warn("attn couldn't read a task to start its agent; trying again", "task", t.ID, "err", err)
		return false, err
	}
	run := node.RunSpec{ID: t.Run, Harness: t.Harness, Dir: t.Folder, Env: env, Begin: t.Session, Prompt: prompt}
	if t.Model != "" {
		run.Args = []string{"--model", t.Model}
	}
	if s.opts.Chief != nil {
		tools, err := s.opts.Chief.TaskTools(t.Harness, t.ID)
		if err != nil {
			s.log.Warn("a task's agent starts without the tool that writes its card", "task", t.ID, "err", err)
		}
		run.Args = append(run.Args, tools...)
	}
	starts := s.startLock(model.HostLocal)
	starts.RLock()
	defer starts.RUnlock()
	defer signal(s.judgeSoon)
	if why := s.folderCheck(state.Resume{Dir: t.Folder}); why.Text != "" {
		s.taskFailed(t, why.Cause, why.Text)
		return false, nil
	}
	switch err := s.opts.State.BeginHosted(run, s.opts.Now()); {
	case errors.Is(err, state.ErrChiefHome):
		s.taskFailed(t, causeChiefHome, err.Error())
		return false, nil
	case err != nil:
		s.log.Warn("attn couldn't record the run of a task's agent; trying again", "task", t.ID, "err", err)
		return false, err
	}
	if t.Again {
		kept, err := s.opts.Node.Transcript(ctx, node.TranscriptQuery{Harness: t.Harness, SessionID: t.Session, Cwd: t.Folder, Limit: 1})
		if err == nil && !kept.Missing {
			run.Resume, run.Begin = t.Session, ""
		}
	}
	started, err := s.opts.Node.Start(ctx, run)
	s.opts.State.StartedOn(run.ID, started.Server, s.opts.Now())
	attrs := []any{"task", t.ID, "run", t.Run, "again", t.Again}
	switch {
	case errors.Is(err, context.Canceled):
		return false, err // the daemon stops
	case err != nil:
		cause, why := s.taskFailure(err, t, run)
		s.taskFailed(t, cause, why)
		return false, nil
	case started.Server == "" && started.Key == "":
		s.log.Warn("a task's agent didn't show; trying its run again", attrs...)
		return false, errTaskUnseen
	}
	s.log.Info("started a task's agent", attrs...)
	return true, nil
}

// firstMessage is what res's agent is told as its conversation begins afresh:
// its task's first message, where it is one of the chief's that never got it
// (a reboot while its Claude asked whether to trust the folder, say).
func (s *Server) firstMessage(res state.Resume) string {
	prompt, err := s.opts.State.FirstMessage(res.Op.Agent, res.Session)
	if err != nil {
		s.log.Warn("attn couldn't read what a task's agent is told first; it begins without it", "agent", res.Op.Agent, "err", err)
	}
	return prompt
}

// errTaskUnseen is a start the node said nothing of: neither its server nor its
// process.
var errTaskUnseen = errors.New("the run didn't show")

// taskFailure is why the node didn't start run, of task t: its cause, for the
// log, and in words for the chief and you.
func (s *Server) taskFailure(err error, t state.TaskStart, run node.RunSpec) (cause, why string) {
	switch {
	case errors.Is(err, node.ErrExited):
		return state.CauseExited, startExited(model.RunRequest{Harness: t.Harness, Dir: t.Folder, Args: run.Args}, model.HostLocal)
	case errors.Is(err, node.ErrNoHarness):
		return causeCantStart, s.noHarness(t.Harness, model.HostLocal)
	}
	r := s.resumeFailure(s.wordStart(err, t.Harness, model.HostLocal, t.Folder), state.Resume{Harness: t.Harness, Dir: t.Folder, Host: model.HostLocal}, run, false)
	return r.Cause, r.Text
}

// taskFailed records that t's agent didn't start, for why, and logs its cause.
func (s *Server) taskFailed(t state.TaskStart, cause, why string) {
	s.log.Warn("a task's agent didn't start", "task", t.ID, "run", t.Run, "cause", cause)
	s.opts.State.TaskFailed(t.ID, why, s.opts.Now())
}
