package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/hook"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
)

// What a hook names of the processes above it is the kernel's to say, so these
// tests run it at the end of a chain of real ones, each started by the one
// before, the first by the test. A chain names them in order: a name is a copy
// of this test binary called so, a shell runs the rest as a harness's hook
// command, leaves has the one before it exit as soon as it has started the
// next, and hook, the last, is attn hook.
const (
	chainLeaves = "leaves"
	chainHook   = "hook"
)

var chainShells = []string{"sh", "bash", "dash", "zsh"}

// chain is what each process of a chain is told of it.
type chain struct {
	// Rest is what comes after this process.
	Rest []string
	// Args are attn hook's, and Home its attn home, which has no daemon, so its
	// event goes to the spool.
	Args []string
	Home string
	// Dir holds the copies, and Log the run key of each as it starts.
	Dir, Log string
	// Left is the pid of a process the hook waits to see gone, 0 for none.
	Left int
}

const chainEnv = "ATTN_TEST_CHAIN"

// runChain runs links with attn hook args at the end, input on its standard
// input, and returns the event it handed on, once all of them have exited, with
// the run key of each named one, in order.
func runChain(t *testing.T, input string, args []string, links ...string) (model.HookEvent, []string) {
	t.Helper()
	dir, marked := t.TempDir(), t.TempDir()
	markHome(t, marked)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range links {
		if link != chainLeaves && !slices.Contains(chainShells, link) {
			linkOrCopy(t, self, filepath.Join(dir, link))
		}
	}
	c := chain{Rest: links, Args: args, Home: marked, Dir: dir, Log: filepath.Join(dir, "log")}
	var said strings.Builder
	first := c.next(t)
	first.Stdin, first.Stdout, first.Stderr = strings.NewReader(input), &said, &said
	// Wait returns once nothing of the chain holds said any more.
	if err := first.Run(); err != nil {
		t.Fatalf("the chain: %v\n%s", err, said.String())
	}
	events, bad, err := hook.Spool{Path: home.Home{Path: marked}.HookSpool()}.Drain()
	if err != nil || bad != 0 || len(events) != 1 {
		t.Fatalf("spooled %+v, %d, %v; want the hook's event\n%s", events, bad, err, said.String())
	}
	log, err := os.ReadFile(c.Log)
	if err != nil {
		t.Fatal(err)
	}
	return events[0], strings.Fields(string(log))
}

// linkOrCopy makes program one at path too: a second name for its file, or a
// copy where path is on another filesystem.
func linkOrCopy(t *testing.T, program, path string) {
	t.Helper()
	err := os.Link(program, path)
	if err == nil || errors.Is(err, os.ErrExist) {
		return
	}
	b, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o700); err != nil {
		t.Fatal(err)
	}
}

// pidsOf are the pids in run keys, by which the processes of a chain are told
// apart: each has its own, while the start beside it is as whoever wrote the
// key read it, on Linux by a clock two processes can read a hundredth apart.
func pidsOf(t *testing.T, keys []string) []int {
	t.Helper()
	pids := make([]int, 0, len(keys))
	for _, key := range keys {
		pid, _, ok := node.ParseProcessKey(key)
		if !ok {
			t.Fatalf("%q is no process's run key", key)
		}
		pids = append(pids, pid)
	}
	return pids
}

// next is the command that starts what comes after this process.
func (c chain) next(t *testing.T) *exec.Cmd {
	t.Helper()
	var argv []string
	rest := c.Rest
	for slices.Contains(chainShells, rest[0]) {
		argv = append(argv, rest[0], "-c", `"$0" "$@" 2>/dev/null || true`)
		rest = rest[1:]
	}
	argv = append(argv, filepath.Join(c.Dir, rest[0]), "-test.run=^TestChainLink$")
	of := c
	of.Rest = rest[1:]
	told, err := json.Marshal(of)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
	// The race detector has a process wait a second as it exits.
	cmd.Env = append(os.Environ(), chainEnv+"="+string(told), "ATTN_INTERNAL=", "CLAUDE_CODE_ENTRYPOINT=cli", "GORACE=atexit_sleep_ms=0")
	return cmd
}

// TestChainLink is no test: it is each process of a chain that isn't a shell.
func TestChainLink(t *testing.T) {
	told := os.Getenv(chainEnv)
	if told == "" {
		t.Skip("run by runChain")
	}
	var c chain
	if err := json.Unmarshal([]byte(told), &c); err != nil {
		t.Fatal(err)
	}
	if len(c.Rest) == 0 {
		c.hook(t)
		return
	}
	start, err := platform.ProcStart(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	c.logs(t, node.ProcessKey(os.Getpid(), start))
	leaves := c.Rest[0] == chainLeaves
	if leaves {
		c.Left, c.Rest = os.Getpid(), c.Rest[1:]
	}
	cmd := c.next(t)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	// The next one outlives this test where this process leaves.
	cmd.Cancel = nil
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if leaves {
		return
	}
	if err := cmd.Wait(); err != nil {
		t.Error(err)
	}
	// A hook whose own parent has left runs on after the wait above, and must
	// find this process still there.
	spool := home.Home{Path: c.Home}.HookSpool()
	soon(t, "the hook hands its event on", func() bool { _, err := os.Stat(spool); return err == nil })
}

// hook runs attn hook as this process, once the one it waits to see gone is.
func (c chain) hook(t *testing.T) {
	if c.Left != 0 {
		soon(t, "the process above exits", func() bool {
			_, err := platform.ProcStart(c.Left)
			return errors.Is(err, platform.ErrNoProcess)
		})
	}
	t.Setenv("ATTN_HOME", c.Home)
	hookIntakes[aloneID] = aloneIntake
	if code := Execute(t.Context(), append([]string{"hook"}, c.Args...)); code != 0 {
		t.Errorf("attn hook: exit %d", code)
	}
}

func (c chain) logs(t *testing.T, line string) {
	t.Helper()
	f, err := os.OpenFile(c.Log, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.WriteString(f, line+"\n")
	if err := cmp.Or(err, f.Close()); err != nil {
		t.Fatal(err)
	}
}

// soon waits for what, which other processes bring about.
func soon(t *testing.T, what string, done func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for !done() {
		select {
		case <-ctx.Done():
			t.Fatalf("waited in vain until %s", what)
		case <-time.After(time.Millisecond):
		}
	}
}

// Claude's hooks and OpenCode's plugin name the hook's parent and grandparent,
// whatever these are.
func TestHookNamesItsParentAndGrandparent(t *testing.T) {
	const agent, copied = "agent", "copy"
	for _, h := range []struct {
		name, input string
		args        []string
	}{
		{"claude", stopInput, []string{"Stop"}},
		{"claude, named", stopInput, []string{"claude", "Stop"}},
		{"opencode", openCodeFixture(t, "permission.asked"), []string{"opencode", "event"}},
	} {
		for _, tt := range []struct {
			name  string
			links []string
			want  []string
		}{
			{"directly", []string{agent, chainHook}, []string{agent, "the test"}},
			{"through a shell", []string{agent, "sh", chainHook}, []string{"a shell", agent}},
			{"by one it started", []string{agent, copied, chainHook}, []string{copied, agent}},
			{"by one it started, through a shell", []string{agent, copied, "sh", chainHook}, []string{"a shell", copied}},
		} {
			t.Run(h.name+"/"+tt.name, func(t *testing.T) {
				e, keys := runChain(t, h.input, h.args, tt.links...)
				names := map[int]string{os.Getpid(): "the test"}
				for i, pid := range pidsOf(t, keys) {
					names[pid] = []string{agent, copied}[i]
				}
				var got []string
				for _, pid := range pidsOf(t, e.Ancestry) {
					got = append(got, cmp.Or(names[pid], "a shell"))
				}
				if !slices.Equal(got, tt.want) {
					t.Errorf("named %v (%v), want %v", got, e.Ancestry, tt.want)
				}
			})
		}
		t.Run(h.name+"/by one that has exited", func(t *testing.T) {
			e, keys := runChain(t, h.input, h.args, agent, copied, chainLeaves, chainHook)
			if len(keys) != 2 {
				t.Fatalf("ran %v, want the agent and its copy", keys)
			}
			ran := append(pidsOf(t, keys), os.Getpid())
			if slices.ContainsFunc(pidsOf(t, e.Ancestry), func(pid int) bool { return slices.Contains(ran, pid) }) {
				t.Errorf("named %v, among them one of %v or the test, %d", e.Ancestry, keys, os.Getpid())
			}
		})
	}
}

// Beside the pid, which can be used again, each key has its process's start.
// One process reads both sides here, so they are of one clock: the last of a
// few this test starts, each by the one before, so that there are as many above
// it as a hook names, whatever runs this test.
func TestHookNamesEachStart(t *testing.T) {
	const above = "ATTN_TEST_ABOVE"
	if n := len(os.Getenv(above)); n <= hookAncestors {
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		// Linux tells starts a hundredth of a second apart, so the next one's
		// is another than this one's.
		time.Sleep(20 * time.Millisecond)
		next := exec.CommandContext(t.Context(), self, "-test.run=^"+t.Name()+"$")
		next.Env = append(os.Environ(), above+"="+strings.Repeat("x", n+1), "GORACE=atexit_sleep_ms=0")
		if out, err := next.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	var want []string
	for pid := os.Getppid(); len(want) < hookAncestors; {
		p, err := platform.ProcInfo(pid)
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, node.ProcessKey(p.PID, p.Start))
		pid = p.PPID
	}
	if got := hookAncestry(); !slices.Equal(got, want) {
		t.Errorf("named %v, want %v", got, want)
	}
}
