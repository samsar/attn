package chief

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
)

var turnStart = time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)

// call returns a tool call at minute, failed or not.
func call(minute int, name, input string, failed bool) model.Record {
	return model.Record{Kind: model.RecordTool, At: turnStart.Add(time.Duration(minute) * time.Minute),
		Tool: &model.ToolCall{Name: name, Input: input, Result: &model.ToolResult{Error: failed, Lines: 1, Head: []string{"SECRET output"}}}}
}

// repeat returns n copies of r.
func repeat(r model.Record, n int) []model.Record { return slices.Repeat([]model.Record{r}, n) }

var openCode, codex, antigravity = toolsOf(model.HarnessOpenCode), toolsOf(model.HarnessCodex), toolsOf(model.HarnessAntigravity)

func TestTripwires(t *testing.T) {
	compacted := func(minutesAgo int) model.Record {
		return model.Record{Kind: model.RecordNotice, Notice: model.NoticeCompacted, At: turnStart.Add(30*time.Minute - time.Duration(minutesAgo)*time.Minute)}
	}
	words := model.Record{Kind: model.RecordText, Text: "trying another way"}
	for _, tt := range []struct {
		name  string
		turn  turn
		rules []string
		lines []string // the first trip's
	}{
		{
			name:  "the same call failing 3 times",
			turn:  turn{records: repeat(call(1, "Bash", "go test ./sync/...", true), 3)},
			rules: []string{model.TripRepeatedFailure},
			lines: []string{"Bash: go test ./sync/... · failed ×3"},
		},
		{
			name: "two failures, and one that worked, trip nothing",
			turn: turn{records: append(repeat(call(1, "Bash", "go test ./sync/...", true), 2), call(2, "Bash", "go test ./sync/...", false))},
		},
		{
			name: "different calls failing trip nothing",
			turn: turn{records: []model.Record{call(1, "Bash", "go vet", true), call(2, "Bash", "go build", true), call(3, "Read", "x.go", true)}},
		},
		{
			name: "a file edited 6 times while a test keeps failing",
			turn: turn{records: append(append(repeat(call(1, "Edit", "sync.go", false), 6), call(2, "Bash", "go test ./sync", true)),
				call(3, "Bash", "cd sync && npm test", true))},
			rules: []string{model.TripEditsFailingTests},
			lines: []string{"sync.go edited ×6", "Bash: cd sync && npm test · failed ×2"},
		},
		{
			name: "edits with tests passing trip nothing",
			turn: turn{records: append(repeat(call(1, "Edit", "sync.go", false), 6), call(2, "Bash", "go test ./sync", false), call(3, "Bash", "go test ./sync", false))},
		},
		{
			name: "edits while a lint named otherwise fails trip nothing",
			turn: turn{records: append(repeat(call(1, "Edit", "sync.go", false), 6), call(2, "Bash", "golangci-lint run", true), call(3, "Bash", "golangci-lint run", true))},
		},
		{
			name:  "a turn running 20 minutes with no file changed",
			turn:  turn{start: turnStart, now: turnStart.Add(21 * time.Minute), records: []model.Record{call(1, "Read", "x.go", false)}},
			rules: []string{model.TripLongTurn},
			lines: []string{"running 21m, no file changed, 1 tool calls"},
		},
		{
			name: "a long turn that changed a file trips nothing",
			turn: turn{start: turnStart, now: turnStart.Add(40 * time.Minute), records: []model.Record{call(1, "Write", "x.go", false)}},
		},
		{
			name:  "context past 90%",
			turn:  turn{context: 93},
			rules: []string{model.TripContext},
			lines: []string{"context at 93%"},
		},
		{
			name:  "2 compactions within an hour",
			turn:  turn{now: turnStart.Add(30 * time.Minute), recent: []model.Record{compacted(50), compacted(10)}},
			rules: []string{model.TripContext},
		},
		{
			name: "compactions an hour apart trip nothing",
			turn: turn{now: turnStart.Add(30 * time.Minute), recent: []model.Record{compacted(70), compacted(5)}, context: 90},
		},
		{
			name:  "tokens with nothing to show",
			turn:  turn{grown: 120_000, records: []model.Record{call(1, "Grep", "TODO", false)}},
			rules: []string{model.TripTokens},
			lines: []string{"its context grew 120k tokens this turn, 1 tool calls, no file changed, no commit, no word"},
		},
		{
			name: "tokens with a word to you trip nothing",
			turn: turn{grown: 120_000, records: []model.Record{call(1, "Grep", "TODO", false), words}},
		},
		{
			name: "tokens with a commit trip nothing",
			turn: turn{grown: 120_000, records: []model.Record{call(1, "Bash", "git commit -m fix", false)}},
		},
		{
			name:  "rules in their order",
			turn:  turn{context: 95, records: repeat(call(1, "Bash", "make", true), 4)},
			rules: []string{model.TripRepeatedFailure, model.TripContext},
			lines: []string{"Bash: make · failed ×4"},
		},
		// OpenCode's tools, by its own names.
		{
			name: "OpenCode: a file edited 6 times while a shell test keeps failing",
			turn: turn{tools: openCode, records: append(append(repeat(call(1, "edit", "sync.go", false), 6), call(2, "shell", "go test ./sync", true)),
				call(3, "bash", "go test ./sync", true))},
			rules: []string{model.TripEditsFailingTests},
			lines: []string{"sync.go edited ×6", "bash: go test ./sync · failed ×2"},
		},
		{
			name:  "OpenCode: a webfetch failing 3 times",
			turn:  turn{tools: openCode, records: repeat(call(1, "webfetch", "https://example.invalid/doc", true), 3)},
			rules: []string{model.TripRepeatedFailure},
			lines: []string{"webfetch: https://example.invalid/doc · failed ×3"},
		},
		{
			name: "OpenCode: execute's nested edits are passed over",
			turn: turn{tools: openCode, records: append(repeat(call(1, "execute", "await tools.edit({}) · 1 calls", false), 6),
				call(2, "shell", "go test ./sync", true), call(3, "shell", "go test ./sync", true))},
		},
		{
			name:  "OpenCode: a long turn of execute alone changed no file",
			turn:  turn{tools: openCode, start: turnStart, now: turnStart.Add(21 * time.Minute), records: []model.Record{call(1, "execute", "x", false)}},
			rules: []string{model.TripLongTurn},
		},
		{
			name: "OpenCode: a long turn that patched files trips nothing",
			turn: turn{tools: openCode, start: turnStart, now: turnStart.Add(40 * time.Minute), records: []model.Record{call(1, "patch", "*** Begin Patch …", false)}},
		},
		{
			name: "OpenCode: tokens with a commit trip nothing",
			turn: turn{tools: openCode, grown: 120_000, records: []model.Record{call(1, "shell", "git commit -m fix", false)}},
		},
		// Codex's: a patch names each file it changed.
		{
			name: "Codex: a file in 6 patches while a test keeps failing",
			turn: turn{tools: codex, records: slices.Concat(
				repeat(call(1, "apply_patch", "go.mod, sync.go", false), 3), repeat(call(2, "apply_patch", "sync.go", false), 3),
				repeat(call(3, "Bash", "go test ./sync", true), 2))},
			rules: []string{model.TripEditsFailingTests},
			lines: []string{"sync.go edited ×6", "Bash: go test ./sync · failed ×2"},
		},
		{
			name: "Codex: what the cut of a long patch left of a file's name is none",
			turn: turn{tools: codex, records: slices.Concat(repeat(call(1, "apply_patch", "a.go, very/long/na…", false), 5),
				repeat(call(1, "apply_patch", "b.go, very/long/na…", false), 5), repeat(call(2, "Bash", "go test ./sync", true), 2))},
		},
		{
			name: "Codex: a file a long patch names before its cut counts",
			turn: turn{tools: codex, records: slices.Concat(repeat(call(1, "apply_patch", "sync.go, very/long/na…", false), 6),
				repeat(call(3, "Bash", "go test ./sync", true), 2))},
			rules: []string{model.TripEditsFailingTests},
			lines: []string{"sync.go edited ×6", "Bash: go test ./sync · failed ×2"},
		},
		{
			name: "Codex: a long turn that patched files trips nothing",
			turn: turn{tools: codex, start: turnStart, now: turnStart.Add(40 * time.Minute), records: []model.Record{call(1, "apply_patch", "a.go, b.go", false)}},
		},
		{
			name:  "Codex: a long turn of commands alone changed no file",
			turn:  turn{tools: codex, start: turnStart, now: turnStart.Add(21 * time.Minute), records: []model.Record{call(1, "Bash", "make", false)}},
			rules: []string{model.TripLongTurn},
		},
		{
			name: "Codex: tokens with a commit trip nothing",
			turn: turn{tools: codex, grown: 120_000, records: []model.Record{call(1, "Bash", "git commit -m fix", false)}},
		},
		// Antigravity's.
		{
			name: "Antigravity: a file written once and edited 5 times while a test keeps failing",
			turn: turn{tools: antigravity, records: slices.Concat([]model.Record{call(1, "write_file", "a, b.go", false)},
				repeat(call(2, "edit_file", "a, b.go", false), 5), repeat(call(3, "run_command", "go test ./sync", true), 2))},
			rules: []string{model.TripEditsFailingTests},
			lines: []string{"a, b.go edited ×6", "run_command: go test ./sync · failed ×2"},
		},
		{
			name: "Antigravity: a long turn that edited a file trips nothing",
			turn: turn{tools: antigravity, start: turnStart, now: turnStart.Add(40 * time.Minute), grown: 120_000, records: []model.Record{call(1, "edit_file", "a.go", false)}},
		},
		{
			name:  "Antigravity: a long turn of commands alone changed no file",
			turn:  turn{tools: antigravity, start: turnStart, now: turnStart.Add(21 * time.Minute), records: []model.Record{call(1, "run_command", "make", false)}},
			rules: []string{model.TripLongTurn},
		},
		{
			name:  "Antigravity: tokens with nothing to show",
			turn:  turn{tools: antigravity, grown: 120_000, records: []model.Record{call(1, "read_file", "a.go", false), call(2, "search_web", "how", false)}},
			rules: []string{model.TripTokens},
		},
		{
			name: "Antigravity: tokens with a commit trip nothing",
			turn: turn{tools: antigravity, grown: 120_000, records: []model.Record{call(1, "run_command", "git commit -m fix", false)}},
		},
		{
			name:  "Claude: one file whose name has a comma in it",
			turn:  turn{records: append(repeat(call(1, "Edit", "a, b.go", false), 6), repeat(call(2, "Bash", "go test ./sync", true), 2)...)},
			rules: []string{model.TripEditsFailingTests},
			lines: []string{"a, b.go edited ×6", "Bash: go test ./sync · failed ×2"},
		},
		{
			name:  "OpenCode's names are no Claude's",
			turn:  turn{start: turnStart, now: turnStart.Add(21 * time.Minute), records: []model.Record{call(1, "edit", "x.go", false)}},
			rules: []string{model.TripLongTurn},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.turn.tools.shells == nil {
				tt.turn.tools = toolsOf(model.HarnessClaude)
			}
			trips := tripwires(tt.turn)
			rules := make([]string, 0, len(trips))
			for _, trip := range trips {
				rules = append(rules, trip.Rule)
				for _, l := range trip.Lines {
					if strings.Contains(l, "SECRET") {
						t.Errorf("a tool's output reached a trip: %q", l)
					}
				}
			}
			if !slices.Equal(rules, tt.rules) {
				t.Fatalf("rules %v, want %v", rules, tt.rules)
			}
			if tt.lines != nil && !slices.Equal(trips[0].Lines, tt.lines) {
				t.Errorf("lines %q, want %q", trips[0].Lines, tt.lines)
			}
		})
	}
}

// What a subagent edits doesn't show in the turn that gave it the work. So after a
// call that does, attn can't say that no file changed, nor which one did.
func TestAntigravitysHiddenEdits(t *testing.T) {
	long := turn{tools: antigravity, start: turnStart, now: turnStart.Add(40 * time.Minute), grown: 120_000}
	for tool, want := range map[string]int{"run_workflow": 0, "invoke_subagent": 0, "send_message": 0, "swarm": 0, "read_file": 2} {
		long.records = []model.Record{call(1, tool, "to do", false)}
		if trips := tripwires(long); len(trips) != want {
			t.Errorf("a long turn with %s trips %+v, want %d", tool, trips, want)
		}
		again := turn{tools: antigravity, records: append(repeat(call(1, tool, "to do", false), 6), repeat(call(2, "run_command", "go test ./sync", true), 2)...)}
		if trips := tripwires(again); len(trips) > 0 {
			t.Errorf("%s again and again while a test fails trips %+v", tool, trips)
		}
	}
}

// A harness whose edit tools aren't known trips nothing for changing no file,
// and what doesn't take knowing them still trips.
func TestTripwiresWithoutKnownEdits(t *testing.T) {
	its := toolsOf("another")
	if len(its.edits)+len(its.patches) > 0 {
		t.Fatalf("its edit tools are known: %+v", its)
	}
	long := turn{tools: its, start: turnStart, now: turnStart.Add(40 * time.Minute), grown: 120_000, records: []model.Record{call(1, "write_file", "a.go", false)}}
	if trips := tripwires(long); len(trips) > 0 {
		t.Errorf("a long turn trips %+v", trips)
	}
	edits := turn{tools: its, records: append(repeat(call(1, "edit_file", "a.go", false), 6), repeat(call(2, "shell", "go test ./sync", true), 2)...)}
	if trips := tripwires(edits); len(trips) > 0 {
		t.Errorf("edits it isn't known to make trip %+v", trips)
	}
	failing := turn{tools: its, records: repeat(call(1, "shell", "go test ./sync", true), 3)}
	if trips := tripwires(failing); len(trips) != 1 || trips[0].Rule != model.TripRepeatedFailure {
		t.Errorf("a command failing 3 times trips %+v", trips)
	}
}
