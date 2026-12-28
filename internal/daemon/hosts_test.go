package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/fleet"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/store"
)

// The command runs in the daemon's environment minus ATTN_HOME and the
// variables tying a process to a Claude session.
func TestHostEnv(t *testing.T) {
	env := HostEnv([]string{"PATH=/usr/bin", "ATTN_HOME=/Users/test/.attn", "CLAUDECODE=1", "OPENCODE_SESSION_ID=ses_1", "CLAUDE_CODE_ENTRYPOINT=cli", "HOME=/Users/test", "ATTN_LOG_LEVEL=debug"})
	if want := []string{"PATH=/usr/bin", "HOME=/Users/test", "ATTN_LOG_LEVEL=debug"}; !slices.Equal(env, want) {
		t.Errorf("env %q, want %q", env, want)
	}
}

// followed lists attn.db's followed agents, one per host, and after a "+"
// the hosts the control plane has log positions for: "+lab".
type followed []string

func (hosts followed) Followed(context.Context) ([]store.Followed, error) {
	agents := make([]store.Followed, 0, len(hosts))
	for _, h := range hosts {
		if !strings.HasPrefix(h, "+") {
			agents = append(agents, store.Followed{Agent: store.Agent{ID: "a-" + h, Host: h}, RunKey: h + "/pid:1:1"})
		}
	}
	return agents, nil
}

func (hosts followed) HostLogs(context.Context) ([]store.HostLog, error) {
	var logs []store.HostLog
	for _, h := range hosts {
		if name, ok := strings.CutPrefix(h, "+"); ok {
			logs = append(logs, store.HostLog{Host: name, Node: "n-0123456789ab", Epoch: "0a1b2c3d", Seq: 7})
		}
	}
	return logs, nil
}

// withHostsIn runs withHosts in home h with the given config.yaml, db
// following agents on the hosts it names.
func withHostsIn(t *testing.T, h home.Home, config string, db followed, logs io.Writer) (node.Node, *fleet.Fleet, node.Node) {
	t.Helper()
	if err := os.WriteFile(h.Config(), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	n := newGatedNode()
	served, hosts, _, err := withHosts(t.Context(), n, Options{Home: h, Executable: model.Executable{Path: os.Args[0]}}, db, time.Now(), testLogger(t, logs))
	if err != nil {
		t.Fatal(err)
	}
	return served, hosts, n
}

// Without hosts, the daemon serves its own node; with them, a fleet holds
// each, connecting. This attn's id is minted in the home (id, 0600) either
// way, and kept. The hosts list starts with this Mac's node either way,
// with its build and hash.
func TestWithHosts(t *testing.T) {
	h := shortHome(t)
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	served, hosts, _ := withHostsIn(t, h, "theme: dark\n", followed{"box"}, logs)
	if served != hosts {
		t.Errorf("without hosts, the daemon serves %T, want fleet", served)
	}
	if list := hosts.Hosts(); len(list) != 1 || list[0].Name != model.HostLocal || list[0].Node == nil || list[0].Node.ID != "local" || list[0].Node.Hash == "" {
		t.Errorf("hosts %+v", list)
	}
	id, err := os.ReadFile(h.AttnIDFile())
	if err != nil || !regexp.MustCompile(`^c-[0-9a-f]{12}\n$`).Match(id) || fileMode(t, h.AttnIDFile()) != 0o600 {
		t.Fatalf("this attn's id %q, %v", id, err)
	}
	var n node.Node
	served, hosts, n = withHostsIn(t, h, "hosts:\n  box:\n    exec: [/bin/false]\n", nil, logs)
	if served == n {
		t.Error("with hosts, the daemon serves its own node alone")
	}
	if list := hosts.Hosts(); len(list) != 2 || list[1].Name != "box" || list[1].Kind != model.HostKindExec || list[1].State != model.HostConnecting {
		t.Errorf("hosts %+v", list)
	}
	withHostsIn(t, h, "hosts:\n  box:\n    exec: [/bin/false]\n", nil, logs)
	if again, err := os.ReadFile(h.AttnIDFile()); err != nil || string(again) != string(id) {
		t.Errorf("its id held again: %q, %v; was %q", again, err, id)
	}
}

// attn host add and a daemon starting may mint this attn's id at once:
// each gets the one id kept, and nothing else is left beside it.
func TestAnIDMintedOnce(t *testing.T) {
	h := home.Home{Path: t.TempDir()}
	ids := make([]string, 8)
	var minting sync.WaitGroup
	for i := range ids {
		minting.Go(func() {
			id, err := AttnID(h)
			if err != nil {
				t.Error(err)
			}
			ids[i] = id
		})
	}
	minting.Wait()
	kept, err := os.ReadFile(h.AttnIDFile())
	if err != nil || slices.ContainsFunc(ids, func(id string) bool { return id+"\n" != string(kept) }) {
		t.Errorf("kept %q, %v; minted %q", kept, err, ids)
	}
	if entries, err := os.ReadDir(h.Path); err != nil || len(entries) != 1 {
		t.Errorf("beside the id: %v, %v", entries, err)
	}
}

// An ssh host is held as one, its destination shown, connecting; attn.db's
// positions name which host each node belongs to.
func TestWithAnSSHHost(t *testing.T) {
	h := shortHome(t)
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	_, hosts, _ := withHostsIn(t, h, "hosts:\n  vm:\n    ssh: dev@vm.example\n  lab: {exec: [/bin/false]}\n", nil, logs)
	list := hosts.Hosts()
	if len(list) != 3 || list[1].Name != "vm" || list[1].Kind != model.HostKindSSH || list[1].SSH != "dev@vm.example" || list[1].State != model.HostConnecting ||
		list[2].Kind != model.HostKindExec || list[2].SSH != "" {
		t.Errorf("hosts %+v", list)
	}
	if !strings.Contains(logs.String(), `"msg":"Linux builds found"`) {
		t.Errorf("log %s", logs)
	}
}

// A Linux build that changed since the daemon found it fails the upgrade
// saying attn daemon restart takes the new one, before the build's name,
// whole within the host's why however long the build's path and the
// host's name.
func TestABuildChangedSaysTheRemedyFirst(t *testing.T) {
	path := "/Users/someone/src/github.com/some/attn/bin/attn-linux-amd64"
	if len(path) != 60 {
		t.Fatalf("a path of %d", len(path))
	}
	changed := fmt.Errorf("open it: %w", &hostinstall.BuildChangedError{Path: path, How: "is another file now"})
	err := restartTakesIt(changed)
	if want := "the Linux build changed since attn found it; attn daemon restart takes the new one: attn-linux-amd64"; err.Error() != want ||
		!errors.Is(err, hostinstall.ErrBuildChanged) {
		t.Errorf("%v; want %q", err, want)
	}
	if other := errors.New("the host took no byte for 1m0s"); restartTakesIt(other).Error() != other.Error() {
		t.Errorf("another error changed: %v", restartTakesIt(other))
	}
	synctest.Test(t, func(t *testing.T) {
		r := wire.NewRemote(wire.RemoteOptions{
			Name: strings.Repeat("h", 32), Kind: model.HostKindSSH, SSH: "dev@box", Conn: noAttnConn{},
			Version: strings.Repeat("v", 30), Commit: "abcdef1234", Log: slog.New(slog.DiscardHandler),
			Expect: func(string, string) (string, string, bool) { return strings.Repeat("ab", 32), path, true },
			Upgrade: func(_ context.Context, step func(string)) error {
				step("pushing the build")
				return restartTakesIt(changed)
			},
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { _ = r.Run(ctx) }()
		synctest.Wait()
		got := r.Status()
		if got.State != model.HostRefused || !strings.Contains(got.Why, "; attn daemon restart takes the new one: attn-linux-amd64") {
			t.Errorf("%s: %q", got.State, got.Why)
		}
	})
}

// noAttnConn is a host whose dial finds no attn there.
type noAttnConn struct{}

func (noAttnConn) Dial(context.Context) (io.ReadWriteCloser, error) {
	return nil, fmt.Errorf("%w: sh: attn: not found", wire.ErrNoAttn)
}

// While hosts: can't be read (bad YAML, a problem in hosts:), the hosts
// attn.db follows agents on or has log positions for are held as
// placeholders that never answer and say why, so their agents stay
// unknown and nothing ends; with none, the daemon serves its own node.
func TestWithHostsItCantRead(t *testing.T) {
	h := shortHome(t)
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, config, why string }{
		{"YAML it can't read", "hosts:\n  box:\n    exec: [ssh, box]\n   dev: {}\n",
			"config.yaml's hosts: can't be read: line 1: not YAML attn can read: did not find expected key"},
		{"a problem in hosts:", "hosts:\n  local:\n    exec: [/bin/false]\n",
			"config.yaml's hosts: can't be read: line 2, column 3: hosts: local is this machine's name in attn; give the host another"},
		// The reason names the problem in hosts:, never an earlier one elsewhere
		// in the file.
		{"a problem in hosts: after one elsewhere", "colors: dark\nhosts:\n  local:\n    exec: [/bin/false]\n",
			"config.yaml's hosts: can't be read: line 3, column 3: hosts: local is this machine's name in attn; give the host another"},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				logs := &lockedBuffer{}
				served, hosts, n := withHostsIn(t, h, c.config, followed{"dev", model.HostLocal, "box", "dev", "+lab"}, logs)
				if served == n {
					t.Fatal("the hosts attn.db follows agents on aren't held")
				}
				ctx, cancel := context.WithCancel(t.Context())
				ran := make(chan struct{})
				go func() {
					defer close(ran)
					_ = served.Run(ctx)
				}()
				synctest.Wait()
				list := hosts.Hosts()
				if len(list) != 4 || list[1].Name != "box" || list[2].Name != "dev" || list[3].Name != "lab" {
					t.Fatalf("hosts %+v, want local, box, dev and lab", list)
				}
				for _, host := range list[1:] {
					if host.State != model.HostOffline || host.Why != c.why {
						t.Errorf("%s: %s, why %q; want not answering, %q", host.Name, host.State, host.Why, c.why)
					}
				}
				if snap := served.Snapshot(); len(snap.Hosts) != 3 || slices.ContainsFunc(snap.Hosts, func(h node.Host) bool { return h.Answering }) {
					t.Errorf("the snapshot's hosts %+v, want each offline", snap.Hosts)
				}
				if !strings.Contains(logs.String(), `"msg":"config.yaml's hosts: can't be read; the hosts attn.db has agents on are held, not answering, until it can"`) {
					t.Errorf("log %s", logs)
				}
				cancel()
				<-ran
			})
		})
	}
	served, hosts, _ := withHostsIn(t, h, "hosts: [box\n", followed{model.HostLocal}, &lockedBuffer{})
	if served != hosts {
		t.Errorf("without agents on another host, the daemon serves %T, want fleet", served)
	}
}

// attn takes from hosts what this Mac has, and what it already follows there.
func TestWithFollowed(t *testing.T) {
	here := node.Info{Harnesses: []node.HarnessInfo{{ID: "claude"}, {ID: "opencode"}, {ID: "codex"}}}
	at := func(host, harness string) store.Followed {
		return store.Followed{Agent: store.Agent{Host: host, Harness: harness}}
	}
	got := withFollowed([]string{"claude"}, here, []store.Followed{at("box", "codex"), at(model.HostLocal, "opencode"), at("box", "gone")})
	if want := []string{"claude", "codex"}; !slices.Equal(got, want) {
		t.Errorf("takes %q, want %q", got, want)
	}
}
