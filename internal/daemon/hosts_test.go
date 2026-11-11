package daemon

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/fleet"
	"github.com/samsar/attn/internal/store"
)

// An exec host's command is the stream: its stdin comes back on its
// stdout. Closing the stream kills it and its whole group; a command Close
// killed gives no reason for ending.
func TestExecStream(t *testing.T) {
	s, err := startExec([]string{"/bin/sh", "-c", "sleep 60 & echo $!; exec cat"}, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewReader(s)
	line, err := lines.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	child, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("the child's pid: %q", line)
	}
	if _, err := io.WriteString(s, "ping\n"); err != nil {
		t.Fatal(err)
	}
	if echo, err := lines.ReadString('\n'); err != nil || echo != "ping\n" {
		t.Errorf("echoed %q, %v", echo, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if why := s.EndedBecause(); why != nil {
		t.Errorf("a command Close killed ended because %v", why)
	}
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(child, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("the command's child %d outlived the stream", child)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A command exiting by itself ends the stream, explained by its exit
// status and last stderr lines, or by its status alone when silent. The
// stream is closed as its end is read, as a session does, possibly before
// Wait reports the exit; its status still shows it exited by itself.
func TestExecStreamEndedBecause(t *testing.T) {
	for _, c := range []struct {
		script, want string
	}{
		{"echo starting >&2; echo 'Error response from daemon: container attn-box is not running' >&2; exit 1",
			"sh exited (exit status 1): starting · Error response from daemon: container attn-box is not running"},
		{"echo nope >&2; exit 3", "sh exited (exit status 3): nope"},
		{"exit 3", "sh exited: exit status 3"},
		{"echo 'attn: no route' >&2", "sh said: attn: no route"},
	} {
		s, err := startExec([]string{"/bin/sh", "-c", c.script}, os.Environ())
		if err != nil {
			t.Fatal(err)
		}
		if b, err := io.ReadAll(s); err != nil || len(b) != 0 {
			t.Errorf("%s: read %q, %v", c.script, b, err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if why := s.EndedBecause(); why == nil || why.Error() != c.want {
			t.Errorf("%s: ended because %v, want %q", c.script, why, c.want)
		}
	}
	if _, err := startExec([]string{"/no/such/command"}, os.Environ()); err == nil || !strings.Contains(err.Error(), "run /no/such/command") {
		t.Errorf("a command that isn't there: %v", err)
	}
}

// The command runs in the daemon's environment minus ATTN_HOME and the
// variables tying a process to a Claude session.
func TestHostEnv(t *testing.T) {
	env := hostEnv([]string{"PATH=/usr/bin", "ATTN_HOME=/Users/test/.attn", "CLAUDECODE=1", "CLAUDE_CODE_ENTRYPOINT=cli", "HOME=/Users/test", "ATTN_LOG_LEVEL=debug"})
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
	served, hosts, err := withHosts(t.Context(), n, Options{Home: h, Executable: model.Executable{Path: os.Args[0]}}, db, time.Now(), testLogger(t, logs))
	if err != nil {
		t.Fatal(err)
	}
	return served, hosts, n
}

// Without hosts: the daemon serves its own node and mints no id; with
// them, a fleet holds each, connecting, and this attn's id is minted in
// the home (id, 0600) and kept. The hosts list starts with this Mac's
// node either way, with its build and hash.
func TestWithHosts(t *testing.T) {
	h := shortHome(t)
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	served, hosts, n := withHostsIn(t, h, "theme: dark\n", followed{"box"}, logs)
	if served != n {
		t.Errorf("without hosts, the daemon serves %T, not its own node", served)
	}
	if list := hosts.Hosts(); len(list) != 1 || list[0].Name != model.HostLocal || list[0].Node == nil || list[0].Node.ID != "local" || list[0].Node.Hash == "" {
		t.Errorf("hosts %+v", list)
	}
	if _, err := os.Stat(h.AttnIDFile()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an id minted without a host: %v", err)
	}
	served, hosts, n = withHostsIn(t, h, "hosts:\n  box:\n    exec: [/bin/false]\n", nil, logs)
	if served == n {
		t.Error("with hosts, the daemon serves its own node alone")
	}
	if list := hosts.Hosts(); len(list) != 2 || list[1].Name != "box" || list[1].Kind != model.HostKindExec || list[1].State != model.HostConnecting {
		t.Errorf("hosts %+v", list)
	}
	id, err := os.ReadFile(h.AttnIDFile())
	if err != nil || !regexp.MustCompile(`^c-[0-9a-f]{12}\n$`).Match(id) || fileMode(t, h.AttnIDFile()) != 0o600 {
		t.Fatalf("this attn's id %q, %v", id, err)
	}
	withHostsIn(t, h, "hosts:\n  box:\n    exec: [/bin/false]\n", nil, logs)
	if again, err := os.ReadFile(h.AttnIDFile()); err != nil || string(again) != string(id) {
		t.Errorf("its id held again: %q, %v; was %q", again, err, id)
	}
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
			"config.yaml's hosts: can't be read: line 2, column 3: hosts: local is this Mac's name in attn; give the host another"},
		// The reason names the problem in hosts:, never an earlier one elsewhere
		// in the file.
		{"a problem in hosts: after one elsewhere", "colors: dark\nhosts:\n  local:\n    exec: [/bin/false]\n",
			"config.yaml's hosts: can't be read: line 3, column 3: hosts: local is this Mac's name in attn; give the host another"},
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
	served, _, n := withHostsIn(t, h, "hosts: [box\n", followed{model.HostLocal}, &lockedBuffer{})
	if served != n {
		t.Errorf("without agents on another host, the daemon serves %T, not its own node", served)
	}
}
