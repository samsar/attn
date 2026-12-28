package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/config"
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
	// hostStartWait is startWait on a host, whose node also reads its login
	// shell's environment (5s at most), may put attn's hooks in, and has
	// OpenCode's server started first. It too stays under the client's.
	hostStartWait = 13 * time.Second
	// signInAsk is how much of either wait a host has to say again whether its
	// harness is signed in: its login shell's environment, and the harness's own
	// answer, a second or two.
	signInAsk = 6 * time.Second
)

// waitOn is how long a start on host waits for its node to see it.
func waitOn(host string) time.Duration {
	if host == model.HostLocal {
		return startWait
	}
	return hostStartWait
}

// startRun starts a harness (the one asked for, else the default) in the
// runtime of the host asked for (this Mac where none is) as a run attn
// hosts, and answers once the node sees its process, with the agent, or
// after startWait (hostStartWait on a host) without it, and whether to ask
// for a star, as the board says it. A harness the host doesn't run is refused (409 no-harness), as
// are arguments the harness can't start with (400 bad-request), and, on a
// host, a harness that says it isn't signed in (409 signed-out) or a host
// that isn't answering (503 host-not-answering), with nothing recorded; one
// that stops answering meanwhile is that too, its run recorded, since it may
// have started. A
// harness that can't start now says why (503 can't-start: OpenCode missing,
// or attn's plugin in it, on a host 409 no-hooks, where a request may have
// it put in first), its run recorded and ended unstarted.
// A run on a host starts in its own login shell's environment: a request
// carrying one is refused, and its folder is the host's to check. A folder
// that isn't there is made where the request says create, once nothing else
// refuses the start: here on this Mac, by its node on a host. The
// Idempotency-Key header is required so a client can always retry: a start
// under an already taken key starts nothing new.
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
	host := cmp.Or(req.Host, model.HostLocal)
	if err == nil {
		err = checkRun(req, host)
	}
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	s.looked(r)
	// The wait ends when its client leaves, or when the daemon begins to stop,
	// which would otherwise wait it out.
	ctx, cancel := context.WithTimeout(r.Context(), waitOn(host))
	defer cancel()
	stopWatching := context.AfterFunc(s.stopping, cancel)
	defer stopWatching()
	harness := cmp.Or(req.Harness, s.opts.State.DefaultHarness())
	if !s.startsOn(ctx, w, r, host, harness) {
		return
	}
	if c, ok := s.opts.Node.(node.Carrier); ok {
		if why, known := c.Refuses(harness, req.Args); known && why != "" {
			writeProblem(w, r, http.StatusBadRequest, problemBadRequest, why)
			return
		}
	}
	replaces, replacing := s.replacing(host, harness)
	if req.Create && host == model.HostLocal {
		if err := os.MkdirAll(req.Dir, 0o755); err != nil { //nolint:gosec // a project's folder, as mkdir makes it, less the umask
			writeProblem(w, r, http.StatusBadRequest, problemBadRequest, "attn can't make the folder: "+err.Error())
			return
		}
	}
	id := state.RunID(key)
	if host != model.HostLocal {
		id = node.OnHost(host, id)
	}
	started, err := s.startHosted(ctx, node.RunSpec{ID: id, Harness: harness, Dir: req.Dir, Args: req.Args, Env: req.Env, Hooks: req.Hooks, Create: req.Create && host != model.HostLocal})
	err = s.wordStart(err, harness, host, req.Dir)
	switch {
	case errors.Is(err, node.ErrNoHarness):
		writeProblem(w, r, http.StatusConflict, problemNoHarness, s.noHarness(harness, host))
		return
	case errors.Is(err, state.ErrChiefHome):
		writeProblem(w, r, http.StatusConflict, problemChiefHome, err.Error())
		return
	case errors.Is(err, node.ErrNoFolder):
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, fmt.Sprintf("dir isn't a folder on %s: %s", host, firstLine(err.Error())))
		return
	case errors.Is(err, node.ErrNotAnswering):
		s.notAnswering(w, r, err)
		return
	case errors.Is(err, node.ErrNoHooks) && host != model.HostLocal:
		writeProblem(w, r, http.StatusConflict, problemNoHooks, err.Error())
		return
	case errors.Is(err, node.ErrCantStart):
		writeProblem(w, r, http.StatusServiceUnavailable, problemCantStart, err.Error())
		return
	case errors.Is(err, node.ErrExited):
		req.Harness = harness
		writeProblem(w, r, http.StatusUnprocessableEntity, problemExited, startExited(req, host))
		return
	case err != nil:
		s.serverError(w, r, fmt.Errorf("start run %s: %w", id, err))
		return
	}
	s.Sync()
	res := model.RunResult{Run: model.HostedRun{ID: id, Runtime: model.RuntimeTmux, Dir: req.Dir}, Harness: harness, AskStar: s.askStar(r.Context())}
	if replacing {
		res.Replaces = &replaces
	}
	if started.Key != "" {
		if a, ok := s.opts.State.AgentOfRun(started.Key); ok {
			res.Agent = &a
		}
	}
	s.writeJSONStatus(w, r, http.StatusCreated, res)
}

// startsOn reports whether host can start a run of harness now, answering
// why not when it can't: a harness it doesn't run, one attn starts nowhere yet, or
// on no host, a host that isn't answering, or one there that says it is signed out.
func (s *Server) startsOn(ctx context.Context, w http.ResponseWriter, r *http.Request, host, harness string) bool {
	switch on, found := s.hostStatus(host); {
	case !found:
		writeProblem(w, r, http.StatusNotFound, problemNotFound, fmt.Sprintf("attn holds no host %s: attn host list lists them", host))
	case host != model.HostLocal && model.HarnessFactsOf(harness).LocalOnly:
		writeProblem(w, r, http.StatusConflict, problemNoHarness, model.LocalOnlyWords(harness))
	case host != model.HostLocal && on.State != model.HostConnected:
		s.notAnswering(w, r, fmt.Errorf("%w: %s", node.ErrNotAnswering, offlineWords(on)))
	case !s.runsOn(host, harness):
		writeProblem(w, r, http.StatusConflict, problemNoHarness, s.noHarness(harness, host))
	case model.HarnessFactsOf(harness).Watched:
		writeProblem(w, r, http.StatusServiceUnavailable, problemCantStart, model.WatchedWords(harness))
	case s.signedOutStill(ctx, on, harness):
		writeProblem(w, r, http.StatusConflict, problemSignedOut, s.signedOutWords(on.Name, harness))
	default:
		return true
	}
	return false
}

// signInAsker is a host's node that can be asked for a harness's sign-in now
// (wire.Remote).
type signInAsker interface {
	AskSignIn(ctx context.Context, harness string) error
}

// signedOutStill reports whether harness on host on, which last said that it
// isn't signed in, or has no model to run, still says so: its node, which looks
// only every few minutes, asks it again, as you may have signed it in there
// yourself since. One that can't be asked is as it last said.
func (s *Server) signedOutStill(ctx context.Context, on model.Host, harness string) bool {
	if !on.SignedOut(harness) {
		return false
	}
	n, _ := s.hostNode(on.Name)
	asks, ok := n.(signInAsker)
	if !ok {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, signInAsk)
	defer cancel()
	if err := asks.AskSignIn(ctx, harness); err != nil {
		s.log.Info("can't ask a host again whether a harness is signed in", "host", on.Name, "harness", harness, "err", err)
		return true
	}
	now, held := s.hostStatus(on.Name)
	return !held || now.SignedOut(harness)
}

// startError is a failure to start on a host in words that say how to put it
// right there, which the node, not knowing its host's name, can't; it wraps
// the node's.
type startError struct {
	words string
	err   error
}

func (e *startError) Error() string { return e.words }
func (e *startError) Unwrap() error { return e.err }

// wordStart is err, of a start of harness on host, saying how to put right
// what the harness lacks there: a new agent's in dir, or, with dir "", a
// resume's, which has no command that puts hooks in; any other as it is.
func (s *Server) wordStart(err error, harness, host, dir string) error {
	name := s.harnessName(harness)
	switch {
	case errors.Is(err, node.ErrNotInstalled):
		return &startError{model.HostHarness{ID: harness, Name: name}.MissingWords(host), err}
	case errors.Is(err, node.ErrNoHooks):
		command := fmt.Sprintf("attn host add %s --hooks", host)
		if dir != "" {
			command = model.RunRequest{Host: host, Harness: harness, Dir: dir, Hooks: true}.NewCommand()
		}
		facts := model.HarnessFactsOf(harness)
		return &startError{fmt.Sprintf("attn's %s %s in %s on %s, so attn wouldn't see its agents: %s puts %s in",
			facts.HooksWord(), facts.Agree("isn't", "aren't"), name, host, command, facts.Agree("it", "them")), err}
	}
	return err
}

// hostStatus is host as GET /v1/hosts shows it; false for a host the daemon
// doesn't hold.
func (s *Server) hostStatus(host string) (model.Host, bool) {
	for _, h := range s.hostList() {
		if h.Name == host {
			return h, true
		}
	}
	return model.Host{}, false
}

// offlineWords says a host isn't answering, as its agents' cards do: box
// offline since 14:02 (why).
func offlineWords(h model.Host) string {
	words := fmt.Sprintf("%s offline since %s", h.Name, h.Since.Local().Format(time.TimeOnly))
	if h.Why != "" {
		words += " (" + h.Why + ")"
	}
	return words
}

// signedOutWords says that harness on host says it isn't signed in, or has no
// model to run, and what signs it in.
func (s *Server) signedOutWords(host, harness string) string {
	command := model.SignInCommand(host, harness)
	if model.HarnessFactsOf(harness).Accounts {
		return fmt.Sprintf("%s on %s has no account connected, and no model to run: %s connects one", s.harnessName(harness), host, command)
	}
	return fmt.Sprintf("%s on %s isn't signed in: %s signs it in", s.harnessName(harness), host, command)
}

// startExited says that req's run ended as it began, on host, and, where attn
// knows its harness's command, how to see why.
func startExited(req model.RunRequest, host string) string {
	h := model.HarnessWordsOf(req.Harness)
	exited := h.Word + " exited as it started"
	if h.Command == "" {
		return exited
	}
	return exited + "; to see why, run it in a terminal" + onHostWords(host) + ": " + req.Command()
}

// onHostWords names host after "in a terminal", where it isn't this Mac.
func onHostWords(host string) string {
	if host == model.HostLocal {
		return ""
	}
	return " on " + host
}

// startHosted records run, then starts it, as attn new asks. Recording first,
// with what a resume needs, means attn.db knows every run attn's tmux hosts,
// and then the server it started on. All of it happens while its host's
// hosted runs aren't being judged; they are judged once it has started.
func (s *Server) startHosted(ctx context.Context, run node.RunSpec) (node.Started, error) {
	starts := s.startLock(runHost(run.ID))
	starts.RLock()
	defer starts.RUnlock()
	defer signal(s.judgeSoon)
	if err := s.opts.State.BeginHosted(run, s.opts.Now()); err != nil {
		return node.Started{}, err
	}
	started, err := s.opts.Node.Start(ctx, run)
	s.opts.State.StartedOn(run.ID, started.Server, s.opts.Now())
	if host := runHost(run.ID); err == nil && host != model.HostLocal && started.Server == "" && started.Key == "" {
		return started, fmt.Errorf("%w: %s didn't say within %s whether the agent started; the board shows it if it did", node.ErrNotAnswering, host, waitOn(host))
	}
	return started, err
}

// replacing says whether a start of harness on host replaces its running
// server, as this Mac's status says, or the host's node.
func (s *Server) replacing(host, harness string) (model.ServerReplaced, bool) {
	if host != model.HostLocal {
		on, _ := s.hostStatus(host)
		there, _ := on.Harness(harness)
		return there.Replacing()
	}
	for _, h := range s.opts.State.Status(s.opts.Now()).Harnesses {
		if h.ID == harness {
			return h.Replacing()
		}
	}
	return model.ServerReplaced{}, false
}

// runs reports whether this Mac's node runs the harness of id.
func (s *Server) runs(id string) bool {
	return slices.ContainsFunc(s.opts.Node.Info().Harnesses, func(h node.HarnessInfo) bool { return h.ID == id })
}

// runsOn reports whether host's node runs the harness of id: this Mac's as
// its handshake says, a host's as it last said.
func (s *Server) runsOn(host, id string) bool {
	if host == model.HostLocal {
		return s.runs(id)
	}
	on, _ := s.hostStatus(host)
	_, ok := on.Harness(id)
	return ok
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

// noHarness says that host's node doesn't run harness id, and, on this Mac,
// which harnesses it runs.
func (s *Server) noHarness(id, host string) string {
	if host != model.HostLocal {
		return fmt.Sprintf("attn doesn't run %q on %s", id, host)
	}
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

// checkRun refuses a run attn can't start on host as asked: a directory
// that isn't an absolute path, or, on this Mac, an existing one (tmux would
// silently start in the home directory instead) or one to create; an environment entry that
// isn't NAME=value, or any on a host, whose runs start in its own login
// shell's; hooks to put in on this Mac.
func checkRun(req model.RunRequest, host string) error {
	if !filepath.IsAbs(req.Dir) {
		return fmt.Errorf("dir must be an absolute directory, not %q", req.Dir)
	}
	switch {
	case host != model.HostLocal && !config.ValidHostName(host):
		return fmt.Errorf("host %q isn't a host's name", host)
	case host != model.HostLocal && len(req.Env) > 0:
		return fmt.Errorf("a run on %s starts in its login shell's environment there: send no env", host)
	case host == model.HostLocal && req.Hooks:
		return errors.New("hooks puts attn's hooks in a harness on a host: on this machine, attn install hooks does")
	case host == model.HostLocal:
		switch info, err := os.Stat(req.Dir); {
		case req.Create && errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return fmt.Errorf("dir: %w", err)
		case !info.IsDir():
			return fmt.Errorf("dir %s isn't a directory", req.Dir)
		}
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
