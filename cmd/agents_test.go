package cmd

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

func TestAgentsPlain(t *testing.T) {
	startAPI(t, boardRuns(), healthy)
	c := &testCLI{t: t}
	if code := c.run("agents", "--plain"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	id := func(key string) string { return state.AgentID("local", key) }
	want := strings.Join([]string{
		"needs_you\t◆\t" + id("pid:1:1") + "\tneeds_you\tapproval\t14m\tatlas\tfix token refresh race\tpermission prompt",
		"needs_you\t◆\t" + id("pid:2:2") + "\tneeds_you\tturn_done\t2h\tattn\tdesign attn\tturn done",
		"running\t●\t" + id("pid:4:4") + "\trunning\t-\t3d\t~\t" + strings.Repeat("a very long title ", 4) + "a very long title\tbusy",
		"running\t●\t" + id("pid:3:3") + "\trunning\t-\t45s\tcurio\tpid:3:3-name\tbusy",
	}, "\n") + "\n"
	if got := c.stdout.String(); got != want {
		t.Errorf("--plain:\n got %q\nwant %q", got, want)
	}
	if c.ensured != 1 {
		t.Errorf("ensured the daemon %d times", c.ensured)
	}
}

// Stdout can't say a list is untrustworthy, so stderr and the exit code
// do: an empty list while claude is failing isn't "no agents".
func TestAgentsWarnsWhenDegraded(t *testing.T) {
	failing := node.Health{Interval: 2 * time.Second, Harnesses: []node.HarnessHealth{{
		Harness: "claude", LastAttempt: cliNow, ConsecutiveFailures: 3, FailingSince: cliNow.Add(-time.Minute),
		LastError: "claude not found on PATH", Stale: true,
	}}}
	startAPI(t, nil, failing)
	for _, mode := range []string{"--plain", "--json"} {
		c := &testCLI{t: t}
		if code := c.run("agents", mode); code != exitDegraded {
			t.Fatalf("%s: exit %d, want 3: %s", mode, code, c.stderr.String())
		}
		if got := c.stderr.String(); !strings.HasPrefix(got, "attn: ⚠ claude agents failing since ") || !strings.HasSuffix(got, ": claude not found on PATH\n") {
			t.Errorf("%s: stderr %q", mode, got)
		}
	}
	c := &testCLI{t: t}
	if code := c.run("agents"); code != exitDegraded || c.stderr.Len() != 0 || !strings.Contains(c.stdout.String(), "⚠ claude agents failing since ") {
		t.Errorf("default listing: exit %d, stderr %q, stdout %q", code, c.stderr.String(), c.stdout.String())
	}

	startAPI(t, boardRuns(), healthy)
	if code := c.run("agents", "--plain"); code != 0 || c.stderr.Len() != 0 {
		t.Errorf("healthy: exit %d, stderr %q", code, c.stderr.String())
	}
}

func TestAgentsJSON(t *testing.T) {
	s := startAPI(t, boardRuns(), healthy)
	c := &testCLI{t: t}
	if code := c.run("agents", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	served, err := s.Client.Board(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	var printed, fromAPI any
	if err := json.Unmarshal(c.stdout.Bytes(), &printed); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, c.stdout.String())
	}
	b, err := json.Marshal(served)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &fromAPI); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(printed, fromAPI) {
		t.Errorf("--json differs from the API's board:\n%s", c.stdout.String())
	}
	if !strings.Contains(c.stdout.String(), "\n  \"view\": \"board\"") {
		t.Errorf("--json isn't indented:\n%s", c.stdout.String())
	}
}

func TestAgentsDefault(t *testing.T) {
	startAPI(t, boardRuns()[:3], healthy)
	c := &testCLI{t: t}
	if code := c.run("agents"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	got := c.stdout.String()
	if strings.ContainsRune(got, '\x1b') {
		t.Error("the listing has escape sequences")
	}
	golden(t, "agents_default.golden", got)

	// An empty column says so, and a long title is cut.
	startAPI(t, boardRuns()[3:], healthy)
	if code := c.run("agents"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	out := c.stdout.String()
	if !strings.Contains(out, "NEEDS YOU  0\n  (none)\n") || !strings.Contains(out, "a very long title a very long title a very long title a ver…  ~") {
		t.Errorf("listing:\n%s", out)
	}
}

// Archived agents (done with the session still open, dropped, and ended)
// list newest first in each form. A search narrows them, matching goals
// and done-when too, and only goes with --archived.
func TestAgentsArchived(t *testing.T) {
	s := startAPI(t, boardRuns(), healthy)
	id := func(key string) string { return state.AgentID("local", key) }
	c := &testCLI{t: t}
	for _, args := range [][]string{
		{"agent", "edit", id("pid:2:2"), "--goal", "a design doc", "--done-when", "a reviewer signs it off"},
		{"agent", "done", id("pid:1:1")}, {"agent", "drop", id("pid:2:2")},
	} {
		if code := c.run(args...); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, c.stderr.String())
		}
	}
	runs := boardRuns()
	s.Node.Set(node.Snapshot{Runs: []node.Run{runs[0], runs[2]}, Health: healthy}) // pid:2:2 and pid:4:4 end

	if code := c.run("agents", "--archived", "--plain"); code != 0 {
		t.Fatalf("--plain: exit %d: %s", code, c.stderr.String())
	}
	session := "00000000-0000-4000-8000-000000000001"
	lines := map[string]string{}
	for line := range strings.SplitSeq(strings.TrimSuffix(c.stdout.String(), "\n"), "\n") {
		lines[strings.Split(line, "\t")[2]] = line
	}
	for key, want := range map[string]string{
		"pid:1:1": "done\t✓\t" + id("pid:1:1") + "\tmarked_done\t0s\tlive\t" + session + "\t/Users/test/projects/atlas\tfix token refresh race",
		"pid:2:2": "dropped\t·\t" + id("pid:2:2") + "\tdropped\t0s\tended\t" + session + "\t/Users/test/projects/attn\tdesign attn",
		"pid:4:4": "ended\t·\t" + id("pid:4:4") + "\tprocess_ended\t0s\tended\t" + session + "\t/Users/test\t" + strings.Repeat("a very long title ", 4) + "a very long title",
	} {
		if got := lines[id(key)]; got != want {
			t.Errorf("%s:\n got %q\nwant %q", key, got, want)
		}
	}
	if len(lines) != 3 {
		t.Errorf("%d lines:\n%s", len(lines), c.stdout.String())
	}

	if code := c.run("agents", "--archived", "--search", "ATLAS"); code != 0 {
		t.Fatalf("--search: exit %d: %s", code, c.stderr.String())
	}
	golden(t, "agents_archived.golden", c.stdout.String())

	if code := c.run("agents", "--archived", "--json", "--search", "design"); code != 0 {
		t.Fatalf("--json: exit %d: %s", code, c.stderr.String())
	}
	var v model.Archived
	if err := json.Unmarshal(c.stdout.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.View != "archived" || v.Search != "design" || v.Total != 3 || v.Matching != 1 || len(v.Agents) != 1 || v.Agents[0].Left.How != model.LeftDropped {
		t.Errorf("--json: %+v", v)
	}
	for _, search := range []string{"DOC", "signs"} {
		if code := c.run("agents", "--archived", "--json", "--search", search); code != 0 {
			t.Fatalf("--search %s: exit %d: %s", search, code, c.stderr.String())
		}
		v = model.Archived{}
		if err := json.Unmarshal(c.stdout.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		if len(v.Agents) != 1 || v.Agents[0].ID != id("pid:2:2") || v.Agents[0].Goal != "a design doc" || v.Agents[0].DoneWhen != "a reviewer signs it off" {
			t.Errorf("--search %s: %+v", search, v.Agents)
		}
	}

	if code := c.run("agents", "--search", "atlas"); code != exitUsage || !strings.Contains(c.stderr.String(), "--search goes with --archived") {
		t.Errorf("--search alone: exit %d, %q", code, c.stderr.String())
	}
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update to create it)", err)
	}
	if got != string(want) {
		t.Errorf("output differs from %s (run with -update if intended):\n got:\n%s\nwant:\n%s", path, got, want)
	}
}
