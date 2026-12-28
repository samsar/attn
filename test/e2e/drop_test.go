//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/state"
)

// What a host's sessions do while its stream is down reaches the board
// once it is back. A second node runs in a throwaway home (as in
// TestASecondNode), its exec a shell that dials only while a gate file
// exists. During a drop, a session asks a permission, runs and ends its
// turn, and a second session begins and ends; once the stream is back,
// each change appears in the agent's events once, in order, dated within
// the drop. The same holds when the stream drops again while catching up,
// when the daemon or the node restarts mid-drop (epoch kept, seq going
// on), and when the node's log is removed (a new epoch, read from its
// start, the gap in attn host list). A third home's daemon is refused.
// The on-disk log holds approvals, never what they asked to run, and no
// log names a title, folder or a session's words.
func TestEventsAcrossADrop(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h, box, third := shortHome(t), shortHome(t), shortHome(t)
	configDir, boxConfig := t.TempDir(), t.TempDir()
	stopDaemonAtEnd(t, h)
	stopDaemonAtEnd(t, third)
	stopNodeAtEnd(t, box)

	boxEnv := append(os.Environ(), "ATTN_HOME="+box.Path, "PATH="+filepath.Dir(bin)+":/usr/bin:/bin", "CLAUDE_CODE_ENTRYPOINT=cli", "GORACE=atexit_sleep_ms=0")
	sess, send := startHookSession(t, self, boxEnv)
	a := session{pid: sess.Process.Pid, cwd: "/tmp/e2e/dropped", name: "dropped-name", sessionID: "00000000-0000-4000-8000-0000000000c1", status: "busy"}
	writeTranscript(t, boxConfig, a, "e2e title across a drop")
	b := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/brief", name: "brief-name", sessionID: "00000000-0000-4000-8000-0000000000c2", status: "busy"}
	c := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/later", name: "later-name", sessionID: "00000000-0000-4000-8000-0000000000c3", status: "busy"}
	boxAgents := writeAgents(t, []session{a})
	list := func(sessions ...session) { writeAgentsTo(t, boxAgents, sessions) }
	hook := func(event, fields string) {
		send(event + ` {"session_id":"` + a.sessionID + `","hook_event_name":"` + event + `"` + fields + `}`)
	}

	stream := newGatedStream(t)
	dial := []string{"/usr/bin/env", "ATTN_HOME=" + box.Path, "ATTN_CLAUDE_BIN=" + self, "CLAUDE_CONFIG_DIR=" + boxConfig,
		agentsEnv + "=" + boxAgents, bin, "node", "dial-stdio"}
	writeConfig(t, h, map[string][]string{"box": stream.argv(dial...)})
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+self,
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		"GORACE=atexit_sleep_ms=0",
	)

	rows := awaitRows(t, bin, env, "the box's agent", func(rows []model.Agent) bool { return len(rows) == 1 && rows[0].State == model.StateRunning })
	id := byTitle(t, rows, "e2e title across a drop").ID
	if out, code := attn(t, bin, env, "agent", "seen", id); code != 0 {
		t.Fatalf("attn agent seen: exit %d\n%s", code, out)
	}
	hostNamed(t, bin, env, "box", model.HostConnected)
	ev := &eventsSeen{t: t, bin: bin, env: env}
	ev.after(id)
	epoch := nodeHello(t, box).Log.Epoch

	// Mid-turn, the stream is killed and held down.
	cut := time.Now()
	stream.down(t)
	if down := awaitRow(t, bin, env, id, func(r model.Agent) bool { return r.State == model.StateUnknown }); !strings.HasPrefix(down.Detail, "unknown: box offline since ") {
		t.Errorf("while the stream is down: %+v", down)
	}
	hostNamed(t, bin, env, "box", model.HostOffline)
	last := nodeHello(t, box).Log.Last
	step := func(change func()) {
		t.Helper()
		change()
		last = look(t, box, last+1)
	}
	step(func() {
		a.status, a.waitingFor = "waiting", "permission prompt"
		list(a)
		hook("PermissionRequest", `,"tool_name":"Bash","tool_input":{"command":"go test ./..."}`)
	})
	step(func() {
		a.status, a.waitingFor = "busy", ""
		list(a)
		hook("PostToolUse", `,"tool_name":"Bash","tool_response":"ok"`)
	})
	step(func() {
		a.status = "idle"
		list(a)
		hook("Stop", `,"last_assistant_message":"done"`)
	})
	beforeB := last
	step(func() { list(a, b) })
	step(func() { list(a) })
	back := time.Now()
	stream.up(t)
	awaitRowFor(t, bin, env, id, time.Minute, func(r model.Agent) bool { return r.State == model.StateNeedsYou && r.Because == model.BecauseTurnDone })
	got := ev.after(id)
	if want := []string{"activity needs_you approval", "activity running", "activity needs_you turn_done"}; !slices.Equal(got.words, want) {
		t.Errorf("the agent's events across the drop: %q, want %q", got.words, want)
	}
	for i, at := range got.at {
		if at.Before(cut.Truncate(time.Millisecond)) || at.After(back) {
			t.Errorf("event %d dated %v, not within the drop (%v to %v)", i, at, cut, back)
		}
	}
	if words := ev.after(agentOn(t, box, "box", beforeB, b)).words; !slices.Equal(words, []string{"agent.adopted", "run.ended"}) {
		t.Errorf("the second session's events: %q, want adopted and ended once", words)
	}
	if r := awaitRow(t, bin, env, id, func(model.Agent) bool { return true }); !r.Unread {
		t.Errorf("after its turn ended needing you: %+v, want unread", r)
	}
	if logs, err := os.ReadFile(h.DaemonLog()); err != nil || !strings.Contains(string(logs), `"msg":"host caught up","host":"box","records":5,`) {
		t.Errorf("the daemon's log doesn't say the box caught up on its 5 records: %v", err)
	}

	// The stream is killed again as it catches up.
	stream.down(t)
	awaitRow(t, bin, env, id, func(r model.Agent) bool { return r.State == model.StateUnknown })
	step(func() {
		a.status, a.waitingFor = "waiting", "permission prompt"
		list(a)
		hook("UserPromptSubmit", `,"prompt":"carry on"`)
		hook("PermissionRequest", `,"tool_name":"Bash","tool_input":{"command":"make lint"}`)
	})
	step(func() {
		a.status, a.waitingFor = "busy", ""
		list(a)
		hook("PostToolUse", `,"tool_name":"Bash","tool_response":"ok"`)
	})
	stream.upAndKillAgain(t)
	awaitRowFor(t, bin, env, id, time.Minute, func(r model.Agent) bool { return r.State == model.StateRunning })
	// The prompt's hook reaches the box's node by its socket, so the node logs it running before the ask.
	ev.expect(id, "the stream killed as it caught up", "activity running", "activity needs_you approval", "activity running")

	// And once more after.
	stream.down(t)
	awaitRow(t, bin, env, id, func(r model.Agent) bool { return r.State == model.StateUnknown })
	step(func() {
		a.status = "idle"
		list(a)
		hook("Stop", `,"last_assistant_message":"done"`)
	})
	stream.up(t)
	awaitRowFor(t, bin, env, id, time.Minute, func(r model.Agent) bool { return r.State == model.StateNeedsYou })
	ev.expect(id, "a drop after", "activity needs_you turn_done")

	// The daemon stops during a drop and starts again.
	stream.down(t)
	awaitRow(t, bin, env, id, func(r model.Agent) bool { return r.State == model.StateUnknown })
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	step(func() {
		a.status = "busy"
		list(a)
		hook("UserPromptSubmit", `,"prompt":"one more"`)
	})
	step(func() {
		a.status = "idle"
		list(a)
		hook("Stop", `,"last_assistant_message":"done"`)
	})
	stream.up(t)
	awaitRowFor(t, bin, env, id, time.Minute, func(r model.Agent) bool { return r.State == model.StateNeedsYou })
	hostNamed(t, bin, env, "box", model.HostConnected)
	ev.expect(id, "a daemon restarted in a drop", "activity running", "activity needs_you turn_done")

	// The node stops during a drop and the next dial starts it: its epoch is
	// kept and its seq goes on.
	stream.down(t)
	awaitRow(t, bin, env, id, func(r model.Agent) bool { return r.State == model.StateUnknown })
	before := nodeHello(t, box).Log
	stopNode(t, box)
	a.status, a.waitingFor = "waiting", "permission prompt"
	list(a)
	hook("UserPromptSubmit", `,"prompt":"and another"`)
	hook("PermissionRequest", `,"tool_name":"Bash","tool_input":{"command":"git push"}`)
	stream.up(t)
	awaitRowFor(t, bin, env, id, time.Minute, func(r model.Agent) bool { return r.Because == model.BecauseApproval })
	if after := nodeHello(t, box).Log; after.Epoch != before.Epoch || after.Last != before.Last+1 {
		t.Errorf("the node restarted: its log %+v, was %+v", after, before)
	}
	ev.expect(id, "a node restarted in a drop", "activity needs_you approval")

	// A third home's daemon reaching the box is refused, saying how to release
	// it.
	follows, err := os.ReadFile(h.AttnIDFile())
	if err != nil {
		t.Fatal(err)
	}
	writeConfig(t, third, map[string][]string{"box": newGatedStream(t).argv(dial...)})
	thirdEnv := append(slices.Clone(env), "ATTN_HOME="+third.Path)
	refused := hostNamed(t, bin, thirdEnv, "box", model.HostRefused)
	if want := fmt.Sprintf("refused: box's node follows another attn (%s); to follow it from this machine, stop that node and remove node/log in its home",
		strings.TrimSpace(string(follows))); refused.Why != want {
		t.Errorf("a third home's daemon: %q, want %q", refused.Why, want)
	}
	stopDaemon(t, bin, thirdEnv, third, daemonPID(t, third))

	// With the box's log removed and its node stopped: a new epoch, read from
	// its start, the gap reported.
	stream.down(t)
	awaitRow(t, bin, env, id, func(r model.Agent) bool { return r.State == model.StateUnknown })
	stopNode(t, box)
	checkNodeLogDir(t, box, []string{"go test ./...", "make lint", "git push"})
	if err := os.RemoveAll(box.NodeLogDir()); err != nil {
		t.Fatal(err)
	}
	a.status, a.waitingFor = "busy", ""
	list(a, c)
	hook("PostToolUse", `,"tool_name":"Bash","tool_response":"ok"`)
	stream.up(t)
	awaitRowFor(t, bin, env, id, time.Minute, func(r model.Agent) bool { return r.State == model.StateRunning })
	if anew := nodeHello(t, box).Log; anew.Epoch == epoch || anew.Last != 1 {
		t.Errorf("a log begun anew: %+v, was epoch %s", anew, epoch)
	}
	ev.expect(id, "a new epoch", "activity running")
	if words := ev.after(agentOn(t, box, "box", 0, c)).words; !slices.Equal(words, []string{"agent.adopted"}) {
		t.Errorf("the session begun with the new epoch: %q, want adopted once", words)
	}
	awaitFollowed(t, box, strings.TrimSpace(string(follows)))
	gapped := hostNamed(t, bin, env, "box", model.HostConnected)
	if gapped.Gap == nil || !strings.Contains(gapped.Gap.Why, "begun anew") {
		t.Errorf("the box's gap: %+v", gapped.Gap)
	}
	if out, code := attn(t, bin, env, "host", "list"); code != 0 || !strings.Contains(out, "box: a gap") {
		t.Errorf("attn host list: exit %d\n%s", code, out)
	}

	stopDaemon(t, bin, env, h, daemonPID(t, h))
	secrets := []string{a.name, a.cwd, b.name, b.cwd, c.name, c.cwd, "e2e title across a drop", "go test ./...", "carry on", "git push"}
	checkLog(t, h, secrets)
	checkNodeLog(t, box, secrets)
}

// gatedStream is a host's stream the test can kill and hold down. Its exec
// is a shell that dials only while gate exists, first writing its pid
// (the dial's, since it execs) to pid by rename, so the test never reads
// it half-written.
type gatedStream struct {
	gate, pid string
}

func newGatedStream(t *testing.T) gatedStream {
	t.Helper()
	dir := t.TempDir()
	g := gatedStream{gate: filepath.Join(dir, "gate"), pid: filepath.Join(dir, "dial.pid")}
	g.up(t)
	return g
}

func (g gatedStream) argv(dial ...string) []string {
	script := `test -e "$1" || { echo "the test holds the stream down" >&2; exit 3; }; echo $$ > "$2.new" && mv -f "$2.new" "$2"; shift 2; exec "$@"`
	return append([]string{"/bin/sh", "-c", script, "sh", g.gate, g.pid}, dial...)
}

func (g gatedStream) up(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(g.gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// down holds the stream down and kills the running one.
func (g gatedStream) down(t *testing.T) {
	t.Helper()
	if err := os.Remove(g.gate); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(g.dialPID(t), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
}

// upAndKillAgain lets the stream be dialed and kills the first dial as soon
// as it runs, as it catches up or is about to.
func (g gatedStream) upAndKillAgain(t *testing.T) {
	t.Helper()
	was := g.dialPID(t)
	g.up(t)
	deadline := time.Now().Add(time.Minute)
	for {
		if pid := g.dialPID(t); pid != was {
			if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the stream wasn't dialed again within a minute")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (g gatedStream) dialPID(t *testing.T) int {
	t.Helper()
	b, err := os.ReadFile(g.pid)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

// nodeClient is an HTTP client for the node serving h, on its socket.
func nodeClient(h home.Home) *http.Client {
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", h.NodeSocket())
	}}}
}

func nodeHello(t *testing.T, h home.Home) wire.Hello {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://node/node/v0/hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := nodeClient(h).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var hello wire.Hello
	if err := json.NewDecoder(resp.Body).Decode(&hello); err != nil || hello.Log == nil {
		t.Fatalf("the node's handshake %+v, %v", hello, err)
	}
	return hello
}

// look has h's node look until its log's last record is at least want,
// within 15 s, and returns the last record. A refresh within 2 s of a look
// answers with that look, so it asks again; a node's own look may log
// part of a change first.
func look(t *testing.T, h home.Home, want uint64) uint64 {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://node/node/v0/refresh", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := nodeClient(h).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if last := nodeHello(t, h).Log.Last; last >= want {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("the node's log isn't at record %d within 15s", want)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// stopNode stops the node serving h and waits for it to release its home.
func stopNode(t *testing.T, h home.Home) {
	t.Helper()
	_, pid, err := daemon.ProbeLock(h.NodePIDFile())
	if err != nil || pid <= 0 {
		t.Fatalf("the node's lock: pid %d, %v", pid, err)
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if held, _, err := daemon.ProbeLock(h.NodePIDFile()); err == nil && !held {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the node didn't stop within 10s")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// awaitRowFor is awaitRow within wait: a stream held down a while is
// dialed again only after a backoff of some seconds.
func awaitRowFor(t *testing.T, bin string, env []string, id string, wait time.Duration, done func(model.Agent) bool) model.Agent {
	t.Helper()
	deadline := time.Now().Add(wait)
	for {
		rows := degradedRows(t, bin, env)
		if i := slices.IndexFunc(rows, func(a model.Agent) bool { return a.ID == id }); i >= 0 && done(rows[i]) {
			return rows[i]
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: not after %v: %+v", id, wait, rows)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// agentOn is the id of host's agent for s, made from its run's key as the
// node first logged it after record after. On Linux the test's own read
// of the process's start may differ from the node's by a hundredth, each
// measuring from its own boot time.
func agentOn(t *testing.T, h home.Home, host string, after uint64, s session) string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://node/node/v0/log?after="+strconv.FormatUint(after, 10), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := nodeClient(h).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var page node.Page
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		t.Fatalf("the node's log after %d: %v", after, err)
	}
	for _, raw := range page.Records {
		var rec node.Record
		if err := json.Unmarshal(raw, &rec); err != nil {
			t.Fatal(err)
		}
		if i := slices.IndexFunc(rec.Runs, func(r node.Run) bool { return r.PID == s.pid }); i >= 0 {
			return state.AgentID(host, node.OnHost(host, rec.Runs[i].Key))
		}
	}
	t.Fatalf("no run of pid %d in the node's log after record %d", s.pid, after)
	return ""
}

// awaitFollowed waits up to 15 s for h's node log to follow attn,
// acknowledged through its last record.
func awaitFollowed(t *testing.T, h home.Home, attn string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		log := nodeHello(t, h).Log
		if log.Follows == attn && log.Acked == log.Last {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the node's log %+v, want it following %s, acknowledged through its last", log, attn)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

type eventsSeen struct {
	t    *testing.T
	bin  string
	env  []string
	seen map[string]int64
}

// newEvents is an agent's events, oldest first: each as its type, plus an
// activity's what and why, with its time.
type newEvents struct {
	words []string
	at    []time.Time
}

// after returns agent id's events since the test last read them.
func (e *eventsSeen) after(id string) newEvents {
	e.t.Helper()
	if e.seen == nil {
		e.seen = map[string]int64{}
	}
	out, code := attn(e.t, e.bin, e.env, "agent", "events", id, "--limit", "200", "--json")
	var page model.AgentEvents
	if code != 0 || json.Unmarshal([]byte(out), &page) != nil {
		e.t.Fatalf("attn agent events: exit %d\n%s", code, out)
	}
	var got newEvents
	for _, ev := range slices.Backward(page.Events) {
		if ev.Seq <= e.seen[id] {
			continue
		}
		e.seen[id] = ev.Seq
		word := ev.Type
		if ev.Type == "activity" {
			var p struct{ Activity, Because string }
			if err := json.Unmarshal(ev.Payload, &p); err != nil {
				e.t.Fatal(err)
			}
			word = strings.TrimSpace("activity " + p.Activity + " " + p.Because)
		}
		got.words, got.at = append(got.words, word), append(got.at, ev.At)
	}
	return got
}

// expect fails unless agent id's events since the last read are want,
// once each, in order.
func (e *eventsSeen) expect(id, what string, want ...string) {
	e.t.Helper()
	if got := e.after(id).words; !slices.Equal(got, want) {
		e.t.Errorf("%s: the agent's events %q, want %q", what, got, want)
	}
}

// checkNodeLogDir checks the node's on-disk log holds the approvals its
// sessions asked for, never what they asked to run.
func checkNodeLogDir(t *testing.T, h home.Home, asked []string) {
	t.Helper()
	var all []byte
	err := filepath.WalkDir(h.NodeLogDir(), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		all = append(all, b...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(all, []byte(`"Because":"approval"`)) {
		t.Error("the node's log on disk holds no approval")
	}
	for _, s := range asked {
		if bytes.Contains(all, []byte(s)) {
			t.Errorf("the node's log on disk holds what a permission asked to run: %q", s)
		}
	}
}

// checkNodeLog checks the node's log is JSON lines that never name an
// agent.
func checkNodeLog(t *testing.T, h home.Home, secrets []string) {
	t.Helper()
	b, err := os.ReadFile(h.NodeLog())
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		if !json.Valid([]byte(line)) {
			t.Errorf("node log line %d isn't JSON: %q", i+1, line)
		}
	}
	for _, s := range secrets {
		if strings.Contains(string(b), s) {
			t.Errorf("the node's log contains %q", s)
		}
	}
}
