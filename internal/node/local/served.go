package local

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
)

// signInEvery is how often a host's node asks each harness whether it is
// signed in, or which accounts it has connected, besides at start, after a
// sign-in there and once one is installed.
const signInEvery = 10 * time.Minute

// oldAnswerStands is how long a harness's last answer stands once a sign-in
// there ended, while it is asked anew: after that attn can't tell.
const oldAnswerStands = 5 * time.Second

// missingEvery is how often it looks for one that isn't there, whose
// installer may have added its folder to the login shell's PATH since.
const missingEvery = time.Minute

// Served makes a node a host's, as attn node serve serves it: its runs
// start in the folder asked, which it checks is there (node.ErrNoFolder),
// or makes where the run says to (RunSpec.Create),
// in its login shell's environment, read anew for each, never one sent,
// and with attn's hooks first put in their harness where the run says to
// (RunSpec.Hooks); it asks each harness the Mac takes from it (SetTakes) for
// its sign-in (signInEvery, LookAtSignIn); and it refreshes no usage, which
// nothing reads of a host yet.
type Served struct {
	// LoginEnv reads the login shell's environment, bounded by the shell's
	// own timeout.
	LoginEnv func(context.Context) ([]string, error)
	// PutHooks puts attn's hooks in harness, in the login shell's
	// environment env; nil puts none.
	PutHooks func(ctx context.Context, harness string, env []string) error
}

// inPlace is spec as a served node starts it: in its folder, which must be
// there, and the login shell's environment. This Mac's node starts it as
// asked.
func (n *Node) inPlace(ctx context.Context, spec node.RunSpec) (node.RunSpec, error) {
	if n.served == nil {
		return spec, nil
	}
	if spec.Create {
		if err := os.MkdirAll(spec.Dir, 0o755); err != nil { //nolint:gosec // a project's folder, as mkdir makes it, less the umask
			return node.RunSpec{}, fmt.Errorf("%w: attn can't make it: %w", node.ErrNoFolder, err)
		}
	}
	switch info, err := os.Stat(spec.Dir); {
	case errors.Is(err, fs.ErrNotExist):
		return node.RunSpec{}, fmt.Errorf("%w: %s isn't there", node.ErrNoFolder, spec.Dir)
	case err != nil:
		return node.RunSpec{}, fmt.Errorf("%w: attn can't look at %s: %w", node.ErrNoFolder, spec.Dir, err)
	case !info.IsDir():
		return node.RunSpec{}, fmt.Errorf("%w: %s isn't a folder", node.ErrNoFolder, spec.Dir)
	}
	env, err := n.login(ctx)
	if err != nil {
		return node.RunSpec{}, fmt.Errorf("%w: attn can't read the login shell's environment to start it in: %w", node.ErrCantStart, err)
	}
	spec.Env = env
	return spec, nil
}

// login reads the login shell's environment, and tells each harness that is
// where that shell puts it.
func (n *Node) login(ctx context.Context) ([]string, error) {
	env, err := n.served.LoginEnv(ctx)
	if err != nil {
		return nil, err
	}
	for _, w := range n.watches {
		if h, ok := w.h.(harness.InLogin); ok {
			h.Login(n.completed(w.h.ID(), env))
		}
	}
	n.loginRead.Store(true)
	return env, nil
}

// inLogin has a served node's harnesses told where the login shell puts them, if
// none has been yet: one that just started may have a reply to see to before
// anything else reads that. A shell that can't be read leaves the harness to say
// what it lacks.
func (n *Node) inLogin(ctx context.Context) {
	if n.served == nil || n.loginRead.Load() {
		return
	}
	if _, err := n.login(ctx); err != nil {
		n.log.Warn("can't read the login shell's environment to ask about a harness's queue in", "err", err)
	}
}

// putHooks puts attn's hooks in spec's harness for its run, where spec says
// to and they aren't in it. One the harness refuses for anything but the want of
// them leaves its hooks as they were. A plugin that doesn't go in stops no start of
// a harness attn sees without it.
func (n *Node) putHooks(ctx context.Context, spec node.RunSpec) error {
	if !spec.Hooks || n.served == nil || n.served.PutHooks == nil {
		return nil
	}
	if h, ok := part[harness.Hooked](n, spec.Harness); !ok || h.HooksInstalled() {
		return nil
	}
	if _, _, err := n.runSpec(spec); err != nil && !errors.Is(err, node.ErrNoHooks) {
		return err
	}
	if err := n.served.PutHooks(ctx, spec.Harness, spec.Env); err != nil {
		if facts := model.HarnessFactsOf(spec.Harness); facts.Polled && facts.Plugin {
			n.log.Warn("a run starts without attn's plugin, which didn't go in its harness", "run", spec.ID, "harness", spec.Harness, "err", err)
			return nil
		}
		return fmt.Errorf("%w: %w", node.ErrCantStart, err)
	}
	n.log.Info("put attn's hooks in a harness for its run", "run", spec.ID, "harness", spec.Harness)
	return nil
}

// completed is env, the environment a command of harness id's would have, with
// what it needs beside it: as the harness says where it has a say
// (harness.Completes), else as Options.Complete does.
func (n *Node) completed(id string, env []string) []string {
	if h, ok := part[harness.Completes](n, id); ok {
		return h.Complete(env)
	}
	return n.complete(id, env)
}

// SetTakes tells a served node which harnesses, by id, the Mac following it
// takes: it looks at those and at Claude alone, and asks those alone for their
// sign-in, one taken anew at once, and none until the first is told. What it was
// told last stands while no Mac follows it.
func (n *Node) SetTakes(ids []string) {
	for _, w := range n.watches {
		if takes := slices.Contains(ids, w.h.ID()); w.taken.Swap(takes) != takes && takes {
			signal(w.signIn)
		}
	}
	n.told.Store(true) // after the flags: off reads it before them
	signal(n.kick)
}

// looksAt reports whether the node looks at w's harness: a served one at Claude
// and at what the Mac takes.
func (n *Node) looksAt(w *watch) bool {
	return n.served == nil || w.taken.Load() || w.h.ID() == model.HarnessClaude
}

// off reports whether a Mac has said that it doesn't take w's harness.
func (n *Node) off(w *watch) bool { return n.told.Load() && !n.looksAt(w) }

// letGo forgets all that the node knew of w's harness, if it is off still. Those of its
// runs that attn hosts haven't ended, so host isn't left to say that they have.
func (n *Node) letGo(w *watch) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, r := range w.runs {
		delete(n.hosted, r.Key)
		delete(n.hosted, r.Pane.Key)
	}
	if n.off(w) {
		w.health, w.hooks, w.runs, w.polled, w.unclaimed = node.HarnessHealth{Harness: w.h.ID()}, model.Hooks{}, nil, nil, nil
		w.heard, w.ending, w.ended, w.said = map[string]*heard{}, map[string]ending{}, map[string]ended{}, map[string]saidExit{}
		w.index()
	}
}

// LookAtSignIn has a served node ask each harness for its sign-in again, as
// one there ends, however it ended: the check under way, which may have
// looked before it did, is cut short, and what the harness worked out from the
// last sign-in is forgotten first (harness.Remembers).
func (n *Node) LookAtSignIn() {
	for _, w := range n.watches {
		w.signInEnded.Store(true)
		if cut := w.cutCheck.Load(); cut != nil {
			(*cut)()
		}
		signal(w.signIn)
	}
}

// AskSignIn has a served node ask harness id for its sign-in now, and returns
// once its health has the answer, which stands for unknown where attn can't read
// it.
func (n *Node) AskSignIn(ctx context.Context, id string) error {
	w := n.watchOf(id)
	if w == nil || n.served == nil || w.authed == nil && w.connected == nil {
		return fmt.Errorf("%w: %q", node.ErrNoHarness, id)
	}
	answered := make(chan struct{})
	n.mu.Lock()
	w.signInAsks = append(w.signInAsks, answered)
	n.mu.Unlock()
	signal(w.signIn)
	select {
	case <-answered:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("ask whether %s is signed in: %w", w.h.Name(), ctx.Err())
	}
}

// signedOut is node.ErrSignedOut where harness id says it isn't signed in: asked
// again where it said so last, as you may have signed it in since. One that
// can't tell isn't out.
func (n *Node) signedOut(ctx context.Context, id string) error {
	w := n.watchOf(id)
	out := func() bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		said := w.health.SignedIn
		return said != nil && !*said
	}
	if w == nil || !out() {
		return nil
	}
	if err := n.AskSignIn(ctx, id); err != nil {
		return err
	}
	if out() {
		return node.ErrSignedOut
	}
	return nil
}

// watchSignIns asks each harness for its sign-in until ctx ends, each on its
// own, so that a slow one holds up no other's.
func (n *Node) watchSignIns(ctx context.Context) {
	var asking sync.WaitGroup
	defer asking.Wait()
	for _, w := range n.watches {
		if w.authed != nil || w.connected != nil {
			asking.Go(func() { n.watchSignIn(ctx, w) })
		}
	}
}

// watchSignIn asks w's harness, while it is taken, for its sign-in at once,
// every signInEvery (missingEvery while it isn't there, or the login shell
// that says where can't be read), and whenever w.signIn says to.
func (n *Node) watchSignIn(ctx context.Context, w *watch) {
	why, ended := harness.AskedFor, false
	for {
		select {
		case <-w.signIn: // answered by the read below
		default:
		}
		n.mu.Lock()
		asks := w.signInAsks
		w.signInAsks = nil
		n.mu.Unlock()
		asking, cut := context.WithCancel(ctx)
		w.cutCheck.Store(&cut)
		ended = w.signInEnded.Swap(false) || ended
		if r, ok := w.h.(harness.Remembers); ok && ended {
			r.Forget()
		}
		next := signInEvery
		if w.taken.Load() {
			// A login shell not read may be why it isn't found, as on a machine
			// still booting.
			if err := n.readSignIn(asking, w, why, ended); errors.Is(err, node.ErrNotInstalled) || errors.Is(err, errNoLoginShell) {
				next = missingEvery
			}
		}
		cutShort := asking.Err() != nil
		cut()
		if cutShort && ctx.Err() == nil {
			// It told nothing of the sign-in that ended: asked again at once,
			// whether or not w.signIn still says to.
			why = harness.AskedFor
			n.mu.Lock()
			w.signInAsks = append(w.signInAsks, asks...)
			n.mu.Unlock()
			continue
		}
		for _, answered := range asks {
			close(answered)
		}
		ended = false
		select {
		case <-ctx.Done():
			return
		case <-time.After(next):
			// One that wasn't there to answer is still to.
			if next == signInEvery {
				why = harness.Routine
			}
		case <-w.signIn:
			why = harness.AskedFor
		}
	}
}

// readSignIn asks w's harness whether it is signed in, or which accounts it
// has connected, keeping its answer in its health; one it can't read is
// unknown, logged as it changes, and returned. Only the answer is logged,
// never what the harness printed. Where a sign-in there ended, what it said
// before stands for oldAnswerStands at most.
func (n *Node) readSignIn(ctx context.Context, w *watch, why harness.Reason, ended bool) error {
	n.mu.Lock()
	was, answered := w.signInSaid(), false
	n.mu.Unlock()
	if ended {
		old := time.AfterFunc(oldAnswerStands, func() {
			n.mu.Lock()
			defer n.mu.Unlock()
			if !answered {
				w.say(signIn{})
				signal(n.changed)
			}
		})
		defer old.Stop()
	}
	said, err := n.askSignIn(ctx, w, why)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	n.mu.Lock()
	answered = true
	w.say(said)
	n.mu.Unlock()
	switch {
	case errors.Is(err, node.ErrNotInstalled):
	case err != nil && was.signedIn != nil:
		w.log.Warn("can't tell whether the harness is signed in", "harness", w.h.ID(), "err", harness.WhyUnknown(err))
	case err != nil:
		w.log.Debug("can't tell whether the harness is signed in", "harness", w.h.ID(), "err", harness.WhyUnknown(err))
	case !reflect.DeepEqual(was, said):
		args := []any{"harness", w.h.ID(), "signed_in", *said.signedIn, "method", said.method}
		if said.accounts != nil {
			args = append(args, "accounts", said.accounts.Count, "to", said.accounts.To)
		}
		w.log.Info("the harness's sign-in", args...)
	}
	signal(n.changed)
	return err
}

// signIn is what a harness says of its sign-in; its zero value is unknown.
type signIn struct {
	signedIn *bool
	method   string
	accounts *model.HostAccounts
}

// signInSaid is what w's harness last said, as its health has it, and say
// has its health say s. Callers hold mu.
func (w *watch) signInSaid() signIn {
	return signIn{w.health.SignedIn, w.health.Method, w.health.Accounts}
}

func (w *watch) say(s signIn) {
	w.health.SignedIn, w.health.Method, w.health.Accounts = s.signedIn, s.method, s.accounts
}

// errNoLoginShell is a login shell whose environment couldn't be read.
var errNoLoginShell = errors.New("read the login shell's environment")

// askSignIn asks w's harness for its sign-in, in the environment its agents
// start in.
func (n *Node) askSignIn(ctx context.Context, w *watch, why harness.Reason) (signIn, error) {
	env, err := n.login(ctx)
	if err != nil {
		// The exit is told, not wrapped: it would read as the harness's own.
		return signIn{}, &harness.NoAnswer{Err: fmt.Errorf("%w: %s", errNoLoginShell, procutil.ExitCause(err))}
	}
	env = n.completed(w.h.ID(), env)
	if w.connected == nil {
		auth, err := w.authed.Auth(ctx, env, why)
		if err != nil {
			return signIn{}, err
		}
		return signIn{signedIn: &auth.SignedIn, method: auth.How()}, nil
	}
	accounts, err := w.connected.Accounts(ctx, env)
	if err != nil {
		return signIn{}, err
	}
	return signIn{signedIn: &accounts.Models, accounts: &model.HostAccounts{Count: accounts.Count, To: accounts.To}}, nil
}
