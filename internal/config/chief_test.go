package config

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// chief: is off, on, or settings by name (harness:, the desk's harness);
// anything else is a problem at its line and column. errands: and rotate:
// are read, whatever they hold, and named as settings that do nothing.
func TestParseChief(t *testing.T) {
	for _, tt := range []struct {
		name, file string
		want       model.ChiefSetting
		unused     []string
		errs       []string
	}{
		{name: "none", file: "theme: dark\n"},
		{name: "nothing after it", file: "chief:\n"},
		{name: "off", file: "chief: off   # not today\n", want: model.ChiefSetting{Off: true}},
		{name: "on, its default", file: "chief: on\n"},
		{name: "off quoted", file: "chief: \"off\"\n", want: model.ChiefSetting{Off: true}},
		{name: "a harness", file: "chief:\n  harness: claude\n", want: model.ChiefSetting{Harness: "claude"}},
		{name: "a harness attn may have later", file: "chief:\n  harness: opencode\n", want: model.ChiefSetting{Harness: "opencode"}},
		{name: "both unused settings", file: "chief:\n  errands: [cards, memory]\n  rotate: daily\n",
			unused: []string{"chief: errands:", "chief: rotate:"}},
		{name: "beside a harness", file: "chief: {harness: claude, errands: on}\n", want: model.ChiefSetting{Harness: "claude"},
			unused: []string{"chief: errands:"}},
		{name: "errands of any value", file: "chief:\n  errands: maybe\n", unused: []string{"chief: errands:"}},
		{name: "rotate with nothing", file: "chief:\n  rotate:\n", unused: []string{"chief: rotate:"}},
		{name: "rotate twice", file: "chief:\n  rotate: daily\n  rotate: never\n", unused: []string{"chief: rotate:"},
			errs: []string{"3:3: chief: rotate: is given twice"}},
		{name: "a word it doesn't take", file: "chief: no\n",
			errs: []string{`1:8: chief: there is no "no"; give it off, on, or its settings by name (harness:, agents:, starts_a_day: and review:)`}},
		{name: "a list", file: "chief: [off]\n", errs: []string{"1:8: chief: give it off, on, or its settings by name (harness:, agents:, starts_a_day: and review:)"}},
		{name: "tagged", file: "chief: !c off\n", errs: []string{"1:8: chief: give it off, on, or its settings by name (harness:, agents:, starts_a_day: and review:)"}},
		{name: "a setting it doesn't have", file: "chief:\n  model: opus\n",
			errs: []string{`2:3: chief: there is no setting "model": chief: has harness:, agents:, starts_a_day: and review:`}},
		{name: "limits", file: "chief:\n  agents: 8\n  starts_a_day: 100\n", want: model.ChiefSetting{Agents: 8, StartsADay: 100}},
		{name: "no review", file: "chief:\n  review: off\n", want: model.ChiefSetting{NoReview: true}},
		{name: "a review", file: "chief: {review: on}\n", want: model.ChiefSetting{}},
		{name: "a review sometimes", file: "chief: {review: daily}\n", errs: []string{"1:17: chief: review: give it on or off"}},
		{name: "one limit beside a harness", file: "chief: {harness: claude, agents: 1}\n", want: model.ChiefSetting{Harness: "claude", Agents: 1}},
		{name: "no agents", file: "chief:\n  agents: 0\n",
			errs: []string{"2:11: chief: agents: give it a whole number, 1 or more, such as 5"}},
		{name: "fewer than none, and words", file: "chief:\n  agents: -1\n  starts_a_day: many\n",
			errs: []string{"2:11: chief: agents: give it a whole number, 1 or more, such as 5",
				"3:17: chief: starts_a_day: give it a whole number, 1 or more, such as 30"}},
		{name: "a limit that isn't whole, and one with nothing", file: "chief:\n  agents: 2.5\n  starts_a_day:\n",
			errs: []string{"2:11: chief: agents: give it a whole number, 1 or more, such as 5",
				"3:16: chief: starts_a_day: give it a whole number, 1 or more, such as 30"}},
		{name: "a harness that isn't a name", file: "chief:\n  harness: Claude Code\n",
			errs: []string{"2:12: chief: harness: give it a harness's name, such as claude"}},
		{name: "a harness with nothing", file: "chief:\n  harness:\n",
			errs: []string{"2:11: chief: harness: give it a harness's name, such as claude"}},
		{name: "a harness twice", file: "chief:\n  harness: claude\n  harness: opencode\n", want: model.ChiefSetting{Harness: "claude"},
			errs: []string{"3:3: chief: harness: is given twice"}},
		{name: "chief twice", file: "chief: off\nchief: on\n", want: model.ChiefSetting{Off: true}, errs: []string{"2:1: chief: is given twice"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			file, problems := Parse([]byte(tt.file))
			if file.Chief != tt.want {
				t.Errorf("chief %+v, want %+v", file.Chief, tt.want)
			}
			if !slices.Equal(file.Unused, tt.unused) {
				t.Errorf("unused %q, want %q", file.Unused, tt.unused)
			}
			var errs []string
			for _, p := range problems {
				errs = append(errs, fmt.Sprintf("%d:%d: %s", p.Line, p.Column, p.Message))
			}
			if !slices.Equal(errs, tt.errs) {
				t.Errorf("problems\n %q\nwant\n %q", errs, tt.errs)
			}
		})
	}
}

// chief: is read live: saving config.yaml changes it, and a file with
// problems keeps the setting in use.
func TestReloadTheChief(t *testing.T) {
	k, path := load(t, "chief: off\n")
	if got := k.Chief(); !got.Off {
		t.Fatalf("chief %+v, want off", got)
	}
	write(t, path, "chief:\n  harness: claude\n")
	if !k.Reload() {
		t.Fatal("a new chief: changed nothing")
	}
	if got := k.Chief(); got != (model.ChiefSetting{Harness: "claude"}) {
		t.Errorf("chief %+v, want harness claude", got)
	}
	write(t, path, "chief: maybe\n")
	if !k.Reload() {
		t.Fatal("a bad save changed nothing")
	}
	if got := k.Chief(); got != (model.ChiefSetting{Harness: "claude"}) {
		t.Errorf("a file with a problem made chief %+v", got)
	}
}

// A config.yaml with the settings that do nothing loads whole: every other
// setting holds, Check names those two, and a change attn writes leaves them
// as you wrote them.
func TestUnusedSettings(t *testing.T) {
	const old = "theme: dark\nchief:\n  harness: claude\n  errands: [cards, memory]\n  rotate: context\n"
	k, path := load(t, old)
	if got := k.Chief(); got != (model.ChiefSetting{Harness: "claude"}) {
		t.Errorf("chief %+v, want harness claude alone", got)
	}
	if p := k.Map().Config.Problems; len(p) != 0 {
		t.Errorf("problems %+v", p)
	}
	want := []string{"chief: errands:", "chief: rotate:"}
	exists, s, problems := Check(path, nil)
	if !exists || len(problems) != 0 || s.Theme != "dark" || s.Chief.Harness != "claude" || !slices.Equal(s.Unused, want) {
		t.Errorf("Check: %+v, %+v; want dark, claude and %q unused", s, problems, want)
	}
	if _, err := k.Change(model.KeyChange{Theme: model.ThemeLight}); err != nil || read(t, path) != strings.Replace(old, "dark", "light", 1) {
		t.Errorf("a change of the theme: %v, file\n%s", err, read(t, path))
	}
}
