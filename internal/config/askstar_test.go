package config

import (
	"fmt"
	"slices"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// ask_star: is true or false, true without it; anything else is a problem
// at its line and column.
func TestParseAskStar(t *testing.T) {
	for _, tt := range []struct {
		name, file string
		want       bool
		errs       []string
	}{
		{name: "none", file: "theme: dark\n", want: true},
		{name: "off", file: "ask_star: false   # packaged\n"},
		{name: "on, its default", file: "ask_star: true\n", want: true},
		{name: "a word YAML 1.1 took for false", file: "ask_star: no\n", want: true, errs: []string{"1:11: ask_star: give it true or false"}},
		{name: "quoted", file: "ask_star: \"false\"\n"},
		{name: "nothing after it", file: "ask_star:\n", want: true, errs: []string{"1:10: ask_star: give it true or false"}},
		{name: "a list", file: "ask_star: [false]\n", want: true, errs: []string{"1:11: ask_star: give it true or false"}},
		{name: "twice", file: "ask_star: false\nask_star: true\n", errs: []string{"2:1: ask_star: is given twice"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			file, problems := Parse([]byte(tt.file))
			if file.AskStar != tt.want {
				t.Errorf("ask_star %v, want %v", file.AskStar, tt.want)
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

// The daemon reads ask_star: live, true without a file; a save that turns
// it off is a change, a bad one keeps the last good value, and changing a
// setting from the board keeps the file's.
func TestReloadAskStar(t *testing.T) {
	k, path := load(t, "")
	if !k.AskStar() {
		t.Fatal("without a file, attn doesn't ask")
	}
	write(t, path, "ask_star: false\n")
	if !k.Reload() || k.AskStar() {
		t.Errorf("a save of false: asks %v", k.AskStar())
	}
	write(t, path, "ask_star: maybe\n")
	if !k.Reload() || k.AskStar() {
		t.Errorf("a bad save: asks %v", k.AskStar())
	}
	write(t, path, "ask_star: false\n")
	k.Reload()
	if _, err := k.Change(model.KeyChange{Theme: model.ThemeDark}); err != nil || k.AskStar() {
		t.Errorf("a change of the theme: %v, asks %v", err, k.AskStar())
	}
	if got := read(t, path); got != "ask_star: false\ntheme: dark\n" {
		t.Errorf("the file after the change: %q", got)
	}
}
