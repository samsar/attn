package chief

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/agenttext"
	"github.com/samsar/attn/internal/model"
)

// Tripwires are model-free rules attn runs on an agent's running turn,
// which start an errand at once to judge how it's going instead of waiting
// for the turn to end. Each reads what attn already reads from the agent's
// transcript and view: its tool calls, by the harness's tool names, and
// whether each failed (Claude's PostToolUseFailure, written to the
// transcript as the call's result; OpenCode's call state, or a shell
// command's exit code; the status Codex ends a call with), its compactions,
// how full its context is, and how long it has run. The thresholds are
// initial guesses, to be tuned.
const (
	// sameFailures is how often the same tool call fails in a turn before
	// it trips.
	sameFailures = 3
	// sameFileEdits is how often one file is edited in a turn while a test
	// command keeps failing (testFailures times) before it trips.
	sameFileEdits = 6
	testFailures  = 2
	// longTurn is how long a turn runs without changing a file before it
	// trips.
	longTurn = 20 * time.Minute
	// fullContext is the context percentage past which it trips, and
	// compactions how many compactions within compactionWindow trip it.
	fullContext      = 90
	compactions      = 2
	compactionWindow = time.Hour
	// tokenMark is how far a turn's context grows, in tokens, with no file
	// changed, no commit and no message to the user, before it trips. An
	// initial guess, to be set from measurements.
	tokenMark = 100_000
)

// tools maps a harness's tool names to what the tripwires need: tools
// that change the files named in their input (edits), more than one with
// fileSep between them, tools that change files their input doesn't name
// (patches), and tools whose input is a command line (shells). With neither
// edits nor patches, nothing is known of the files a turn changed.
type tools struct {
	edits, patches, shells []string
	fileSep                string
}

// files are those an edit whose input is given changed, less what a long
// input's cut left out or cut short.
func (t tools) files(input string) []string {
	if t.fileSep == "" {
		return []string{input}
	}
	files := strings.Split(input, t.fileSep)
	if last := len(files) - 1; last > 0 && strings.HasSuffix(files[last], "…") {
		files = files[:last]
	}
	return files
}

// harnessTools holds each harness's tools, by id. Calls nested in
// OpenCode's execute code are out of reach: the record is execute's.
var harnessTools = map[string]tools{
	model.HarnessClaude:   {edits: []string{"Edit", "Write", "MultiEdit", "NotebookEdit"}, shells: []string{"Bash"}},
	model.HarnessOpenCode: {edits: []string{"edit", "write"}, patches: []string{"patch"}, shells: []string{"shell", "bash"}},
	model.HarnessCodex:    {edits: []string{"apply_patch"}, shells: []string{"Bash"}, fileSep: ", "},
	// Those agy 1.6.4 gives its model on a Mac, with one model and no MCP server.
	// Its patches are those that give a subagent work, a first time or again: what
	// that one edits doesn't show in the turn that gave it the work.
	model.HarnessAntigravity: {edits: []string{"write_file", "edit_file"}, patches: []string{"run_workflow", "invoke_subagent", "send_message", "swarm"}, shells: []string{"run_command"}},
}

// toolsOf returns harness id's tools (Claude Code's for an empty id), or
// none for a harness the tripwires don't know.
func toolsOf(id string) tools { return harnessTools[cmp.Or(id, model.HarnessClaude)] }

// changes reports whether a call to tool name changes a file.
func (t tools) changes(name string) bool {
	return slices.Contains(t.edits, name) || slices.Contains(t.patches, name)
}

// testCommand matches a command line running a known test runner, judged
// from the command alone, never the output.
var testCommand = regexp.MustCompile(`(?:^|[\s;&|(])(?:go test|(?:python3? -m )?pytest|(?:npm|pnpm|yarn|bun)(?: run)? test|cargo (?:test|nextest)|make test|npx (?:jest|vitest)|jest|vitest|mvn test|gradle test|(?:bundle exec )?rspec|mix test|dotnet test|phpunit)\b`)

// Trip is a fired tripwire: its rule (model.Trip…), its description, and
// the lines that tripped it, as the packet shows them.
type Trip struct {
	Rule  string
	Says  string
	Lines []string
}

// turn is what the tripwires read of a running turn: when it began, now,
// its records since then and since compactionWindow ago (each oldest
// first, as in a transcript), its context fullness in percent, how many
// tokens it grew since the turn began, and its harness's tools.
type turn struct {
	start, now time.Time
	records    []model.Record
	recent     []model.Record
	context    int
	grown      int64
	tools      tools
}

// tripwires returns the rules t trips, in listed order.
func tripwires(t turn) []Trip {
	var trips []Trip
	for _, rule := range []func(turn) (Trip, bool){repeatedFailure, editsFailingTests, longRunning, contextFull, tokensSpent} {
		if trip, ok := rule(t); ok {
			trips = append(trips, trip)
		}
	}
	return trips
}

// repeatedFailure trips when the same tool call (the same line, marked
// failed) fails sameFailures times in the turn.
func repeatedFailure(t turn) (Trip, bool) {
	failed := map[string]int{}
	var order []string
	for _, r := range t.records {
		if line, ok := failedCall(r); ok {
			if failed[line] == 0 {
				order = append(order, line)
			}
			failed[line]++
		}
	}
	for _, line := range order {
		if n := failed[line]; n >= sameFailures {
			return Trip{Rule: model.TripRepeatedFailure, Says: fmt.Sprintf("the same tool call failed %d times in this turn", n),
				Lines: []string{fmt.Sprintf("%s ×%d", line, n)}}, true
		}
	}
	return Trip{}, false
}

// editsFailingTests trips when one file is edited sameFileEdits times in
// the turn while a test command failed testFailures times.
func editsFailingTests(t turn) (Trip, bool) {
	edits := map[string]int{}
	var tests []string
	for _, r := range t.records {
		switch {
		case r.Kind != model.RecordTool || r.Tool == nil:
		case slices.Contains(t.tools.edits, r.Tool.Name) && r.Tool.Input != "":
			for _, file := range t.tools.files(r.Tool.Input) {
				edits[file]++
			}
		case slices.Contains(t.tools.shells, r.Tool.Name) && testCommand.MatchString(r.Tool.Input) && r.Tool.Result != nil && r.Tool.Result.Error:
			line, _ := failedCall(r)
			tests = append(tests, line)
		}
	}
	if len(tests) < testFailures {
		return Trip{}, false
	}
	file, n := mostEdited(edits)
	if n < sameFileEdits {
		return Trip{}, false
	}
	return Trip{Rule: model.TripEditsFailingTests, Says: fmt.Sprintf("the same file was edited %d times in this turn while a test command kept failing", n),
		Lines: []string{fmt.Sprintf("%s edited ×%d", file, n), fmt.Sprintf("%s ×%d", tests[len(tests)-1], len(tests))}}, true
}

// mostEdited returns the most edited file and its count, ties broken by
// name.
func mostEdited(edits map[string]int) (string, int) {
	files := make([]string, 0, len(edits))
	for f := range edits {
		files = append(files, f)
	}
	slices.Sort(files)
	file, n := "", 0
	for _, f := range files {
		if edits[f] > n {
			file, n = f, edits[f]
		}
	}
	return file, n
}

// longRunning trips when a turn runs longTurn without changing a file.
func longRunning(t turn) (Trip, bool) {
	ran := t.now.Sub(t.start)
	if t.start.IsZero() || ran < longTurn || t.mayHaveChangedFiles() {
		return Trip{}, false
	}
	return Trip{Rule: model.TripLongTurn, Says: "a turn has run long with no file changed",
		Lines: []string{fmt.Sprintf("running %s, no file changed, %d tool calls", model.FormatSince(ran), toolCalls(t.records))}}, true
}

// contextFull trips when the context is past fullContext percent, or on
// compactions within compactionWindow.
func contextFull(t turn) (Trip, bool) {
	if t.context > fullContext {
		return Trip{Rule: model.TripContext, Says: "its context is nearly full", Lines: []string{fmt.Sprintf("context at %d%%", t.context)}}, true
	}
	var at []string
	for _, r := range t.recent {
		if r.Kind == model.RecordNotice && r.Notice == model.NoticeCompacted && !r.At.IsZero() && t.now.Sub(r.At) <= compactionWindow {
			at = append(at, r.At.Local().Format("15:04"))
		}
	}
	if len(at) < compactions {
		return Trip{}, false
	}
	return Trip{Rule: model.TripContext, Says: fmt.Sprintf("its conversation was compacted %d times within an hour", len(at)),
		Lines: []string{"compacted at " + strings.Join(at, ", ")}}, true
}

// tokensSpent trips when a turn's context grew past tokenMark with no file
// changed, no commit and no message to the user.
func tokensSpent(t turn) (Trip, bool) {
	if t.grown < tokenMark || t.mayHaveChangedFiles() || t.committed() ||
		slices.ContainsFunc(t.records, func(r model.Record) bool { return r.Kind == model.RecordText }) {
		return Trip{}, false
	}
	return Trip{Rule: model.TripTokens, Says: "a turn spent many tokens with nothing to show",
		Lines: []string{fmt.Sprintf("its context grew %dk tokens this turn, %d tool calls, no file changed, no commit, no word", t.grown/1000, toolCalls(t.records))}}, true
}

// failedCall returns r's line, as the packet shows a tool call, if r is a
// failed call.
func failedCall(r model.Record) (string, bool) {
	if r.Kind != model.RecordTool || r.Tool == nil || r.Tool.Result == nil || !r.Tool.Result.Error {
		return "", false
	}
	line, ok := agenttext.Of(r)
	return line.Text, ok
}

// mayHaveChangedFiles reports whether t's records include a call that changed
// a file, or could without attn knowing it.
func (t turn) mayHaveChangedFiles() bool {
	return len(t.tools.edits)+len(t.tools.patches) == 0 || slices.ContainsFunc(t.records, func(r model.Record) bool {
		return r.Kind == model.RecordTool && r.Tool != nil && t.tools.changes(r.Tool.Name)
	})
}

// committed reports whether t's records include a git commit that didn't
// fail, judged from its command line.
func (t turn) committed() bool {
	return slices.ContainsFunc(t.records, func(r model.Record) bool {
		return r.Kind == model.RecordTool && r.Tool != nil && slices.Contains(t.tools.shells, r.Tool.Name) &&
			strings.Contains(r.Tool.Input, "git commit") && (r.Tool.Result == nil || !r.Tool.Result.Error)
	})
}

// toolCalls counts the tool calls in records.
func toolCalls(records []model.Record) int {
	n := 0
	for _, r := range records {
		if r.Kind == model.RecordTool {
			n++
		}
	}
	return n
}
