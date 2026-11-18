package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

const (
	// maxRunBody caps a run's request: a directory, Claude's arguments, and a
	// shell's environment, a few KiB.
	maxRunBody = 1 << 20
	// startWait bounds how long a run start waits for the node to see it: Claude
	// lists its session within a second or two, and the node polls every 2s
	// while it waits. It stays under the client's request timeout.
	startWait = 8 * time.Second
)

// startRun starts a harness (the one asked for, else the default) in the
// node's runtime as a run attn hosts, and answers once the node sees its
// process, with the agent, or after startWait without it. A harness the node
// doesn't run is refused (409 no-harness), as is one attn only observes (503
// can't-start: OpenCode), with nothing recorded. The Idempotency-Key header
// is required so a client can always retry: a start under an already taken
// key starts nothing new.
func (s *Server) startRun(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Idempotency-Key")
	if !idempotencyKey.MatchString(key) {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest,
			"an Idempotency-Key header of 1 to 128 letters, digits and ._:- is required")
		return
	}
	var req model.RunRequest
	body, err := readBody(w, r, maxRunBody)
	if err == nil {
		err = decodeBody(r, body, &req)
	}
	if err == nil {
		err = checkRun(req)
	}
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	s.looked(r)
	// The wait ends when its client leaves, or when the daemon begins to stop,
	// which would otherwise wait it out.
	ctx, cancel := context.WithTimeout(r.Context(), startWait)
	defer cancel()
	stopWatching := context.AfterFunc(s.stopping, cancel)
	defer stopWatching()
	harness := cmp.Or(req.Harness, s.opts.State.DefaultHarness())
	switch {
	case !s.runs(harness):
		writeProblem(w, r, http.StatusConflict, problemNoHarness, s.noHarness(harness))
		return
	case model.ObservedOnly(harness):
		// Refused before anything is recorded, as the harness's adapter would refuse
		// the start: a hosted run that never started would be judged lost.
		writeProblem(w, r, http.StatusServiceUnavailable, problemCantStart,
			fmt.Sprintf("%v: attn doesn't start %s agents yet", node.ErrCantStart, s.harnessName(harness)))
		return
	}
	id := state.RunID(key)
	started, err := s.startHosted(ctx, node.RunSpec{ID: id, Harness: harness, Dir: req.Dir, Args: req.Args, Env: req.Env})
	switch {
	case errors.Is(err, node.ErrNoHarness):
		writeProblem(w, r, http.StatusConflict, problemNoHarness, s.noHarness(harness))
		return
	case errors.Is(err, state.ErrChiefHome):
		writeProblem(w, r, http.StatusConflict, problemChiefHome, err.Error())
		return
	case errors.Is(err, node.ErrCantStart):
		writeProblem(w, r, http.StatusServiceUnavailable, problemCantStart, err.Error())
		return
	case errors.Is(err, node.ErrExited):
		writeProblem(w, r, http.StatusUnprocessableEntity, problemExited,
			"Claude exited as it started; to see why, run it in a terminal: "+req.Command())
		return
	case err != nil:
		s.serverError(w, r, fmt.Errorf("start run %s: %w", id, err))
		return
	}
	s.Sync()
	res := model.RunResult{Run: model.HostedRun{ID: id, Runtime: model.RuntimeTmux, Dir: req.Dir}}
	if started.Key != "" {
		if a, ok := s.opts.State.AgentOfRun(started.Key); ok {
			res.Agent = &a
		}
	}
	s.writeJSONStatus(w, r, http.StatusCreated, res)
}

// startHosted records run, then starts it, as attn new asks. Recording first,
// with what a resume needs, means attn.db knows every run attn's tmux hosts,
// and then the server it started on. All of it happens while the hosted runs
// aren't being judged; they are judged once it has started.
func (s *Server) startHosted(ctx context.Context, run node.RunSpec) (node.Started, error) {
	s.starts.RLock()
	defer s.starts.RUnlock()
	defer signal(s.judgeSoon)
	if err := s.opts.State.BeginHosted(run, s.opts.Now()); err != nil {
		return node.Started{}, err
	}
	started, err := s.opts.Node.Start(ctx, run)
	s.opts.State.StartedOn(run.ID, started.Server, s.opts.Now())
	return started, err
}

// runs reports whether the node runs the harness of id.
func (s *Server) runs(id string) bool {
	return slices.ContainsFunc(s.opts.Node.Info().Harnesses, func(h node.HarnessInfo) bool { return h.ID == id })
}

// harnessName is the node's name for harness id, or id when the node runs no
// such harness.
func (s *Server) harnessName(id string) string {
	for _, h := range s.opts.Node.Info().Harnesses {
		if h.ID == id {
			return h.Name
		}
	}
	return id
}

// noHarness says that the node doesn't run harness id, and which harnesses
// it runs.
func (s *Server) noHarness(id string) string {
	return fmt.Sprintf("attn doesn't run %q here: it runs %s", id, s.runsWords())
}

// runsWords names the harnesses the node runs, by their ids.
func (s *Server) runsWords() string {
	harnesses := s.opts.Node.Info().Harnesses
	ids := make([]string, 0, len(harnesses))
	for _, h := range harnesses {
		ids = append(ids, h.ID)
	}
	return strings.Join(ids, ", ")
}

// checkEnv refuses an environment entry that isn't NAME=value.
func checkEnv(env []string) error {
	for _, kv := range env {
		if name, _, ok := strings.Cut(kv, "="); !ok || name == "" || strings.ContainsRune(kv, 0) {
			return fmt.Errorf("env takes NAME=value entries, not %q", kv)
		}
	}
	return nil
}

// checkRun refuses a run attn can't start as asked: a directory that isn't
// an existing absolute path (tmux would silently start in the home directory
// instead), or an environment entry that isn't NAME=value.
func checkRun(req model.RunRequest) error {
	switch info, err := os.Stat(req.Dir); {
	case !filepath.IsAbs(req.Dir):
		return fmt.Errorf("dir must be an absolute directory, not %q", req.Dir)
	case err != nil:
		return fmt.Errorf("dir: %w", err)
	case !info.IsDir():
		return fmt.Errorf("dir %s isn't a directory", req.Dir)
	}
	if err := checkEnv(req.Env); err != nil {
		return err
	}
	for _, a := range req.Args {
		if strings.ContainsRune(a, 0) {
			return errors.New("args can't hold a NUL")
		}
	}
	return nil
}
