package hookfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// testHooks mirror what attn installs: synchronous and async hooks, one
// without a timeout, one on an event the fixture already hooks and one on
// an event it doesn't, and commands with characters JSON may escape.
var testHooks = []Hook{
	{Event: "SessionStart", Command: "attn hook SessionStart", Timeout: 5},
	{Event: "PostToolUse", Command: "attn hook PostToolUse 2>/dev/null || true", Async: true, Timeout: 5},
	{Event: "PreCompact", Command: "attn hook PreCompact", Timeout: 5},
	{Event: "Stop", Command: "attn hook Stop <&- && true"},
}

func ours(command string) bool { return strings.HasPrefix(command, "attn hook ") }

func readFixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/settings.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func decode(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, b)
	}
	return v
}

// The fixture has the shape of a real settings file: an env block, 12
// hooks of the user's own on 10 events, and other keys attn must keep.
func TestAddHooksKeepsEverythingElse(t *testing.T) {
	before := readFixture(t)
	after, err := AddHooks(before, testHooks)
	if err != nil {
		t.Fatal(err)
	}
	was, now := decode(t, before), decode(t, after)
	for key, v := range was {
		if key != "hooks" && !reflect.DeepEqual(now[key], v) {
			t.Errorf("%s changed: %v → %v", key, v, now[key])
		}
	}
	if len(now) != len(was) {
		t.Errorf("%d top-level keys, want %d", len(now), len(was))
	}
	wasHooks, nowHooks := was["hooks"].(map[string]any), now["hooks"].(map[string]any)
	for event, groups := range wasHooks {
		got := nowHooks[event].([]any)
		if !reflect.DeepEqual(got[:len(groups.([]any))], groups) {
			t.Errorf("%s: the user's groups changed", event)
		}
	}
	for _, h := range testHooks {
		groups := nowHooks[h.Event].([]any)
		last := groups[len(groups)-1].(map[string]any)
		entry := map[string]any{"type": "command", "command": h.Command}
		if h.Async {
			entry["async"] = true
		}
		if h.Timeout != 0 {
			entry["timeout"] = float64(h.Timeout)
		}
		want := map[string]any{"hooks": []any{entry}}
		if !reflect.DeepEqual(last, want) {
			t.Errorf("%s: last group %v, want %v", h.Event, last, want)
		}
	}
	// Only insertions: every byte of the original is still there, in order.
	if !isSubsequence(before, after) {
		t.Error("AddHooks changed bytes it didn't add")
	}
	// Commands read as typed, with no HTML escaping.
	for _, h := range testHooks {
		if !bytes.Contains(after, []byte(`"command": "`+h.Command+`"`)) {
			t.Errorf("%q isn't written as typed:\n%s", h.Command, after)
		}
	}
}

func TestAddHooksIndentsAsTheFileDoes(t *testing.T) {
	after, err := AddHooks(readFixture(t), testHooks[2:3])
	if err != nil {
		t.Fatal(err)
	}
	want := `    ],
    "PreCompact": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "attn hook PreCompact",
            "timeout": 5
          }
        ]
      }
    ]
  },
  "enabledPlugins"`
	if !strings.Contains(string(after), want) {
		t.Errorf("the new event isn't laid out like its neighbours:\n%s", after)
	}
}

func TestAddThenRemoveIsExact(t *testing.T) {
	docs := map[string]string{
		"the fixture":          string(readFixture(t)),
		"empty":                "{}",
		"empty, with newline":  "{}\n",
		"empty, spaced":        "{ }",
		"no hooks":             "{\n  \"model\": \"opus\"\n}\n",
		"minified":             `{"model":"opus","hooks":{"Stop":[{"hooks":[{"type":"command","command":"x"}]}]}}`,
		"tabs":                 "{\n\t\"hooks\": {\n\t\t\"Stop\": [\n\t\t\t{\"hooks\": []}\n\t\t]\n\t}\n}",
		"an empty event list":  `{"hooks": {"Notification": []}}`,
		"crowded":              `{"a":[1,2,{"b":null}],"hooks":{"Stop":[{"matcher":"","hooks":[{"type":"command","command":"y"}]}],"X":[]},"z":"\"}"}`,
		"unicode and escapes":  "{\"name\": \"caf\\u00e9 \\\"q\\\"\", \"hooks\": {}, \"hooks\": {\"Stop\": [{\"hooks\": []}]}}",
		"hooks first, compact": `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"z"}]}]},"model":"x"}`,
	}
	for name, doc := range docs {
		t.Run(name, func(t *testing.T) {
			added, err := AddHooks([]byte(doc), testHooks)
			if err != nil {
				t.Fatal(err)
			}
			if !json.Valid(added) {
				t.Fatalf("not JSON:\n%s", added)
			}
			events, err := Events(added, ours)
			if err != nil {
				t.Fatal(err)
			}
			if len(events) != len(testHooks) {
				t.Errorf("events %v, want all %d", events, len(testHooks))
			}
			again, err := AddHooks(added, testHooks)
			if err != nil || !bytes.Equal(again, added) {
				t.Errorf("adding twice changed the file again (%v):\n%s", err, again)
			}
			removed, err := RemoveHooks(added, ours)
			if err != nil {
				t.Fatal(err)
			}
			if string(removed) != doc {
				t.Errorf("removed\n%s\nwant\n%s", removed, doc)
			}
		})
	}
}

// A new file holds only attn's hooks, and removing them leaves an empty
// object.
func TestAddHooksToNoFile(t *testing.T) {
	added, err := AddHooks(nil, testHooks)
	if err != nil {
		t.Fatal(err)
	}
	if events, err := Events(added, ours); err != nil || len(events) != len(testHooks) {
		t.Fatalf("Events = %v, %v", events, err)
	}
	removed, err := RemoveHooks(added, ours)
	if err != nil {
		t.Fatal(err)
	}
	if string(removed) != "{}\n" {
		t.Errorf("removed = %q", removed)
	}
}

// The user's additions next to attn's hooks stay: their hook in attn's
// group, and attn's hook in their group.
func TestRemoveHooksKeepsTheUsers(t *testing.T) {
	doc := `{"hooks":{"Stop":[` +
		`{"hooks":[{"type":"command","command":"mine"},{"type":"command","command":"attn hook Stop"}]},` +
		`{"hooks":[{"type":"command","command":"attn hook Stop","timeout":5},{"type":"command","command":"also mine"}]},` +
		`{"matcher":"","hooks":[{"type":"command","command":"attn hook Stop"}]}` +
		`],"Notification":[{"hooks":[{"type":"prompt","prompt":"attn hook Notification"}]}]}}`
	removed, err := RemoveHooks([]byte(doc), ours)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"hooks":{"Stop":[` +
		`{"hooks":[{"type":"command","command":"mine"}]},` +
		`{"hooks":[{"type":"command","command":"also mine"}]}` +
		`],"Notification":[{"hooks":[{"type":"prompt","prompt":"attn hook Notification"}]}]}}`
	if string(removed) != want {
		t.Errorf("removed\n%s\nwant\n%s", removed, want)
	}
}

// A file's events that run attn's hooks, and a key of its own that is true.
func TestEventsAndIsTrue(t *testing.T) {
	tests := []struct {
		doc    string
		events []string
		off    bool
	}{
		{"", nil, false},
		{`{}`, nil, false},
		{`{"off": true}`, nil, true},
		{`{"off": "true"}`, nil, false},
		{`{"off": false, "hooks": {"Stop": [{"hooks": [{"type": "command", "command": "attn hook Stop"}]}]}}`, []string{"Stop"}, false},
		{`{"hooks": {"off": true, "Stop": [{"hooks": [{"type": "command", "command": "other"}]}], "X": {}}}`, nil, false},
	}
	for _, tt := range tests {
		if got, err := Events([]byte(tt.doc), ours); err != nil || !slices.Equal(got, tt.events) {
			t.Errorf("Events(%s) = %v, %v; want %v", tt.doc, got, err, tt.events)
		}
		if got, err := IsTrue([]byte(tt.doc), "off"); err != nil || got != tt.off {
			t.Errorf("IsTrue(%s) = %v, %v; want %v", tt.doc, got, err, tt.off)
		}
	}
}

func TestRefusesWhatItCannotEdit(t *testing.T) {
	for _, doc := range []string{
		`not json`,
		`[]`,
		`{"a": 1,}`,
		`// a comment
{}`,
		`{"hooks": []}`,
		`{"hooks": {"Stop": {}}}`,
	} {
		if _, err := AddHooks([]byte(doc), testHooks); !errors.Is(err, ErrNotEditable) {
			t.Errorf("AddHooks(%q) = %v, want ErrNotEditable", doc, err)
		}
	}
	if _, err := RemoveHooks([]byte(`[1]`), ours); !errors.Is(err, ErrNotEditable) {
		t.Errorf("RemoveHooks of an array = %v", err)
	}
}

// FuzzAddThenRemove: any settings object comes back byte for byte after
// attn's hooks go in and out, unless it held an empty container attn adds
// to (an empty hooks object, or an empty list for one of attn's events),
// which goes with attn's hooks.
func FuzzAddThenRemove(f *testing.F) {
	f.Add(string(readFixtureF(f)))
	f.Add(`{}`)
	f.Add(`{"a":{"b":[1,{"c":"d"}]},"hooks":{"Stop":[{"hooks":[]}]}}`)
	f.Add("{\n\t\"x\": true\n}")
	f.Fuzz(func(t *testing.T, doc string) {
		root, err := parse([]byte(doc))
		if err != nil {
			return
		}
		added, err := AddHooks([]byte(doc), testHooks)
		if err != nil {
			if !errors.Is(err, ErrNotEditable) {
				t.Fatalf("AddHooks(%q): %v", doc, err)
			}
			return
		}
		if !json.Valid(added) || !isSubsequence([]byte(doc), added) {
			t.Fatalf("AddHooks(%q) = %q", doc, added)
		}
		removed, err := RemoveHooks(added, ours)
		if err != nil {
			t.Fatalf("RemoveHooks(%q): %v", added, err)
		}
		if holdsOurs(doc) || addsToEmpty(root) {
			return
		}
		if string(removed) != doc {
			t.Fatalf("round trip of %q gave %q", doc, removed)
		}
	})
}

func readFixtureF(f *testing.F) []byte {
	b, err := os.ReadFile("testdata/settings.json")
	if err != nil {
		f.Fatal(err)
	}
	return b
}

// holdsOurs reports whether doc runs attn's hooks already, which
// RemoveHooks would take out too.
func holdsOurs(doc string) bool {
	events, err := Events([]byte(doc), ours)
	return err != nil || len(events) > 0
}

// addsToEmpty reports whether AddHooks would add to an empty hooks object
// or empty event list, or meet a repeated key.
func addsToEmpty(root *node) bool {
	_, obj := root.member("hooks")
	if obj == nil {
		return false
	}
	if obj.kind != '{' || len(obj.items) == 0 || duplicated(root) || duplicated(obj) {
		return true
	}
	for _, h := range testHooks {
		if _, list := obj.member(h.Event); list != nil && len(list.items) == 0 {
			return true
		}
	}
	return false
}

func duplicated(n *node) bool {
	var keys []string
	for _, it := range n.items {
		if slices.Contains(keys, it.key) {
			return true
		}
		keys = append(keys, it.key)
	}
	return false
}

// isSubsequence reports whether every byte of a appears in b, in order.
func isSubsequence(a, b []byte) bool {
	i := 0
	for _, c := range b {
		if i < len(a) && a[i] == c {
			i++
		}
	}
	return i == len(a)
}
