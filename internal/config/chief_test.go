package config

import (
	"fmt"
	"slices"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// chief: is off, on, or settings by name (harness:, the desk's harness;
// errands:, whether its errands run); anything else is a problem at its
// line and column.
func TestParseChief(t *testing.T) {
	for _, tt := range []struct {
		name, file string
		want       model.ChiefSetting
		errs       []string
	}{
		{name: "none", file: "theme: dark\n"},
		{name: "nothing after it", file: "chief:\n"},
		{name: "off", file: "chief: off   # not today\n", want: model.ChiefSetting{Off: true}},
		{name: "on, its default", file: "chief: on\n"},
		{name: "off quoted", file: "chief: \"off\"\n", want: model.ChiefSetting{Off: true}},
		{name: "a harness", file: "chief:\n  harness: claude\n", want: model.ChiefSetting{Harness: "claude"}},
		{name: "a harness attn may have later", file: "chief:\n  harness: opencode\n", want: model.ChiefSetting{Harness: "opencode"}},
		{name: "errands on", file: "chief:\n  errands: on\n", want: model.ChiefSetting{Errands: true}},
		{name: "errands off, their default", file: "chief:\n  errands: off\n"},
		{name: "a harness and errands", file: "chief:\n  harness: claude\n  errands: on\n", want: model.ChiefSetting{Harness: "claude", Errands: true}},
		{name: "errands it doesn't take", file: "chief:\n  errands: maybe\n",
			errs: []string{"2:12: chief: errands: give it on or off"}},
		{name: "errands twice", file: "chief:\n  errands: on\n  errands: off\n", want: model.ChiefSetting{Errands: true},
			errs: []string{"3:3: chief: errands: is given twice"}},
		{name: "a word it doesn't take", file: "chief: no\n",
			errs: []string{`1:8: chief: there is no "no"; give it off, on, or its settings by name (harness:, errands:)`}},
		{name: "a list", file: "chief: [off]\n", errs: []string{"1:8: chief: give it off, on, or its settings by name (harness:, errands:)"}},
		{name: "tagged", file: "chief: !c off\n", errs: []string{"1:8: chief: give it off, on, or its settings by name (harness:, errands:)"}},
		{name: "a setting it doesn't have", file: "chief:\n  model: opus\n",
			errs: []string{`2:3: chief: there is no setting "model": chief: has harness:, errands:`}},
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
