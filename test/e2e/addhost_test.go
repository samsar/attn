//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/hookfile"

	"charm.land/cvt"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/sshconn"
	"github.com/samsar/attn/internal/provider/fakeprov"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// A in Hosts adds a machine the fake provider makes, the board running
// attn host new: a name that can't be one says why; the row says each step,
// a second A opens another form. Once the machine runs, the row is the daemon's, connected. With 3 machines made, the
// next add fails, its row and details saying why, and makes none. Quitting
// while one is added cuts it off and says what is kept; the board opened
// again shows that machine, as attn host list does, and A on it goes on
// with it, making no other. The machines attn made that no host holds show
// from the moment attn made one here, not before. exe, the other provider,
// is never asked: exe.dev is out of reach here in any case. Where the host's
// Claude isn't signed in, the board goes on to signing it in by itself, which
// attn host signin refuses on a host reached by a command. attn is linked as
// Homebrew links it, and an upgrade still replaces the daemon.
func TestAddAHostFromHosts(t *testing.T) {
	boardOnMacOS(t)
	r := newRented(t)
	b := r.openHosts(t)
	if s := ansi.Strip(b.emu.Render()); strings.Contains(s, "a-000000") {
		t.Errorf("machines listed before attn made any here:\n%s", s)
	}

	b.send(t, "A")
	b.waitFor(t, "the form", showsAll("Add a host", "new at exe", "standalone"))
	pid := daemonPID(t, r.daemon)
	b.send(t, "Box")
	b.waitFor(t, "what is wrong with Box", showsAll("lower-case letters, digits and -, at most 32"))
	b.send(t, "\r\x15") // Enter does nothing; ctrl+u clears the name
	b.send(t, "sb1\t\x1b[C")
	b.waitFor(t, "sb1 at fake", showsAll("Add a host", "new at fake", "fake makes sb1-<6 hex>, tagged as attn's (3 at most)"))
	b.send(t, "\r")
	b.waitRow(t, "sb1", "adding", "waiting for sb1-")
	b.waitRow(t, "a-000000", "kept", "fake", "attn made it, no host holds it")
	b.send(t, "A")
	b.waitFor(t, "another form", showsAll("Add a host"))
	b.send(t, "sb1")
	b.waitFor(t, "same host busy", showsAll("Still adding sb1"))
	b.send(t, "\x1b")
	sb1 := r.made(t, "sb1")
	if dials := r.dials(t, "sb1"); dials != 0 {
		t.Errorf("sb1 dialed %d times before it ran", dials)
	}
	r.edit(t, func(f *rentedFile) { f.run(sb1) })
	b.waitRow(t, "sb1", "connected", "fake "+sb1)
	// Read from all the board wrote: the toast may have gone by the time the row
	// is seen.
	waitUntil(t, "the toast", func() bool { return strings.Contains(ansi.Strip(string(b.written())), "sb1 added: connected") })
	if got := daemonPID(t, r.daemon); got != pid {
		t.Fatalf("adding sb1 restarted the daemon: %d became %d", pid, got)
	}
	if got := r.config(t); !strings.Contains(got, "  sb1:\n    provider: fake\n    machine: "+sb1+"\n") {
		t.Errorf("config.yaml:\n%s", got)
	}

	// Three made: the ceiling.
	b.send(t, "A")
	b.waitFor(t, "the form", showsAll("Add a host"))
	b.send(t, "sb2\t\x1b[C\r")
	b.waitRow(t, "sb2", "failed", "fake has 3 machines attn made: attn host destroy one first, or remove one no host holds, which attn host list names") // the rest is cut at this width
	b.send(t, "d")
	b.waitFor(t, "why, and what is next", showsAll("hosts › sb2 › details", "why", "fake has 3 machines attn made", "A, with sb2 selected, tries again"))
	b.send(t, "\x1b")
	b.waitRow(t, "sb2", "failed")
	if f := r.read(t); len(f.Machines) != 3 {
		t.Errorf("the machines after a refused add: %+v", f.Machines)
	}

	// Cut off by quitting, with room for one more, whose Claude isn't signed in.
	r.edit(t, func(f *rentedFile) {
		f.Machines = slices.DeleteFunc(f.Machines, func(m rentedMachine) bool { return m.ID == "a-000000" })
		f.New.Dial = slices.Insert(r.dial(t, "sb3"), 2, authEnv+"="+filepath.Join(r.dir, "auth.json"))
	})
	b.send(t, "A")
	b.waitFor(t, "the form as the failed add was", showsAll("Add a host", "fake makes sb2-<6 hex>"))
	b.send(t, "\x15sb3\r")
	b.waitRow(t, "sb3", "adding", "waiting for sb3-")
	sb3 := r.made(t, "sb3")
	b.send(t, "\x03")
	if err := b.exited(t); err != nil {
		t.Errorf("the board cut off: %v", err)
	}
	kept := "attn host new sb3 fake again goes on with it, or "
	if left := "attn: sb3 was being added and was cut off: fake's machine " + sb3 + " is kept, attn's: " + kept; !b.wrote(left) {
		t.Errorf("the board didn't end saying %q", left)
	}
	if f := r.read(t); !slices.ContainsFunc(f.Machines, func(m rentedMachine) bool { return m.ID == sb3 && m.Ours }) || strings.Contains(r.config(t), "sb3") {
		t.Errorf("after the cut-off, the machines: %+v; config.yaml:\n%s", f.Machines, r.config(t))
	}

	// The machine kept, and gone on with.
	waitUntil(t, "attn host list to name "+sb3, func() bool {
		out, code := attn(t, r.bin, r.env, "host", "list")
		return code == 0 && strings.Contains(out, "fake keeps "+sb3+", which attn made and no host holds: ")
	})
	b = r.openHosts(t)
	b.waitRow(t, sb3, "kept", "attn made it, no host holds it · starting")
	b.send(t, "G")
	b.waitFor(t, sb3+" selected", showsAll("▌ "+sb3))
	b.send(t, "A")
	b.waitFor(t, "the form for "+sb3, showsAll("Add a host", "fake's "+sb3+", which attn made before, goes on: "))
	b.send(t, "\r")
	b.waitRow(t, "sb3", "adding", "waiting for "+sb3+" to run")
	b.send(t, "d")
	b.waitFor(t, "what the add said", showsAll("fake's machine "+sb3+", which attn made before and didn't put attn on, goes on"))
	b.send(t, "\x1b")
	r.edit(t, func(f *rentedFile) { f.run(sb3) })
	b.waitRow(t, "sb3", "connected", "fake "+sb3)
	b.waitFor(t, "a sign-in there, asked for by itself and refused", showsAll("Couldn't sign Claude in on sb3: "))
	b.waitFor(t, "its kept row gone, b-000000's left", func(s string) bool { return !strings.Contains(s, "▌ "+sb3) && strings.Contains(s, "b-000000") })
	ids := make([]string, 0, 3)
	for _, m := range r.read(t).Machines {
		ids = append(ids, m.ID)
	}
	if want := []string{"b-000000", sb1, sb3}; !slices.Equal(ids, want) {
		t.Errorf("the machines at the end: %q, want %q", ids, want)
	}
	b.send(t, "\x03")
	if err := b.exited(t); err != nil {
		t.Errorf("the board ended: %v", err)
	}
	if b.wrote("sb3 was") {
		t.Error("quitting with no add running spoke of one")
	}

	if out, code := attn(t, r.bin, r.env, "status"); code != 0 || !strings.Contains(out, "binary     "+r.bin+"\n") {
		t.Errorf("after the adds, attn status: exit %d, want the daemon running %s\n%s", code, r.bin, out)
	}
	r.install(t, "2")
	// The command replaces the daemon, unless that moved to the new build first.
	out, code := attn(t, r.bin, r.env, "agents", "--plain")
	moved, err := os.ReadFile(r.daemon.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 || !strings.Contains(out, "attn: replaced the daemon") && !strings.Contains(string(moved), "the daemon moves to it") {
		t.Errorf("after an upgrade: exit %d\n%s", code, out)
	}

	stopDaemon(t, r.bin, r.env, r.daemon, daemonPID(t, r.daemon))
	checkLog(t, r.daemon, append([]string{"dial-stdio", r.dir}, r.homes...))
	log, err := os.ReadFile(r.daemon.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(log), `"msg":"host new: machine made"`); n != 2 {
		t.Errorf("the log says %d machines were made, want 2", n)
	}
	if strings.Contains(string(log), `"provider":"exe"`) {
		t.Error("the log has exe asked")
	}
}

// rented is the fake provider's machines and the daemon whose board adds
// them as hosts, each reached by a dial of its own that runs attn node
// dial-stdio in a throwaway home and notes that it did. bin is attn as
// Homebrew links it.
type rented struct {
	bin, self string
	built     string // the file each version is a copy of
	env       []string
	daemon    home.Home
	dir       string // the provider's file and the dials
	homes     []string
}

// rentedFile is the fake provider's file.
type rentedFile struct {
	Machines []rentedMachine `json:"machines"`
	New      rentedMachine   `json:"new"`
}

type rentedMachine struct {
	ID    string             `json:"id,omitempty"`
	State model.MachineState `json:"state"`
	Dial  []string           `json:"dial"`
	Ours  bool               `json:"ours,omitempty"`
}

// run has machine id run.
func (f *rentedFile) run(id string) {
	for i := range f.Machines {
		if f.Machines[i].ID == id {
			f.Machines[i].State = model.MachineRunning
		}
	}
}

// newRented builds attn with the fake provider, which has two machines attn
// made and makes more, starting, the first reached as sb1.
func newRented(t *testing.T) *rented {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	built := buildAttnTagged(t, "attnfake")
	r := &rented{bin: filepath.Join(filepath.Dir(built), "bin", "attn"), built: built, self: self, daemon: shortHome(t), dir: t.TempDir()}
	if err := os.Mkdir(filepath.Dir(r.bin), 0o700); err != nil {
		t.Fatal(err)
	}
	r.install(t, "1")
	stopDaemonAtEnd(t, r.daemon)
	ssh := filepath.Join(r.dir, "ssh_config")
	if err := os.WriteFile(ssh, []byte("Host exe.dev *.exe.xyz\n  ProxyCommand false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.env = append(os.Environ(), "ATTN_HOME="+r.daemon.Path, "CLAUDE_CONFIG_DIR="+t.TempDir(), "ATTN_CLAUDE_BIN="+self, modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil), "PATH="+filepath.Dir(r.bin)+":/usr/bin:/bin", "TERM=xterm-256color", "GORACE=atexit_sleep_ms=0",
		"ATTN_PROVIDER_EVERY=1s", fakeprov.Env+"="+r.machines(), sshconn.ConfigEnv+"="+ssh)
	never := []string{"/usr/bin/false"}
	r.write(t, rentedFile{
		Machines: []rentedMachine{{"a-000000", model.MachineRunning, never, true}, {"b-000000", model.MachineRunning, never, true}},
		New:      rentedMachine{State: model.MachineStarting, Dial: r.dial(t, "sb1")},
	})
	return r
}

// install puts attn in a folder of its version and has bin lead there, as
// brew install and brew upgrade do.
func (r *rented) install(t *testing.T, version string) {
	t.Helper()
	bin := filepath.Join(filepath.Dir(r.built), "Cellar", "attn", version, "bin", "attn")
	if err := os.MkdirAll(filepath.Dir(bin), 0o700); err != nil {
		t.Fatal(err)
	}
	copyFile(t, r.built, bin)
	next := r.bin + ".next"
	if err := errors.Join(os.Symlink(bin, next), os.Rename(next, r.bin)); err != nil {
		t.Fatal(err)
	}
}

// dial is the argv that reaches host name's node, in a throwaway home whose
// Claude has attn's hooks, so an agent can start there; its tmux ends with
// the test.
func (r *rented) dial(t *testing.T, name string) []string {
	t.Helper()
	there, config := shortHome(t), t.TempDir()
	stopNodeAtEnd(t, there)
	server := tmux.New(there.Tmux(), tmux.Options{Env: os.Environ()})
	if installed, err := server.Find(t.Context()); err == nil {
		t.Cleanup(func() { killTmux(t, there, server, installed) })
	}
	hooked, err := hookfile.AddHooks(nil, claude.SettingsHooks(r.bin))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, "settings.json"), hooked, 0o600); err != nil {
		t.Fatal(err)
	}
	r.homes = append(r.homes, there.Path)
	wrapper := filepath.Join(r.dir, name)
	script := fmt.Sprintf("#!/bin/sh\necho dialed >> '%s.dials'\nexec \"$@\"\n", wrapper)
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return []string{wrapper, "/usr/bin/env", "ATTN_HOME=" + there.Path, "ATTN_CLAUDE_BIN=" + r.self, "CLAUDE_CONFIG_DIR=" + config,
		agentsEnv + "=" + writeAgents(t, nil), hostedEnv + "=" + t.TempDir(), "PATH=" + filepath.Dir(r.bin) + ":/usr/bin:/bin", r.bin, "node", "dial-stdio"}
}

// dials counts the times host name was dialed.
func (r *rented) dials(t *testing.T, name string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, name+".dials"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Count(string(b), "\n")
}

func (r *rented) machines() string { return filepath.Join(r.dir, "machines.json") }

func (r *rented) read(t *testing.T) rentedFile {
	t.Helper()
	b, err := os.ReadFile(r.machines())
	if err != nil {
		t.Fatal(err)
	}
	var f rentedFile
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

// write puts f in the provider's file, whole at once, as the provider may
// read it at any time.
func (r *rented) write(t *testing.T, f rentedFile) {
	t.Helper()
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	next := r.machines() + ".next"
	if err := os.WriteFile(next, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, r.machines()); err != nil {
		t.Fatal(err)
	}
}

// edit changes the provider's file, while no command writes it: none does
// but as it makes or destroys a machine.
func (r *rented) edit(t *testing.T, change func(*rentedFile)) {
	t.Helper()
	f := r.read(t)
	change(&f)
	r.write(t, f)
}

// made is the one machine attn made for host name.
func (r *rented) made(t *testing.T, name string) string {
	t.Helper()
	var ids []string
	for _, m := range r.read(t).Machines {
		if m.Ours && regexp.MustCompile("^"+name+"-[0-9a-f]{6}$").MatchString(m.ID) {
			ids = append(ids, m.ID)
		}
	}
	if len(ids) != 1 {
		t.Fatalf("machines made for %s: %q, want one", name, ids)
	}
	return ids[0]
}

func (r *rented) config(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(r.daemon.Config())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// openHosts runs the board, wide enough for the rows' words, on Hosts.
func (r *rented) openHosts(t *testing.T) *attached {
	t.Helper()
	b := runOn(t, exec.Command(r.bin), r.env, cvt.NewSafeEmulator(200, 40))
	b.waitFor(t, "the board", showsAll("? keys"))
	b.send(t, "3")
	b.waitRow(t, model.HostLocal, "connected")
	return b
}

// showsAll is a screen with every one of texts on it, runs of spaces one.
func showsAll(texts ...string) func(string) bool {
	return func(screen string) bool {
		screen = oneSpace(screen)
		return !slices.ContainsFunc(texts, func(text string) bool { return !strings.Contains(screen, text) })
	}
}

// waitRow waits for Hosts' row of name to hold each of words.
func (a *attached) waitRow(t *testing.T, name string, words ...string) {
	t.Helper()
	a.waitFor(t, fmt.Sprintf("%s's row with %q", name, words), func(screen string) bool {
		for line := range strings.SplitSeq(screen, "\n") {
			row := strings.TrimLeft(line, " │▌")
			if strings.HasPrefix(row, name+" ") {
				row = oneSpace(row)
				return !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(row, w) })
			}
		}
		return false
	})
}
