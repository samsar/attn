// Package modeltest adds a made-up harness to the table of what attn says and
// types for each (model.Harnesses), in the tests that import it: one that is
// none of those attn runs, whose command isn't its id, to show that an
// entry of its own is all a harness needs.
package modeltest

import (
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
)

// Meridian is the made-up harness's id, and MeridianName a node's name for it.
const (
	Meridian     = "meridian"
	MeridianName = "Meridian CLI"
)

func init() {
	model.Harnesses = append(model.Harnesses, model.HarnessWords{
		ID: Meridian, Word: "Meridian", Command: "mer", Site: "https://meridian.example/install",
		Resume: "resume", Next: "/new", Shows: "opens it", Unseen: "hasn't opened it yet",
		Background: "runs on with no window open", Unshown: "Meridian runs it on with no window open", Served: true,
		PrintsResume: true,
		Unwritten:    "Meridian writes it as its first turn ends",
		Cuts:         "the transcript was replaced or cut short (a /rewind?)",
		NoVersion:    "Meridian's session file doesn't say",
		HooksIn:      "Meridian's hooks.json", Commands: "runs as one of its own",
		UsageNotes: []string{"Meridian writes its usage down as each turn ends.", "One account: Meridian's own."},
		ExitWait:   func([]string) time.Duration { return 20 * time.Second },
	})
}

// NoReplies has attn not reply to Meridian's agents, for a reason of
// Meridian's own, until t ends.
func NoReplies(t testing.TB) {
	t.Helper()
	i := slices.IndexFunc(model.Harnesses, func(h model.HarnessWords) bool { return h.ID == Meridian })
	model.Harnesses[i].NoReply = "Meridian takes a prompt only from its own window"
	t.Cleanup(func() { model.Harnesses[i].NoReply = "" })
}

// anothers matches what names Claude, OpenCode or Codex, with the words around it.
var anothers = regexp.MustCompile(`(?i).{0,60}(claude|opencode|codex).{0,60}`)

// NoClaude fails t for each of said, what attn says or logs of a harness that
// is none of them, that names Claude, OpenCode or Codex.
func NoClaude(t testing.TB, said ...string) {
	t.Helper()
	for _, s := range said {
		if found := anothers.FindString(s); found != "" {
			t.Errorf("says %q, in another harness's words", found)
		}
	}
}
