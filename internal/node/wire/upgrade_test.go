package wire_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/version"
)

const (
	oldHash = "0000000000000000000000000000000000000000000000000000000000000000"
	newHash = "1111111111111111111111111111111111111111111111111111111111111111"
	// thisAttn is the Mac's attn id, and otherAttn another's.
	thisAttn  = "c-0123456789ab"
	otherAttn = "c-ba9876543210"
)

// sshHost is a host attn puts itself on: a node served for each build's
// hash, the Remote dialing the one the host runs, and an Upgrade that puts
// newHash there, or fails, as the test sets.
type sshHost struct {
	remote *wire.Remote
	mu     sync.Mutex
	runs   string // the hash the host's node runs; "" for no attn there
	nodes  map[string]*memListener
	// upgrades counts Upgrade's calls; hold, when set, holds each until it
	// is closed; fail fails each with it.
	upgrades int
	hold     chan struct{}
	fail     error
	dialErr  error
	// keep leaves the host's node as it was after an upgrade. asked holds
	// the host's state as each Upgrade began.
	keep  bool
	asked []model.HostState
	// version and path, when set, are this Mac's version and its Linux
	// build's path.
	version, path string
	// byCommand says it is reached as attn doesn't put itself on.
	byCommand bool
}

// sshHello is the handshake of a node of hash, at version, following attn.
func sshHello(n node.Node, hash, v, follows string) wire.Hello {
	h := hello(n)
	h.Hash, h.Version, h.OS, h.Arch = hash, v, "linux", "amd64"
	if follows != "" {
		h.Log = &node.LogInfo{Epoch: "e", Follows: follows}
	}
	return h
}

// newSSHHost serves a node of oldHash (handshake old) and of newHash
// (fresh, nil for this build's), and a Remote expecting newHash on
// linux/amd64, the host running runs and changed by setup before the
// Remote runs.
func newSSHHost(t *testing.T, old wire.Hello, fresh *wire.Hello, runs string, setup ...func(*sshHost)) *sshHost {
	t.Helper()
	h := &sshHost{runs: runs, nodes: map[string]*memListener{oldHash: newMemListener(), newHash: newMemListener()}}
	for _, f := range setup {
		f(h)
	}
	n := newFakeNode()
	if fresh == nil {
		this := sshHello(n, newHash, version.Version, "")
		fresh = &this
	}
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	for hash, hello := range map[string]wire.Hello{oldHash: old, newHash: *fresh} {
		srv := wire.NewServer(n, hello, discard)
		running.Go(func() { _ = srv.Serve(ctx, h.nodes[hash]) })
	}
	h.remote = wire.NewRemote(wire.RemoteOptions{
		Name: "box", Kind: model.HostKindSSH, SSH: "dev@box", Conn: h, Version: cmp.Or(h.version, version.Version), Commit: version.Commit,
		Attn: thisAttn, Log: discard,
		Expect: func(goos, arch string) (string, string, bool) {
			return newHash, cmp.Or(h.path, "/Users/test/bin/attn-linux-amd64"), goos == "linux" && arch == "amd64"
		},
		Upgrade:    h.upgrade,
		PutsItself: func() bool { return !h.byCommand },
	})
	running.Go(func() { _ = h.remote.Run(ctx) })
	t.Cleanup(func() {
		cancel()
		running.Wait()
	})
	return h
}

func (h *sshHost) Dial(ctx context.Context) (io.ReadWriteCloser, error) {
	h.mu.Lock()
	runs, err := h.runs, h.dialErr
	h.mu.Unlock()
	switch {
	case err != nil:
		return nil, err
	case runs == "":
		return nil, fmt.Errorf("%w: sh: exec: attn: not found", wire.ErrNoAttn)
	}
	return h.nodes[runs].Dial(ctx)
}

// upgrade finds nothing of attn's there, saying no step, where fail says
// so; else it pushes the build.
func (h *sshHost) upgrade(ctx context.Context, step func(string)) error {
	state := h.remote.Status().State
	h.mu.Lock()
	h.upgrades++
	h.asked = append(h.asked, state)
	hold, fail := h.hold, h.fail
	h.mu.Unlock()
	if errors.Is(fail, wire.ErrNoAttn) {
		return fail
	}
	step("pushing the build")
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if fail != nil {
		return fail
	}
	h.mu.Lock()
	if !h.keep {
		h.runs = newHash
	}
	h.mu.Unlock()
	return nil
}

// set changes the host as change does, under its lock.
func (h *sshHost) set(change func(*sshHost)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	change(h)
}

func (h *sshHost) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.upgrades
}

// A node of another build is upgraded, judged by its hash even at this
// Mac's version and commit: the host is upgrading meanwhile, its agents
// offline saying so, then connected on the new build. An exec host's node
// of another hash but this build is taken as it is.
func TestAnotherBuildIsUpgraded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		hold := make(chan struct{})
		h := newSSHHost(t, sshHello(n, oldHash, version.Version, ""), nil, oldHash, func(h *sshHost) { h.hold = hold })
		up := awaitState(t, h.remote, model.HostUpgrading)
		want := model.HostUpgrade{To: version.Version + " (" + version.Commit + ")", Step: "pushing the build", Since: up.Upgrade.Since}
		if up.Upgrade == nil || *up.Upgrade != want || up.Why != "upgrading attn there" || up.SSH != "dev@box" || up.Kind != model.HostKindSSH {
			t.Errorf("upgrading: %+v, upgrade %+v", up, up.Upgrade)
		}
		if _, err := h.remote.Process(t.Context(), "pid:1:1"); !errors.Is(err, node.ErrNotAnswering) || !strings.Contains(err.Error(), "(upgrading attn there)") {
			t.Errorf("a call while it upgrades: %v", err)
		}
		if shown, _ := h.remote.Shown(); shown.Answering {
			t.Errorf("its runs shown while it upgrades: %+v", shown)
		}
		close(hold)
		connected := awaitState(t, h.remote, model.HostConnected)
		if connected.Node == nil || connected.Node.Hash != newHash || connected.Upgrade != nil || h.count() != 1 {
			t.Errorf("after: %+v, %d upgrades", connected, h.count())
		}

		exec := serve(t, newFakeNode(), sshHello(n, oldHash, version.Version, ""))
		if got := awaitState(t, exec.remote, model.HostConnected); got.Node.Hash != oldHash {
			t.Errorf("an exec host: %+v", got)
		}
	})
}

// A host reached as attn doesn't put itself on, a provider's machine
// reached by a command, is taken as an exec host is: its node of this
// build, of a system attn has no build for and another hash, never
// upgraded. Reached by ssh, the same node is refused.
func TestAHostAttnDoesntPutItselfOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mac := sshHello(newFakeNode(), oldHash, version.Version, "")
		mac.OS, mac.Arch = "darwin", "arm64"
		h := newSSHHost(t, mac, nil, oldHash, func(h *sshHost) { h.byCommand = true })
		if got := awaitState(t, h.remote, model.HostConnected); got.Node == nil || got.Node.Hash != oldHash || got.Node.OS != "darwin" || h.count() != 0 {
			t.Errorf("reached by a command: %+v, %d upgrades", got, h.count())
		}
		ssh := newSSHHost(t, mac, nil, oldHash)
		if got := awaitState(t, ssh.remote, model.HostRefused); !strings.Contains(got.Why, "box's node runs on darwin/arm64, for which this machine has no build of attn") {
			t.Errorf("reached by ssh: %+v", got)
		}
	})
}

// An upgrade that fails leaves the host refused, naming its step and
// why; the same build isn't tried again for 10 minutes, though the host
// is asked every minute.
func TestAnUpgradeFailingIsntRepeated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		h := newSSHHost(t, sshHello(n, oldHash, version.Version, ""), nil, oldHash,
			func(h *sshHost) { h.fail = errors.New("the host took no byte for 1m0s") })
		refused := awaitState(t, h.remote, model.HostRefused)
		if want := "refused: upgrading attn on box failed pushing the build: the host took no byte for 1m0s"; refused.Why != want ||
			refused.Upgrade == nil || refused.Upgrade.Failed != "the host took no byte for 1m0s" {
			t.Errorf("refused: %q, %+v; want %q", refused.Why, refused.Upgrade, want)
		}
		time.Sleep(5 * time.Minute)
		if got := h.remote.Status(); h.count() != 1 || !strings.Contains(got.Why, "attn tries again at") {
			t.Errorf("within 10 minutes: %d upgrades, %q", h.count(), got.Why)
		}
		h.set(func(h *sshHost) { h.fail = nil })
		time.Sleep(6 * time.Minute)
		if got := awaitState(t, h.remote, model.HostConnected); h.count() != 2 || got.Upgrade != nil {
			t.Errorf("after 10 minutes: %d upgrades, %+v", h.count(), got)
		}
	})
}

// A node another attn follows is that attn's to upgrade: refused, naming
// attn host take, never upgraded.
func TestNotAnotherAttnsNode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSSHHost(t, sshHello(newFakeNode(), oldHash, "0.9.0", otherAttn), nil, oldHash)
		refused := awaitState(t, h.remote, model.HostRefused)
		if want := "refused: box's node follows another attn (c-ba9876543210); attn host take box follows it from this machine"; refused.Why != want || h.count() != 0 {
			t.Errorf("%q, %d upgrades; want %q", refused.Why, h.count(), want)
		}
	})
}

// A node another attn installed (install.json's by, in its handshake)
// that no attn follows yet is that attn's too, as attn host add judges
// it: refused at this Mac's hash, so an attn whose node attn host take
// moved to another lets it go, and never upgraded at another. One this
// attn installed is taken; so is one an exec host reaches, but for the
// words.
func TestNotAnotherAttnsInstall(t *testing.T) {
	const want = "refused: box runs a node another attn put there (c-ba9876543210), which no attn follows yet: attn host take box follows it from this machine"
	installed := func(hash, by, follows string) wire.Hello {
		h := sshHello(newFakeNode(), hash, version.Version, follows)
		h.InstalledBy = by
		return h
	}
	for _, c := range []struct {
		name   string
		hello  wire.Hello
		runs   string
		why    string
		state  model.HostState
		before int
	}{
		{"this machine's build", installed(newHash, otherAttn, ""), newHash, want, model.HostRefused, 0},
		{"another build", installed(oldHash, otherAttn, ""), oldHash, want, model.HostRefused, 0},
		{"installed by this attn", installed(newHash, thisAttn, ""), newHash, "", model.HostConnected, 0},
		{"another build installed by this attn", installed(oldHash, thisAttn, ""), oldHash, "", model.HostConnected, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fresh := c.hello
				fresh.Hash = newHash
				h := newSSHHost(t, c.hello, &fresh, c.runs)
				got := awaitState(t, h.remote, c.state)
				if got.Why != c.why || h.count() != c.before {
					t.Errorf("%q, %d upgrades; want %q, %d", got.Why, h.count(), c.why, c.before)
				}
			})
		})
	}
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		hello := hello(n)
		hello.InstalledBy = otherAttn
		exec := serve(t, n, hello)
		got := awaitState(t, exec.remote, model.HostRefused)
		if want := "refused: box runs a node another attn put there (c-ba9876543210), which no attn follows yet: " +
			"to follow it from this machine, stop that node and remove node/log and node/install.json in its home"; got.Why != want {
			t.Errorf("an exec host: %q, want %q", got.Why, want)
		}
	})
}

// A node is the attn's its log follows, whoever installed it; else, while
// no attn follows it, its installer's.
func TestHelloOwner(t *testing.T) {
	for _, c := range []struct {
		name, follows, by, want string
		followed                bool
	}{
		{"followed", thisAttn, otherAttn, thisAttn, true},
		{"installed", "", otherAttn, otherAttn, false},
		{"neither", "", "", "", false},
	} {
		h := wire.Hello{InstalledBy: c.by}
		if c.follows != "" {
			h.Log = &node.LogInfo{Epoch: "e", Follows: c.follows}
		}
		if attn, followed := h.Owner(); attn != c.want || followed != c.followed {
			t.Errorf("%s: %q, %v; want %q, %v", c.name, attn, followed, c.want, c.followed)
		}
	}
	if attn, _ := (wire.Hello{Log: &node.LogInfo{Epoch: "e"}, InstalledBy: otherAttn}).Owner(); attn != otherAttn {
		t.Errorf("a log no attn follows: %q, want its installer", attn)
	}
}

// A node of the hash this Mac expects but another version is a Linux
// build left from another make build: refused, never pushed again. The
// remedy comes first, so the why's cut leaves it whole however long the
// build's path and the versions.
func TestAStaleLinuxBuild(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stale := sshHello(newFakeNode(), newHash, "0.9.0", "")
		h := newSSHHost(t, sshHello(newFakeNode(), oldHash, version.Version, ""), &stale, newHash)
		refused := awaitState(t, h.remote, model.HostRefused)
		if want := fmt.Sprintf("refused: box's node runs another make build's attn-linux-amd64: make build writes both, then attn daemon restart "+
			"(attn 0.9.0 (%s) there, this machine's %s (%s))", version.Commit, version.Version, version.Commit); refused.Why != want || h.count() != 0 {
			t.Errorf("%q, %d upgrades; want %q", refused.Why, h.count(), want)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		long := func(c string) string { return strings.Repeat(c, 30) }
		path := "/Users/someone/src/github.com/some/attn/bin/attn-linux-amd64"
		if len(path) != 60 || len(long("x")) != 30 {
			t.Fatalf("a path of %d, a version of %d", len(path), len(long("x")))
		}
		stale := sshHello(newFakeNode(), newHash, long("o"), "")
		h := newSSHHost(t, sshHello(newFakeNode(), oldHash, long("n"), ""), &stale, newHash, func(h *sshHost) {
			h.version, h.path = long("n"), path
		})
		refused := awaitState(t, h.remote, model.HostRefused)
		if !strings.Contains(refused.Why, "attn-linux-amd64: make build writes both, then attn daemon restart (") || h.count() != 0 {
			t.Errorf("%q, %d upgrades", refused.Why, h.count())
		}
		if !strings.HasSuffix(refused.Why, "…") {
			t.Errorf("%q: the why isn't cut, so its remedy wasn't put to the test", refused.Why)
		}
	})
}

// A dial that finds no attn asks the upgrade, which repairs an install of
// attn's own. One that finds nothing of attn's leaves the host offline,
// saying so, never upgrading, and is asked again only after 15 minutes,
// as attn host add puts it right; so is a login ssh won't make by itself.
func TestNoAttnThereAndNeedsYou(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		h := newSSHHost(t, sshHello(n, oldHash, version.Version, ""), nil, "")
		awaitState(t, h.remote, model.HostConnected)
		if h.count() != 1 {
			t.Errorf("a repair: %d upgrades", h.count())
		}
	})
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		h := newSSHHost(t, sshHello(n, oldHash, version.Version, ""), nil, "", func(h *sshHost) {
			h.fail = fmt.Errorf("%w: attn isn't on box: attn host add box ssh dev@box puts it there", wire.ErrNoAttn)
		})
		offline := awaitState(t, h.remote, model.HostOffline)
		if !strings.Contains(offline.Why, "attn host add box ssh dev@box puts it there") || offline.Upgrade != nil {
			t.Errorf("nothing of attn's: %+v", offline)
		}
		time.Sleep(14 * time.Minute)
		if got := h.count(); got != 1 {
			t.Errorf("asked %d times within 15 minutes", got)
		}
		time.Sleep(2 * time.Minute)
		h.set(func(h *sshHost) {
			if len(h.asked) != 2 || slices.Contains(h.asked, model.HostUpgrading) {
				t.Errorf("as each upgrade began: %q; want 2, none upgrading", h.asked)
			}
		})
		if got := h.remote.Status(); got.State != model.HostOffline || got.Upgrade != nil {
			t.Errorf("after the second: %+v", got)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		h := newSSHHost(t, sshHello(newFakeNode(), oldHash, version.Version, ""), nil, oldHash, func(h *sshHost) {
			h.dialErr = fmt.Errorf("%w: ssh can't log in to dev@box by itself", wire.ErrNeedsYou)
		})
		start := time.Now()
		offline := awaitState(t, h.remote, model.HostOffline)
		if !strings.HasPrefix(offline.Why, "needs you: ") {
			t.Errorf("a login: %q", offline.Why)
		}
		h.set(func(h *sshHost) { h.dialErr = nil })
		awaitStateFor(t, h.remote, model.HostConnected, 20*time.Minute)
		if waited := time.Since(start); waited < 15*time.Minute {
			t.Errorf("asked again after %s, want 15 minutes", waited)
		}
	})
}

// awaitStateFor waits up to wait for the host's state.
func awaitStateFor(t *testing.T, r *wire.Remote, state model.HostState, wait time.Duration) model.Host {
	t.Helper()
	deadline := time.Now().Add(wait)
	for {
		if h := r.Status(); h.State == state {
			return h
		}
		if time.Now().After(deadline) {
			t.Fatalf("host %+v, not %s after %s", r.Status(), state, wait)
		}
		time.Sleep(time.Second)
	}
}

// An upgrade that says it succeeded but leaves a node of another build is
// a failure, held as any other: never an upgrade at every dial.
func TestAnUpgradeThatChangesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSSHHost(t, sshHello(newFakeNode(), oldHash, version.Version, ""), nil, oldHash, func(h *sshHost) {
			h.keep = true
		})
		refused := awaitState(t, h.remote, model.HostRefused)
		if !strings.Contains(refused.Why, "still another build after its upgrade") || h.count() != 1 {
			t.Errorf("%q, %d upgrades", refused.Why, h.count())
		}
	})
}
