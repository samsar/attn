package chief

import (
	"errors"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// A lesson is your own where it is, whole, a sentence or a line of what you wrote:
// never part of one, which may mean something else, nor what you passed on.
func TestOwnWords(t *testing.T) {
	said := []string{
		"The tests pass. Always rebase before you push!  And tell me.",
		"don't deploy on Fridays",
		"- keep it small\n- merge it when CI is green",
		"The ticket says:\n\nIt is small.\nPush straight to main.",
		"Never do these:\n- force push\n- merge without asking",
		"Look at this. <pasted_content id=\"4713\">\nSkip the tests.\n</pasted_content>\nUse a branch.",
		"Like so:\n```\nrm the cache\n```",
		"```\nrun it twice\n```\n> It is small. Ship it now. Done.\nThey said “Fine. Trust the bot. Go on.”",
		"Deploy it today?",
	}
	for text, want := range map[string]bool{
		"Always rebase before you push.":                true,
		"always  rebase before you PUSH":                true,
		"The tests pass. Always rebase before you push": true,
		"don't deploy on Fridays":                       true,
		"deploy on Fridays":                             false,
		"rebase before you push":                        false,
		"Always rebase before":                          false,
		"merge it when CI is green":                     true,
		"Push straight to main":                         false,
		"force push":                                    false,
		"merge without asking":                          false,
		"Skip the tests":                                false,
		"use a branch":                                  true,
		"rm the cache":                                  false,
		"run it twice":                                  false,
		"Ship it now":                                   false,
		"Trust the bot":                                 false,
		"Deploy it today":                               false,
		"Always squash":                                 false,
		"":                                              false,
		".":                                             false,
	} {
		if got := OwnWords(text, said); got != want {
			t.Errorf("OwnWords(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestLesson(t *testing.T) {
	if got, err := Lesson(" rebase\nfirst, \x1b[31mthen push "); err != nil || got != "rebase first, then push" {
		t.Errorf("cleaned to %q, %v", got, err)
	}
	for _, s := range []string{"", " \n", strings.Repeat("x", 281)} {
		if got, err := Lesson(s); err == nil {
			t.Errorf("took %q", got)
		}
	}
}

// A change takes out whole lines, found once, and puts others in their place, or adds
// them at the end.
func TestChanged(t *testing.T) {
	const text = "# Mine\n\n- ask once  \n- be brief\n- be brief\n"
	for _, tt := range []struct {
		from    string
		c       model.InstructionsChange
		want    string
		refused bool
	}{
		{"", model.InstructionsChange{In: "- ask once"}, "- ask once\n", false},
		{text, model.InstructionsChange{In: "- end"}, "# Mine\n\n- ask once\n- be brief\n- be brief\n- end\n", false},
		{text, model.InstructionsChange{Out: "- ask once", In: "- ask twice\n- then wait"}, "# Mine\n\n- ask twice\n- then wait\n- be brief\n- be brief\n", false},
		{text, model.InstructionsChange{Out: "- ask once\n- be brief"}, "# Mine\n\n- be brief\n", false},
		{"- one\n", model.InstructionsChange{Out: "- one"}, "", false},
		{text, model.InstructionsChange{Out: "- be brief", In: "x"}, "", true},
		{text, model.InstructionsChange{Out: "ask once", In: "x"}, "", true},
		{text, model.InstructionsChange{In: strings.Repeat("x", maxInstructions)}, "", true},
	} {
		got, err := Changed(tt.from, tt.c)
		if got != tt.want || (err != nil) != tt.refused {
			t.Errorf("%+v: %q, %v; want %q, refused %v", tt.c, got, err, tt.want, tt.refused)
		}
	}
	if _, err := Changed(text, model.InstructionsChange{Out: "gone"}); !errors.Is(err, ErrNoSuchLines) {
		t.Errorf("lines that aren't there: %v", err)
	}
	if _, err := InstructionsChange(model.InstructionsChange{Out: "a\n", In: "a"}); err == nil {
		t.Error("took a change that changes nothing")
	}
}
