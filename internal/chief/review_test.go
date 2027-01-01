package chief

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
)

// Words typed in several conversations come back as one, as last typed, whatever small
// words changed; those in two, those pasted, and those too short don't.
func TestRepeats(t *testing.T) {
	t0 := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	var typed []Typing
	say := func(conversation, folder, text string) {
		typed = append([]Typing{{Conversation: conversation, Folder: folder, At: t0.Add(time.Duration(len(typed)) * time.Hour), Text: text}}, typed...)
	}
	for i := range 4 {
		in, folder := fmt.Sprint("c", i), fmt.Sprint("/p/", i%2)
		say(in, folder, "Have a fresh agent review it for bugs and regressions. Fix what it finds, then open a PR to develop.")
		say(in, folder, "yes do it")
		say(in, folder, "Look at this: <pasted_content id=\"1\">the same log line in every one of them</pasted_content>")
		if i < 2 {
			say(in, folder, "only ever said this in two of them")
		}
	}
	say("c4", "/p/0", "have a fresh agent review it for bugs, and regressions please. Something else came after it here.")
	got := Repeats(typed)
	if len(got) != 2 {
		t.Fatalf("%d repeats: %+v", len(got), got)
	}
	if r := got[0]; r.Conversations != 5 || r.Times != 5 || !strings.HasPrefix(r.Text, "have a fresh agent review it for bugs, and regressions please") || len(r.Folders) != 2 ||
		!r.First.Equal(t0) || !r.Last.Equal(t0.Add(14*time.Hour)) {
		t.Errorf("the first: %+v", r)
	}
	if r := got[1]; r.Conversations != 4 || r.Text != "Fix what it finds, then open a PR to develop." {
		t.Errorf("the second: %+v", r)
	}
	if got := Repeats(nil); got == nil || len(got) != 0 {
		t.Errorf("of nothing: %#v", got)
	}
}

// Sentences typed together each time are one.
func TestRepeatsTogether(t *testing.T) {
	typed := make([]Typing, 0, 3)
	for i := range 3 {
		typed = append(typed, Typing{Conversation: strconv.Itoa(i), Text: "Read the spec first, all of it.\n- ask your questions before any code\nToken: ghp_" + strings.Repeat("a1", 18) + " goes in the header"})
	}
	got := Repeats(typed)
	if len(got) != 1 || !strings.HasPrefix(got[0].Text, "Read the spec first, all of it. - ask your questions before any code") || strings.Contains(got[0].Text, "a1a1") {
		t.Errorf("%+v", got)
	}
}

// Steps typed one after the other come back in that order.
func TestRepeatsInOrder(t *testing.T) {
	steps := []string{"Read the spec before any code.", "Write the failing test first.", "Have a fresh agent review the diff."}
	var typed []Typing
	for i := range 3 * len(steps) {
		typed = append([]Typing{{Conversation: strconv.Itoa(i / len(steps)), At: time.Unix(int64(i), 0), Text: steps[i%len(steps)]}}, typed...)
	}
	if got := Repeats(typed); len(got) != 1 || got[0].Text != strings.Join(steps, " ") {
		t.Errorf("%+v", got)
	}
}

func TestTyped(t *testing.T) {
	for in, want := range map[string]string{
		"Fix it.\n\nThen push.": "Fix it. Then push.",
		"See <pasted_content id=\"3\">a\nb</pasted_content> and ```\ncode\n``` now": "See [pasted text] and [code] now",
		"\x1b[31mred\x1b[0m":                    "red",
		"<pasted_content id=\"3\">never closed": "[pasted text]",
	} {
		if got := Typed(in); got != want {
			t.Errorf("Typed(%q) = %q, want %q", in, got, want)
		}
	}
	if got := Typed(strings.Repeat("word ", 400)); len([]rune(got)) > maxTyped {
		t.Errorf("%d characters", len([]rune(got)))
	}
	if got := Typed("use AKIAIOSFODNN7EXAMPLE there"); strings.Contains(got, "AKIA") {
		t.Errorf("a secret: %q", got)
	}
	if got := Typed("log in with\nuser: bob\npassword: hunter2correct\nhost: db1\nand look"); strings.Contains(got, "hunter2") || !strings.HasSuffix(got, "host: db1 and look") {
		t.Errorf("a password on a line of its own: %q", got)
	}
}

func TestDraft(t *testing.T) {
	good := model.LibraryDraft{Kind: model.LibraryWorkflow, Name: "review", Text: "\r\n# Review\r\n\r\n- read\x1b[31m it\r\n"}
	if d, err := Draft(good); err != nil || d.Text != "# Review\n\n- read it\n" {
		t.Errorf("%+v, %v", d, err)
	}
	for why, change := range map[string]func(*model.LibraryDraft){
		"kind is":          func(d *model.LibraryDraft) { d.Kind = model.LibraryNote },
		"name is":          func(d *model.LibraryDraft) { d.Name = "../x" },
		"text is required": func(d *model.LibraryDraft) { d.Text = " \n" },
		"6001 characters":  func(d *model.LibraryDraft) { d.Text = strings.Repeat("x", 6001) },
	} {
		d := good
		change(&d)
		if _, err := Draft(d); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: %v", why, err)
		}
	}
}
