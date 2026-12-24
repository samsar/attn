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
)

// signInEvery is how often a host's node asks each harness whether it is
// signed in, or which accounts it has connected, besides at start, after a
// sign-in there and once one is installed.
const signInEvery = 10 * time.Minute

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
			h.Login(n.complete(w.h.ID(), env))
		}
	}
	return env, nil
}

// putHooks puts attn's hooks in spec's harness for its run, where spec says
// to and they aren't in it.
func (n *Node) putHooks(ctx context.Context, spec node.RunSpec) error {
	if !spec.Hooks || n.served == nil || n.served.PutHooks == nil {
		return nil
	}
	if h, ok := part[harness.Hooked](n, spec.Harness); !ok || h.HooksInstalled() {
		return nil
	}
	if err := n.served.PutHooks(ctx, spec.Harness, spec.Env); err != nil {
		return fmt.Errorf("%w: %w", node.ErrCantStart, err)
	}
	n.log.Info("put attn's hooks in a harness for its run", "run", spec.ID, "harness", spec.Harness)
	return nil
}

// SetTakes tells a served node which harnesses, by id, the Mac following it
// takes. It asks no other for its sign-in, one switched off there among them,
// and one taken anew at once; none until the first is told.
func (n *Node) SetTakes(ids []string) {
	for _, w := range n.watches {
		if takes := slices.Contains(ids, w.h.ID()); w.taken.Swap(takes) != takes && takes {
			signal(w.signIn)
		}
	}
}

// LookAtSignIn has a served node ask each harness for its sign-in again, as
// one there ends.
func (n *Node) LookAtSignIn() {
	for _, w := range n.watches {
		signal(w.signIn)
	}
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
// that says where can't be read), and whenever
// w.signIn says to.
func (n *Node) watchSignIn(ctx context.Context, w *watch) {
	for {
		select {
		case <-w.signIn: // answered by the read below
		default:
		}
		next := signInEvery
		if w.taken.Load() {
			// A login shell not read may be why it isn't found, as on a machine
			// still booting.
			if err := n.readSignIn(ctx, w); errors.Is(err, node.ErrNotInstalled) || errors.Is(err, errNoLoginShell) {
				next = missingEvery
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(next):
		case <-w.signIn:
		}
	}
}

// readSignIn asks w's harness whether it is signed in, or which accounts it
// has connected, keeping its answer in its health; one it can't read is
// unknown, logged as it changes, and returned. Only the answer is logged,
// never what the harness printed.
func (n *Node) readSignIn(ctx context.Context, w *watch) error {
	said, err := n.askSignIn(ctx, w)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	n.mu.Lock()
	h := &w.health
	was := signIn{h.SignedIn, h.Method, h.Accounts}
	h.SignedIn, h.Method, h.Accounts = said.signedIn, said.method, said.accounts
	n.mu.Unlock()
	switch {
	case errors.Is(err, node.ErrNotInstalled):
	case err != nil && was.signedIn != nil:
		w.log.Warn("can't tell whether the harness is signed in", "harness", w.h.ID(), "err", err)
	case err != nil:
		w.log.Debug("can't tell whether the harness is signed in", "harness", w.h.ID(), "err", err)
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

// errNoLoginShell is a login shell whose environment couldn't be read.
var errNoLoginShell = errors.New("read the login shell's environment")

// askSignIn asks w's harness for its sign-in.
func (n *Node) askSignIn(ctx context.Context, w *watch) (signIn, error) {
	if w.connected == nil {
		auth, err := w.authed.Auth(ctx)
		if err != nil {
			return signIn{}, err
		}
		return signIn{signedIn: &auth.SignedIn, method: auth.Method}, nil
	}
	env, err := n.login(ctx)
	if err != nil {
		return signIn{}, fmt.Errorf("%w: %w", errNoLoginShell, err)
	}
	accounts, err := w.connected.Accounts(ctx, n.complete(w.h.ID(), env))
	if err != nil {
		return signIn{}, err
	}
	return signIn{signedIn: &accounts.Models, accounts: &model.HostAccounts{Count: accounts.Count, To: accounts.To}}, nil
}
