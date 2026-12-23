package config

import (
	"fmt"
	"slices"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// transcripts: takes whose transcripts to keep and the most the copies take;
// anything else is a problem at its line and column, and the default stands.
func TestParseTranscripts(t *testing.T) {
	const gib = 1 << 30
	for _, tt := range []struct {
		name, file string
		keep       model.Keep
		max        int64
		errs       []string
	}{
		{name: "none", file: "theme: dark\n", keep: model.KeepAll, max: gib},
		{name: "nothing after it", file: "transcripts:\n", keep: model.KeepAll, max: gib},
		{name: "off", file: "transcripts:\n  keep: off   # none\n", keep: model.KeepOff, max: gib},
		{name: "both", file: "transcripts:\n  keep: board\n  max: 500MB\n", keep: model.KeepBoard, max: 500_000_000},
		{name: "binary units", file: "transcripts: {max: 2GiB}\n", keep: model.KeepAll, max: 2 * gib},
		{name: "a space before the unit", file: "transcripts:\n  max: 64 MiB\n", keep: model.KeepAll, max: 64 << 20},
		{name: "another word", file: "transcripts:\n  keep: some\n", keep: model.KeepAll, max: gib,
			errs: []string{`2:9: transcripts: keep: there is no "some"; it is all, board or off (all by default)`}},
		{name: "a size without a unit", file: "transcripts:\n  max: 500\n", keep: model.KeepAll, max: gib,
			errs: []string{"2:8: transcripts: max: give it a size, such as 1GiB or 500MB (1GiB by default)"}},
		{name: "no size at all", file: "transcripts:\n  max: 0GB\n", keep: model.KeepAll, max: gib,
			errs: []string{"2:8: transcripts: max: give it a size, such as 1GiB or 500MB (1GiB by default)"}},
		{name: "an unknown setting", file: "transcripts:\n  days: 3\n", keep: model.KeepAll, max: gib,
			errs: []string{`2:3: transcripts: there is no setting "days": transcripts: has keep: and max:`}},
		{name: "a word", file: "transcripts: off\n", keep: model.KeepAll, max: gib,
			errs: []string{"1:14: transcripts: takes its settings by name (keep:, max:)"}},
		{name: "keep twice", file: "transcripts:\n  keep: off\n  keep: all\n", keep: model.KeepOff, max: gib,
			errs: []string{"3:3: transcripts: keep: is given twice"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			file, problems := Parse([]byte(tt.file))
			if s := file.Transcripts; s.Keeps() != tt.keep || s.MaxBytes() != tt.max {
				t.Errorf("keeps %s up to %d, want %s up to %d", s.Keeps(), s.MaxBytes(), tt.keep, tt.max)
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

// The daemon reads transcripts: live: a save is a change, a bad one keeps the
// last good value, and changing a setting from the board keeps the file's.
func TestReloadTranscripts(t *testing.T) {
	k, path := load(t, "")
	is := func(when string, keep model.Keep, most int64) {
		t.Helper()
		if s, read := k.Transcripts(); s.Keeps() != keep || s.MaxBytes() != most || !read {
			t.Errorf("%s: %+v, read %v", when, s, read)
		}
	}
	is("without a file", model.KeepAll, model.DefaultKeptMax)
	write(t, path, "transcripts:\n  keep: off\n")
	if !k.Reload() {
		t.Error("a save of off changed nothing")
	}
	is("a save of off", model.KeepOff, model.DefaultKeptMax)
	write(t, path, "transcripts:\n  keep: never\n")
	if !k.Reload() {
		t.Error("a bad save changed nothing")
	}
	is("a bad save", model.KeepOff, model.DefaultKeptMax)
	write(t, path, "transcripts:\n  keep: board\n")
	k.Reload()
	if _, err := k.Change(model.KeyChange{Theme: model.ThemeDark}); err != nil {
		t.Error(err)
	}
	is("a change of the theme", model.KeepBoard, model.DefaultKeptMax)
}

// A daemon started on a file with a problem takes transcripts: from it as
// written while that section has none, and knows it doesn't have the setting
// where it can't tell: attn deletes by it.
func TestTranscriptsReadAtStart(t *testing.T) {
	const section = "transcripts:\n  keep: board\n  max: 5GiB\n"
	for _, tt := range []struct {
		name, file string
		read, set  bool
	}{
		{name: "an empty file", read: true},
		{name: "a file without it", file: "theme: dark\n", read: true},
		{name: "a problem in another setting", file: section + "mouse: bogus\n", read: true, set: true},
		{name: "a key bound twice", file: section + "keys:\n  done: x\n  drop: x\n", read: true, set: true},
		{name: "another setting misspelled", file: "thme: dark\n" + section, read: true, set: true},
		{name: "a problem in another setting, and none of it", file: "mouse: bogus\n", read: true},
		{name: "itself misspelled", file: "transcipts:\n  max: 5GiB\n"},
		{name: "indented under another setting", file: "keys:\n  drop: x\n  transcripts:\n    max: 5GiB\n"},
		{name: "in a second document", file: "theme: dark\n---\n" + section},
		{name: "a problem of its own", file: "transcripts:\n  keep: board\n  max: 5\n"},
		{name: "given twice", file: section + section},
		{name: "not YAML", file: section + "theme: [\n"},
		{name: "not settings", file: "dark\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			k, path := load(t, tt.file)
			want := model.TranscriptsSetting{}
			if tt.set {
				want = model.TranscriptsSetting{Keep: model.KeepBoard, Max: 5 << 30}
			}
			if s, read := k.Transcripts(); s != want || read != tt.read {
				t.Errorf("%+v, read %v; want %+v, %v", s, read, want, tt.read)
			}
			write(t, path, section+"theme: light\n")
			k.Reload()
			if s, read := k.Transcripts(); s != (model.TranscriptsSetting{Keep: model.KeepBoard, Max: 5 << 30}) || !read {
				t.Errorf("once fixed: %+v, read %v", s, read)
			}
		})
	}
	k, path := load(t, section)
	write(t, path, "transcripts:\n  keep: off\nmouse: bogus\n")
	if k.Reload(); k.StatusLine() != model.StatusLineOn {
		t.Error("the other settings went")
	}
	if s, read := k.Transcripts(); s.Keeps() != model.KeepOff || !read {
		t.Errorf("saved beside a problem: %+v, read %v", s, read)
	}
}
