package hookfile

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
)

// placed are attn's hooks in a harness that knows each by its place.
func placed(attn string) []Hook {
	return []Hook{
		{Event: "Stop", Command: Command(attn, "x Stop"), Timeout: 5},
		{Event: "PreToolUse", Matcher: "ask", Command: Command(attn, "x PreToolUse"), Timeout: 5},
	}
}

func isPlaced(command string) bool {
	event, ok := EventOf(command)
	return ok && strings.HasPrefix(event, "x ")
}

// placesOf are the places of the commands in doc, by event, group and handler,
// as such a harness counts them.
func placesOf(t *testing.T, doc []byte) map[string][3]any {
	t.Helper()
	var file struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(doc, &file); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, doc)
	}
	places := map[string][3]any{}
	for event, groups := range file.Hooks {
		for g, group := range groups {
			for h, hook := range group.Hooks {
				places[hook.Command] = [3]any{event, g, h}
			}
		}
	}
	return places
}

func edited(t *testing.T, path string, edit func(harness.Site) (harness.Edit, error)) (doc []byte, changed bool) {
	t.Helper()
	e, err := edit(harness.Site{In: path, Backups: t.TempDir(), Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	doc, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return doc, e.Changed
}

// attn's hooks go in after everyone else's, putting them again changes
// nothing, and whatever is taken out or put anew, no other hook moves.
func TestInPlace(t *testing.T) {
	const mine = `{"hooks":[{"type":"command","command":"mine"}]}`
	path := filepath.Join(t.TempDir(), "hooks.json")
	put := func(attn string) func(harness.Site) (harness.Edit, error) {
		return func(s harness.Site) (harness.Edit, error) { return PutInPlace(s, placed(attn), isPlaced) }
	}
	take := func(s harness.Site) (harness.Edit, error) { return TakeInPlace(s, isPlaced) }
	const before = `{"description":"d","hooks":{"Stop":[` + mine + `]}}`
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}

	doc, _ := edited(t, path, put("/opt/attn"))
	stop, ask := Command("/opt/attn", "x Stop"), Command("/opt/attn", "x PreToolUse")
	if at := placesOf(t, doc); at["mine"] != [3]any{"Stop", 0, 0} || at[stop] != [3]any{"Stop", 1, 0} || at[ask] != [3]any{"PreToolUse", 0, 0} {
		t.Errorf("attn's hooks aren't last: %v", at)
	}
	if !bytes.Contains(doc, []byte(`"matcher": "ask"`)) && !bytes.Contains(doc, []byte(`"matcher":"ask"`)) {
		t.Errorf("no matcher:\n%s", doc)
	}
	if again, changed := edited(t, path, put("/opt/attn")); changed {
		t.Errorf("putting them again changed the file:\n%s", again)
	}
	if out, _ := edited(t, path, take); string(out) != before {
		t.Errorf("taken out, it is\n%s\nwant\n%s", out, before)
	}

	// Another hook of yours comes after attn's.
	added := `{"hooks":{"Stop":[` + mine + `,{"hooks":[{"type":"command","command":"` + stop + `","timeout":5}]},` + strings.ReplaceAll(mine, "mine", "later") + `]}}`
	if err := os.WriteFile(path, []byte(added), 0o600); err != nil {
		t.Fatal(err)
	}
	doc, _ = edited(t, path, put("/opt/attn"))
	if at := placesOf(t, doc); at[stop] != [3]any{"Stop", 1, 0} || at["later"] != [3]any{"Stop", 2, 0} {
		t.Errorf("a hook that was as it should be moved: %v", at)
	}
	doc, _ = edited(t, path, put("/new/attn"))
	if at := placesOf(t, doc); at["later"] != [3]any{"Stop", 2, 0} || at[Command("/new/attn", "x Stop")] != [3]any{"Stop", 3, 0} || len(at) != 4 {
		t.Errorf("attn's from another place: %v", at)
	}
	doc, _ = edited(t, path, take)
	if at := placesOf(t, doc); len(at) != 2 || at["mine"] != [3]any{"Stop", 0, 0} || at["later"] != [3]any{"Stop", 2, 0} {
		t.Errorf("attn's taken out: %v", at)
	}
	if again, changed := edited(t, path, take); changed {
		t.Errorf("taking none out changed the file:\n%s", again)
	}
}

// On a host the hooks that run another attn are someone else's: none go in beside
// them, and none of them comes out. attn's own are put right as here.
func TestInPlaceOnAHost(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hooks.json")
	on := func(attn string, edit func(harness.Site) (harness.Edit, error)) func(harness.Site) (harness.Edit, error) {
		return func(s harness.Site) (harness.Edit, error) {
			s.OnHost, s.Attn = true, attn
			return edit(s)
		}
	}
	theirs := false
	put := func(s harness.Site) (harness.Edit, error) {
		e, err := PutInPlace(s, placed(s.Attn), isPlaced)
		theirs = e.Theirs
		return e, err
	}
	take := func(s harness.Site) (harness.Edit, error) { return TakeInPlace(s, isPlaced) }

	old, err := AddHooks(nil, []Hook{{Event: "Stop", Command: Command("/home/dev/.attn/bin/attn", "x Stop"), Timeout: 9}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, old, 0o600); err != nil {
		t.Fatal(err)
	}
	doc, _ := edited(t, path, on("/home/dev/.attn/bin/attn", put))
	if theirs || !Runs(doc, placed("/home/dev/.attn/bin/attn")) || len(placesOf(t, doc)) != 2 {
		t.Errorf("its own, an older attn's: theirs %v\n%s", theirs, doc)
	}
	if _, changed := edited(t, path, on("/opt/attn", put)); changed || !theirs {
		t.Errorf("beside another attn's: changed %v, theirs %v", changed, theirs)
	}
	if _, changed := edited(t, path, on("/opt/attn", take)); changed {
		t.Error("another attn's came out")
	}
	if doc, changed := edited(t, path, on("/home/dev/.attn/bin/attn", take)); !changed || len(placesOf(t, doc)) != 0 {
		t.Errorf("its own stay:\n%s", doc)
	}
}

// One of attn's hooks that an older attn wrote otherwise is replaced.
func TestInPlaceReplacesAnotherShape(t *testing.T) {
	want := placed("/opt/attn")
	for _, was := range []Hook{
		{Event: "Stop", Command: want[0].Command, Timeout: 9},
		{Event: "Stop", Command: want[0].Command, Timeout: 5, Async: true},
		{Event: "Stop", Command: want[0].Command, Timeout: 5, Matcher: "other"},
		{Event: "Interrupt", Command: want[0].Command, Timeout: 5},
	} {
		old, err := AddHooks(nil, []Hook{was})
		if err != nil {
			t.Fatal(err)
		}
		doc, err := SettleHooks(old, want, isPlaced)
		if err != nil {
			t.Fatal(err)
		}
		if events, err := Events(doc, isPlaced); err != nil || len(events) != 0 {
			t.Errorf("%+v stays: %v, %v", was, events, err)
		}
	}
}

// Any attn's command is known for one, with the event it hands on.
func TestEventOf(t *testing.T) {
	for command, want := range map[string]string{
		Command("attn", "Stop"):                          "Stop",
		Command("/opt/homebrew/bin/attn", "x Stop"):      "x Stop",
		Command("/Users/o'brien/My Attn/attn", "x Stop"): "x Stop",
		"attn hook Stop":                                 "Stop",
		"  /bin/attn hook Stop":                          "Stop",
		"attn-dev hook Stop":                             "",
		"bin/attn hook Stop":                             "",
		"attn statusline":                                "",
		"/usr/bin/say hook Stop":                         "",
		"'/opt/attn hook Stop":                           "",
	} {
		if event, ok := EventOf(command); ok != (want != "") || (ok && event != want) {
			t.Errorf("EventOf(%q) = %q, %v; want %q", command, event, ok, want)
		}
	}
	if got := Command("/opt/attn", "Stop"); got != "/opt/attn hook Stop 2>/dev/null || true" {
		t.Errorf("Command = %q", got)
	}
}
