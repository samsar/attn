//go:build e2e

package e2e

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/wire"
)

// remoteLinuxEnv names the architecture make test-remote-linux runs the
// container test for (arm64, amd64); without it, or without Docker, the
// test is skipped.
const remoteLinuxEnv = "ATTN_E2E_REMOTE_LINUX"

// In the container: the node's home, Claude's config directory, the fake
// Claude's sessions, and the hooks its session runs.
const (
	inHome     = "/tmp/n"
	inClaude   = "/tmp/claude"
	inAgents   = "/tmp/agents.json"
	inHooks    = "/tmp/hooks.fifo"
	inAcks     = "/tmp/acks"
	inSession  = "/tmp/session.pid"
	inBuilds   = "/opt/attn"
	inLinuxCwd = "/tmp/e2e/linux"
	// The stream's gate and its dial's pid: the exec runs attn node dial-stdio
	// only while the gate exists.
	inGate    = "/tmp/gate"
	inDialPID = "/tmp/dial.pid"
)

// A node in a Linux container, reached by docker exec -i: make
// test-linux's image, run --rm and --init as its own user, with only
// Linux builds of attn and its fake Claude mounted read-only. Its agent
// shows on the board beside the local one, named for the box, its
// transcript read over the wire, the handshake saying linux and the
// architecture; a hook through the container's spool turns it turn done.
// With the stream killed and held down, a session's permission ask and
// turn end reach its events once each, in order, once it's back. With the
// container stopped mid-stream, the agent stays, unknown and offline,
// nothing ended.
func TestANodeInALinuxContainer(t *testing.T) {
	arch := os.Getenv(remoteLinuxEnv)
	if arch == "" {
		t.Skip("make test-remote-linux runs it, in a container of each architecture")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Skip("no Docker on PATH")
	}
	if out, err := exec.CommandContext(t.Context(), docker, "version").CombinedOutput(); err != nil {
		t.Skipf("Docker isn't running: %v\n%s", err, out)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	builds := t.TempDir()
	buildForLinux(t, arch, filepath.Join(builds, "attn"), "build", "-o")
	buildForLinux(t, arch, filepath.Join(builds, "e2e.test"), "test", "-c", "-tags=e2e", "-o")
	box := startContainer(t, docker, arch, builds)

	// Its fake Claude session runs the hooks it is sent, attn on its PATH and
	// the node's home as its own, through the node's spool.
	box.run(t, "mkfifo", inHooks)
	box.run(t, "-d", "sh", "-c", "echo $$ > "+inSession+".new && mv -f "+inSession+".new "+inSession+"; exec env "+modeEnv+"=hooks "+hooksEnv+"="+inHooks+" "+acksEnv+"="+inAcks+
		" ATTN_HOME="+inHome+" PATH="+inBuilds+":/usr/bin:/bin CLAUDE_CODE_ENTRYPOINT=cli "+inBuilds+"/e2e.test")
	// Hold a writer open so the session reads each hook the test writes,
	// never an end of input between them.
	box.run(t, "-d", "sh", "-c", "exec sleep infinity > "+inHooks)
	pid := box.sessionPID(t)
	there := session{pid: pid, cwd: inLinuxCwd, name: "linux-name", sessionID: "00000000-0000-4000-8000-0000000000f1", status: "busy"}
	box.write(t, inAgents, agentsJSON(t, []session{there}))
	box.write(t, inClaude+"/projects/-tmp-e2e-linux/"+there.sessionID+".jsonl",
		`{"type":"ai-title","aiTitle":"e2e title in the container","sessionId":"`+there.sessionID+`"}`+"\n")

	h := shortHome(t)
	stopDaemonAtEnd(t, h)
	box.run(t, "touch", inGate)
	gated := `test -e "$1" || { echo "the test holds the stream down" >&2; exit 3; }; echo $$ > "$2.new" && mv -f "$2.new" "$2"; shift 2; exec "$@"`
	writeConfig(t, h, map[string][]string{"box": {docker, "exec", "-i", box.name, "sh", "-c", gated, "sh", inGate, inDialPID,
		"env", "ATTN_HOME=" + inHome, "ATTN_CLAUDE_BIN=" + inBuilds + "/e2e.test", modeEnv + "=claude", agentsEnv + "=" + inAgents,
		"CLAUDE_CONFIG_DIR=" + inClaude, inBuilds + "/attn", "node", "dial-stdio"}})
	here := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/mac", name: "mac-name", sessionID: "00000000-0000-4000-8000-0000000000f2", status: "busy"}
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+t.TempDir(),
		"ATTN_CLAUDE_BIN="+self,
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, []session{here}),
		"GORACE=atexit_sleep_ms=0",
	)

	// Emulated, a node takes longer to start: the first look waits for it.
	rows := awaitRows(t, bin, env, "the container's agent", func(rows []model.Agent) bool {
		return slices.ContainsFunc(rows, func(a model.Agent) bool { return a.Host == "box" && a.Title == "e2e title in the container" })
	})
	theirs := byTitle(t, rows, "e2e title in the container")
	if theirs.State != model.StateRunning || theirs.PID != pid || theirs.Cwd != inLinuxCwd || byTitle(t, rows, here.name).Host != model.HostLocal {
		t.Errorf("the container's agent %+v", theirs)
	}
	connected := hostNamed(t, bin, env, "box", model.HostConnected)
	if n := connected.Node; n == nil || n.OS != "linux" || n.Arch != arch || !strings.HasPrefix(n.ID, "n-") || n.Hash == "" {
		t.Errorf("the box in attn host list: %+v", connected)
	}
	var tr model.Transcript
	if out, code := attn(t, bin, env, "agent", "log", theirs.ID, "--json"); code != 0 || json.Unmarshal([]byte(out), &tr) != nil || tr.Missing || tr.SessionID != there.sessionID {
		t.Errorf("the container's agent's transcript, over the wire: exit %d\n%s", code, out)
	}

	hooks := 0
	hook := func(event, fields string) {
		t.Helper()
		hooks++
		box.hook(t, event+` {"session_id":"`+there.sessionID+`","hook_event_name":"`+event+`"`+fields+`}`, hooks)
	}
	setStatus := func(status, waitingFor string) {
		there.status, there.waitingFor = status, waitingFor
		box.write(t, inAgents, agentsJSON(t, []session{there}))
	}
	hook("Stop", `,"last_assistant_message":"done"`)
	setStatus("idle", "")
	done := awaitRow(t, bin, env, theirs.ID, func(a model.Agent) bool { return a.State == model.StateNeedsYou })
	if done.Because != model.BecauseTurnDone || done.HeardAt.IsZero() {
		t.Errorf("after a hook through the container's spool: %+v", done)
	}

	// The stream is killed and held down: what the session does meanwhile
	// reaches the board once it is back, once each, in order, dated when the
	// node saw it (the container's clock less its skew), and the agent is
	// unread where its turn ended needing you.
	if out, code := attn(t, bin, env, "agent", "seen", theirs.ID); code != 0 {
		t.Fatalf("attn agent seen: exit %d\n%s", code, out)
	}
	ev := &eventsSeen{t: t, bin: bin, env: env}
	ev.after(theirs.ID)
	cut := time.Now()
	box.run(t, "sh", "-c", "rm "+inGate+" && kill -KILL $(cat "+inDialPID+")")
	awaitRow(t, bin, env, theirs.ID, func(a model.Agent) bool { return a.State == model.StateUnknown })
	last := box.look(t, 0)
	setStatus("waiting", "permission prompt")
	hook("PermissionRequest", `,"tool_name":"Bash","tool_input":{"command":"go vet ./..."}`)
	last = box.look(t, last+1)
	setStatus("busy", "")
	hook("PostToolUse", `,"tool_name":"Bash","tool_response":"ok"`)
	last = box.look(t, last+1)
	setStatus("idle", "")
	hook("Stop", `,"last_assistant_message":"done"`)
	box.look(t, last+1)
	back := time.Now()
	box.run(t, "touch", inGate)
	done = awaitRowFor(t, bin, env, theirs.ID, 2*time.Minute, func(a model.Agent) bool { return a.State == model.StateNeedsYou })
	got := ev.after(theirs.ID)
	if want := []string{"activity needs_you approval", "activity running", "activity needs_you turn_done"}; !slices.Equal(got.words, want) {
		t.Errorf("the agent's events across the drop: %q, want %q", got.words, want)
	}
	for i, at := range got.at {
		if at.Before(cut.Truncate(time.Millisecond)) || at.After(back) {
			t.Errorf("event %d dated %v, not within the drop (%v to %v)", i, at, cut, back)
		}
	}
	if done.Because != model.BecauseTurnDone || !done.Unread {
		t.Errorf("after its turn ended needing you in the drop: %+v, want unread", done)
	}
	events := agentEvents(t, bin, env, theirs.ID)

	box.stop(t)
	down := awaitRow(t, bin, env, theirs.ID, func(a model.Agent) bool { return a.State == model.StateUnknown })
	if !strings.HasPrefix(down.Detail, "unknown: box offline since ") || !down.Since.Equal(done.Since) {
		t.Errorf("with the container stopped: %+v", down)
	}
	hostNamed(t, bin, env, "box", model.HostOffline)
	if got := agentEvents(t, bin, env, theirs.ID); !slices.Equal(got, events) {
		t.Errorf("events with the container stopped: %q, were %q", got, events)
	}
	stopDaemon(t, bin, env, h, daemonPID(t, h))
}

// buildForLinux builds attn (go build) or this e2e test (go test -c)
// statically for Linux on arch, from this tree.
func buildForLinux(t *testing.T, arch, out string, args ...string) {
	t.Helper()
	pkg := "github.com/samsar/attn"
	if args[0] == "test" {
		pkg += "/test/e2e"
	}
	cmd := exec.CommandContext(t.Context(), "go", append(append(args, out), pkg)...)
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go %s for linux/%s: %v\n%s", args[0], arch, err, b)
	}
}

type container struct {
	docker, name string
	stopped      bool
}

// startContainer runs make test-linux's image for arch, --rm and --init as
// its own user, with only builds mounted read-only at /opt/attn, until the
// test ends.
func startContainer(t *testing.T, docker, arch, builds string) *container {
	t.Helper()
	c := &container{docker: docker, name: "attn-e2e-node-" + strings.ToLower(rand.Text()[:12])}
	out, err := exec.CommandContext(t.Context(), docker, "run", "-d", "--rm", "--init", "--platform", "linux/"+arch, "--name", c.name,
		"--mount", "type=bind,src="+builds+",dst="+inBuilds+",readonly", "attn-test-linux:"+arch, "sleep", "infinity").CombinedOutput()
	if err != nil {
		t.Fatalf("docker run: %v\n%s", err, out)
	}
	t.Cleanup(func() { c.stop(t) })
	return c
}

// run runs argv in the container (docker exec's flags first, if any).
func (c *container) run(t *testing.T, argv ...string) string {
	t.Helper()
	args := []string{"exec"}
	if argv[0] == "-d" {
		args, argv = append(args, "-d"), argv[1:]
	}
	out, err := exec.CommandContext(t.Context(), c.docker, append(append(args, c.name), argv...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker exec %q: %v\n%s", argv, err, out)
	}
	return string(out)
}

// write writes data to path in the container, creating its folder first.
func (c *container) write(t *testing.T, path, data string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), c.docker, "exec", "-i", c.name, "sh", "-c", `mkdir -p "$(dirname "$1")" && cat > "$1"`, "sh", path)
	cmd.Stdin = strings.NewReader(data)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("write %s in the container: %v\n%s", path, err, out)
	}
}

// sessionPID is the fake session's pid, once it has reported it.
func (c *container) sessionPID(t *testing.T) int {
	t.Helper()
	for range 100 {
		out, err := exec.CommandContext(t.Context(), c.docker, "exec", c.name, "cat", inSession).Output()
		if pid, perr := strconv.Atoi(strings.TrimSpace(string(out))); err == nil && perr == nil {
			return pid
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the fake session never said its pid")
	return 0
}

// hook hands the fake session its nth hook line and waits for it to
// report running it silently with exit 0.
func (c *container) hook(t *testing.T, line string, n int) {
	t.Helper()
	c.run(t, "sh", "-c", `printf '%s\n' "$1" > "$2"`, "sh", line, inHooks)
	for range 300 {
		out, err := exec.CommandContext(t.Context(), c.docker, "exec", c.name, "cat", inAcks).Output()
		if acks := strings.Split(strings.TrimSpace(string(out)), "\n"); err == nil && len(bytes.TrimSpace(out)) > 0 && len(acks) >= n {
			if !strings.HasSuffix(acks[n-1], `exit=<nil> output=""`) {
				t.Errorf("the hook failed or printed: %s", acks[n-1])
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("hook %d in the container didn't finish", n)
}

// look has the container's node look until its log's last record is at
// least want, within a minute (emulation is slow), and returns the last
// record.
func (c *container) look(t *testing.T, want uint64) uint64 {
	t.Helper()
	socket := inHome + "/node.sock"
	deadline := time.Now().Add(time.Minute)
	for {
		c.run(t, "curl", "-sf", "--unix-socket", socket, "-X", "POST", "-d", "{}", "http://node/node/v0/refresh")
		var hello wire.Hello
		if err := json.Unmarshal([]byte(c.run(t, "curl", "-sf", "--unix-socket", socket, "http://node/node/v0/hello")), &hello); err != nil || hello.Log == nil {
			t.Fatalf("the container's node's handshake: %+v, %v", hello, err)
		}
		if hello.Log.Last >= want {
			return hello.Log.Last
		}
		if time.Now().After(deadline) {
			t.Fatalf("the container's node's log isn't at record %d within a minute", want)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// pause freezes every process in the container, as a host whose network
// is gone for good looks from this Mac, until unpause or the test's end.
func (c *container) pause(t *testing.T) {
	t.Helper()
	if out, err := exec.Command(c.docker, "pause", c.name).CombinedOutput(); err != nil {
		t.Fatalf("docker pause: %v\n%s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command(c.docker, "unpause", c.name).Run() }) // unpaused already, or stopping
}

func (c *container) unpause(t *testing.T) {
	t.Helper()
	if out, err := exec.Command(c.docker, "unpause", c.name).CombinedOutput(); err != nil {
		t.Fatalf("docker unpause: %v\n%s", err, out)
	}
}

// stop stops the container, which --rm removes.
func (c *container) stop(t *testing.T) {
	t.Helper()
	if c.stopped {
		return
	}
	c.stopped = true
	if out, err := exec.Command(c.docker, "stop", "-t", "1", c.name).CombinedOutput(); err != nil {
		t.Errorf("docker stop: %v\n%s", err, out)
	}
}

// agentsJSON is what the fake claude prints for sessions, as writeAgents
// writes it.
func agentsJSON(t *testing.T, sessions []session) string {
	t.Helper()
	path := writeAgents(t, sessions)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
