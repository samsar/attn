//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
)

var update = flag.Bool("update", false, "rewrite the recorded responses in testdata")

// TestResponses compares the daemon's answers for one scenario against the
// fake Claude with recorded ones in testdata/responses: board, agents,
// status, usage, one agent's events and attn doctor's findings as the
// daemon runs it (their topics), byte for byte except times and
// per-run values (pids, ids, temporary paths). The board and status minus
// their harnesses fields (and the board's ask for a star, which a fresh home
// with five agents makes, and its attention counts) must also match the older
// shape recorded in testdata/responses/step1, so older clients see no change. The statuses of
// the token reader, the transcripts' keeper and the search index are excluded,
// since they move as they work. The scenario has a Claude newer than two sessions, hooks
// installed, usage cached, and five sessions: one waiting on a permission
// prompt for two hours, one idle with Claude's title, one busy in its own
// terminal, one idle to the poll whose hooks say a turn began, and one whose
// hooks say what its prompt asks.
func TestResponses(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	// The responses are a fresh home's, without shortHome's config.yaml: the
	// board isn't drawn here.
	if err := os.Remove(h.Config()); err != nil {
		t.Fatal(err)
	}
	configDir, claudeDir := t.TempDir(), t.TempDir()
	installVersion(t, self, claudeDir, "2.1.302")
	stopDaemonAtEnd(t, h)
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+filepath.Join(claudeDir, "claude"),
		// The hooks find this attn, as a session's find yours.
		"PATH="+filepath.Dir(bin)+":/usr/bin:/bin",
		"CLAUDE_CODE_ENTRYPOINT=cli",
		modeEnv+"=claude",
		"GORACE=atexit_sleep_ms=0",
	)
	if out, code := attn(t, bin, env, "install", "hooks"); code != 0 {
		t.Fatalf("attn install hooks: exit %d\n%s", code, out)
	}
	if err := writeGlobalConfig(configDir, time.Now(), 12, 81); err != nil {
		t.Fatal(err)
	}

	tty := openTTY(t)
	alpha := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/alpha", name: "alpha-name", sessionID: "00000000-0000-4000-8000-0000000000a1", status: "waiting", waitingFor: "permission prompt"}
	beta := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/beta", name: "beta-name", sessionID: "00000000-0000-4000-8000-0000000000b2", status: "idle"}
	gamma := session{pid: startHelperOn(t, self, tty).Process.Pid, cwd: "/tmp/e2e/gamma", name: "gamma-name", sessionID: "00000000-0000-4000-8000-0000000000c3", status: "busy"}
	deltaCmd, toDelta := startHookSession(t, self, env)
	delta := session{pid: deltaCmd.Process.Pid, cwd: "/tmp/e2e/delta", name: "delta-name", sessionID: "00000000-0000-4000-8000-0000000000d4", status: "idle"}
	epsilonCmd, toEpsilon := startHookSession(t, self, env)
	epsilon := session{pid: epsilonCmd.Process.Pid, cwd: "/tmp/e2e/epsilon", name: "epsilon-name", sessionID: "00000000-0000-4000-8000-0000000000e5", status: "waiting", waitingFor: "permission prompt"}
	sessions := []session{alpha, beta, gamma, delta, epsilon}
	env = append(env, agentsEnv+"="+writeAgents(t, sessions))
	writeTranscript(t, configDir, beta, "e2e beta title")
	now := time.Now()
	writeVersionedRecord(t, configDir, alpha, now.Add(-2*time.Hour), "2.1.301")
	writeVersionedRecord(t, configDir, gamma, now.Add(-3*time.Minute), "2.1.302")
	writeVersionedRecord(t, configDir, delta, now.Add(-time.Minute), "2.1.301")
	writeVersionedRecord(t, configDir, epsilon, now.Add(-time.Minute), "2.1.302")

	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 || strings.Count(out, "\n") != len(sessions) {
		t.Fatalf("attn agents --plain: exit %d\n%s", code, out)
	}
	toDelta(`UserPromptSubmit {"session_id":"` + delta.sessionID + `","hook_event_name":"UserPromptSubmit","prompt":"e2e prompt"}`)
	toEpsilon(`PermissionRequest {"session_id":"` + epsilon.sessionID + `","hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{"command":"git push"}}`)
	waitUntil(t, "the hooks to show on the board", func() bool {
		var hooked int
		for _, c := range boardOf(t, bin, env).Columns {
			for _, a := range c.Rows {
				switch {
				case a.Cwd == delta.cwd && a.Activity == model.ActivityRunning:
					hooked++
				case a.Cwd == epsilon.cwd && a.Pending != nil:
					hooked++
				}
			}
		}
		return hooked == 2
	})

	agents := get(t, h, "/v1/agents")
	var list model.AgentList
	if err := json.Unmarshal(agents, &list); err != nil {
		t.Fatal(err)
	}
	n := normalizer{replace: map[string]string{
		h.Path: "<attn home>", configDir: "<claude config>", claudeDir: "<claude install>", filepath.Dir(bin): "<attn bin>", tty.Name(): "<tty>",
	}, pids: map[int]string{daemonPID(t, h): "daemon"}}
	for _, s := range sessions {
		n.pids[s.pid] = filepath.Base(s.cwd)
	}
	var deltaID string
	for _, a := range list.Agents {
		n.replace[a.ID] = "<agent " + filepath.Base(a.Cwd) + ">"
		if a.Cwd == delta.cwd {
			deltaID = a.ID
		}
	}
	for name, body := range map[string][]byte{
		"agents": agents,
		"board":  get(t, h, "/v1/views/board"),
		"status": get(t, h, "/v1/status"),
		"usage":  get(t, h, "/v1/usage"),
		"events": get(t, h, "/v1/agents/"+deltaID+"/events"),
		"doctor": doctorShape(t, get(t, h, "/v1/doctor")),
	} {
		got := n.normalize(t, body)
		if name == "status" {
			got = without(t, without(t, without(t, got, "tokens"), "transcripts"), "search")
		}
		checkResponse(t, name, got)
		if name == "board" || name == "status" {
			compareResponse(t, filepath.Join("testdata", "responses", "step1", name+".json"), without(t, without(t, without(t, got, "harnesses"), "ask_star"), "attention"))
		}
	}
}

// doctorShape is GET /v1/doctor's answer with each finding's verdict and
// words left out, which say what the machine running the test has (its
// tmux, the attn on its PATH): its topics, in order, are the recording.
func doctorShape(t *testing.T, body []byte) []byte {
	t.Helper()
	var d model.Diagnosis
	if err := json.Unmarshal(body, &d); err != nil {
		t.Fatalf("GET /v1/doctor: %v\n%s", err, body)
	}
	// Whether attn starts at login is said only where launchd or systemd answers.
	d.Findings = slices.DeleteFunc(d.Findings, func(f model.Finding) bool { return f.Topic == "login" })
	for i := range d.Findings {
		if d.Findings[i].Text == "" || d.Findings[i].Topic == "doctor" {
			t.Errorf("GET /v1/doctor: %+v", d.Findings[i])
		}
		d.Findings[i].Verdict, d.Findings[i].Text = "<verdict>", "<text>"
	}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// without removes member name from body, an indented JSON object, keeping
// normalize's indentation.
func without(t *testing.T, body []byte, name string) []byte {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(body))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		t.Fatalf("not a JSON object: %v, %v", tok, err)
	}
	var kept bytes.Buffer
	kept.WriteByte('{')
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			t.Fatal(err)
		}
		if key == name {
			continue
		}
		k, err := json.Marshal(key)
		if err != nil {
			t.Fatal(err)
		}
		if kept.Len() > 1 {
			kept.WriteByte(',')
		}
		kept.Write(k)
		kept.WriteByte(':')
		kept.Write(value)
	}
	kept.WriteByte('}')
	var out bytes.Buffer
	if err := json.Indent(&out, kept.Bytes(), "", "  "); err != nil {
		t.Fatal(err)
	}
	// Keep the API's trailing line break, which indenting preserves.
	out.Write(body[len(bytes.TrimRight(body, " \t\r\n")):])
	return out.Bytes()
}

// writeVersionedRecord writes s's session registry record as Claude Code
// version does, its status dated since.
func writeVersionedRecord(t *testing.T, configDir string, s session, since time.Time, version string) {
	t.Helper()
	start, err := platform.ProcStart(s.pid)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := json.Marshal(map[string]any{
		"pid": s.pid, "sessionId": s.sessionID, "cwd": s.cwd, "procStart": start.UTC().Format("Mon Jan _2 15:04:05 2006"),
		"kind": "interactive", "entrypoint": "cli", "status": s.status, "waitingFor": s.waitingFor,
		"statusUpdatedAt": since.UnixMilli(), "version": version,
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(configDir, "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(s.pid)+".json"), rec, 0o600); err != nil {
		t.Fatal(err)
	}
}

// get is the body of a GET of path from h's daemon, which must answer 200.
func get(t *testing.T, h home.Home, path string) []byte {
	t.Helper()
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", h.Socket())
	}}}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://attn"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: %d, %v\n%s", path, resp.StatusCode, err, body)
	}
	return body
}

// normalizer replaces per-run values with placeholders: replace's strings,
// and pids (bare and in run keys) by name.
type normalizer struct {
	replace map[string]string
	pids    map[int]string
}

var (
	timeValue = regexp.MustCompile(`"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)"`)
	// zeroTime is an unset time, which the API must never send; it gets its
	// own placeholder so a recording shows it.
	zeroTime = regexp.MustCompile(`"0001-01-01T00:00:00(Z|[+-]\d\d:\d\d)"`)
	runKey   = regexp.MustCompile(`pid:(\d+):\d+`)
	pidField = regexp.MustCompile(`"pid":(\d+)`)
	// Timing-dependent values: change and event sequences, poll durations and
	// age, attn.db's size, the daemon binary's file identity, and a pending
	// request's id (made from its hook's).
	varies = regexp.MustCompile(`"(seq|age_ms|duration_ms|took_ms|size_bytes|device|inode)":\d+|"id":"r-[A-Za-z0-9]+"`)
	// Fields present or not depending on machine and moment, left out: the
	// terminal app the test runs in, and the backup the daemon makes in the
	// background at start.
	machineFields = regexp.MustCompile(`,"terminal":"[a-z0-9]+"|,"last_backup_at":"<time>"`)
)

// normalize puts the placeholders in body and indents it.
func (n normalizer) normalize(t *testing.T, body []byte) []byte {
	t.Helper()
	s := string(body)
	// Longest first: one may begin with another.
	for {
		longest := ""
		for from := range n.replace {
			if strings.Contains(s, from) && len(from) > len(longest) {
				longest = from
			}
		}
		if longest == "" {
			break
		}
		s = strings.ReplaceAll(s, longest, n.replace[longest])
	}
	s = zeroTime.ReplaceAllString(s, `"<zero time>"`)
	s = timeValue.ReplaceAllString(s, `"<time>"`)
	s = machineFields.ReplaceAllString(s, "")
	s = runKey.ReplaceAllStringFunc(s, func(key string) string {
		pid, _ := strconv.Atoi(runKey.FindStringSubmatch(key)[1])
		return "<run " + n.name(t, pid) + ">"
	})
	s = pidField.ReplaceAllStringFunc(s, func(field string) string {
		pid, _ := strconv.Atoi(pidField.FindStringSubmatch(field)[1])
		return `"pid":"<` + n.name(t, pid) + `>"`
	})
	s = varies.ReplaceAllStringFunc(s, func(field string) string {
		name, _, _ := strings.Cut(field, ":")
		return name + `:"<varies>"`
	})
	var out bytes.Buffer
	if err := json.Indent(&out, []byte(s), "", "  "); err != nil {
		t.Fatalf("not JSON once normalized: %v\n%s", err, s)
	}
	return out.Bytes()
}

func (n normalizer) name(t *testing.T, pid int) string {
	t.Helper()
	name, ok := n.pids[pid]
	if !ok {
		t.Fatalf("a response names pid %d, which the test didn't start", pid)
	}
	return name
}

// checkResponse compares got with the recorded response name, or with
// -update records it.
func checkResponse(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", "responses", name+".json")
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	compareResponse(t, path, got)
}

// compareResponse compares got with the response recorded at path, which
// -update leaves alone.
func compareResponse(t *testing.T, path string, got []byte) {
	t.Helper()
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("the response differs from %s:\n%s", path, lineDiff(string(want), string(got)))
	}
}

// lineDiff shows where want and got first differ, and a few lines after.
func lineDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := range max(len(w), len(g)) {
		if i < len(w) && i < len(g) && w[i] == g[i] {
			continue
		}
		var b strings.Builder
		for j := i; j < i+5; j++ {
			if j < len(w) {
				fmt.Fprintf(&b, "-%d %s\n", j+1, w[j])
			}
			if j < len(g) {
				fmt.Fprintf(&b, "+%d %s\n", j+1, g[j])
			}
		}
		return b.String()
	}
	return ""
}
