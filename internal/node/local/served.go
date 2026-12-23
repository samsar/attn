package local

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/samsar/attn/internal/node"
)

// signInEvery is how often a host's node asks each harness whether it is
// signed in, besides at start and after a sign-in there.
const signInEvery = 10 * time.Minute

// Served makes a node a host's, as attn node serve serves it: its runs
// start in the folder asked, which it checks is there (node.ErrNoFolder),
// or makes where the run says to (RunSpec.Create),
// in its login shell's environment, read anew for each, never one sent;
// it asks each harness whether it is signed in at start, every
// signInEvery and once a sign-in there ends (LookAtSignIn); and it
// refreshes no usage, which nothing reads of a host yet.
type Served struct {
	// LoginEnv reads the login shell's environment, bounded by the shell's
	// own timeout.
	LoginEnv func(context.Context) ([]string, error)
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
	env, err := n.served.LoginEnv(ctx)
	if err != nil {
		return node.RunSpec{}, fmt.Errorf("%w: attn can't read the login shell's environment to start it in: %w", node.ErrCantStart, err)
	}
	spec.Env = env
	return spec, nil
}

// LookAtSignIn has a served node ask each harness again whether it is
// signed in, as a sign-in there ends.
func (n *Node) LookAtSignIn() {
	select {
	case n.signIn <- struct{}{}:
	default:
	}
}

// watchSignIn asks each harness whether it is signed in until ctx ends: at
// once, every signInEvery, and whenever LookAtSignIn asks.
func (n *Node) watchSignIn(ctx context.Context) {
	every := time.NewTicker(signInEvery)
	defer every.Stop()
	for {
		n.readSignIns(ctx)
		select {
		case <-ctx.Done():
			return
		case <-every.C:
		case <-n.signIn:
		}
	}
}

// readSignIns asks each harness that says whether it is signed in, keeping
// its answer in its health; one it can't read is unknown, logged as it
// changes. Only the answer is logged, never what the harness printed.
func (n *Node) readSignIns(ctx context.Context) {
	for _, w := range n.watches {
		if w.authed == nil {
			continue
		}
		auth, err := w.authed.Auth(ctx)
		if ctx.Err() != nil {
			return
		}
		n.mu.Lock()
		h := &w.health
		was := h.SignedIn
		h.SignedIn, h.Method = nil, ""
		if err == nil {
			h.SignedIn, h.Method = &auth.SignedIn, auth.Method
		}
		n.mu.Unlock()
		switch {
		case err != nil && was != nil:
			w.log.Warn("can't tell whether the harness is signed in", "harness", w.h.ID(), "err", err)
		case err == nil && (was == nil || *was != auth.SignedIn):
			w.log.Info("the harness's sign-in", "harness", w.h.ID(), "signed_in", auth.SignedIn, "method", auth.Method)
		}
		select {
		case n.changed <- struct{}{}:
		default:
		}
	}
}
