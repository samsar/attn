package config

import (
	"testing"

	"github.com/samsar/attn/internal/model"
)

// search: is read live, and by a daemon started on a file with a problem only
// where it can tell what the file says: attn deletes the index by it.
func TestSearchSetting(t *testing.T) {
	for _, tt := range []struct {
		name, file string
		want       model.SearchSetting
		read       bool
	}{
		{name: "no file", want: model.SearchOn, read: true},
		{name: "a file without it", file: "theme: dark\n", want: model.SearchOn, read: true},
		{name: "off", file: "search: off\n", want: model.SearchOff, read: true},
		{name: "on", file: "search: on\n", want: model.SearchOn, read: true},
		{name: "off beside a problem", file: "search: off\nmouse: bogus\n", want: model.SearchOff, read: true},
		{name: "a problem elsewhere, and none of it", file: "mouse: bogus\n", want: model.SearchOn, read: true},
		{name: "a problem beside the key named search", file: "keys:\n  search: s\nmouse: bogus\n", want: model.SearchOn, read: true},
		{name: "not one of its words", file: "search: never\n", want: model.SearchOn},
		{name: "nothing given", file: "search:\n", want: model.SearchOn},
		{name: "given twice", file: "search: off\nsearch: off\n", want: model.SearchOn},
		{name: "misspelled", file: "serach: off\n", want: model.SearchOn},
		{name: "indented under another setting", file: "chief:\n  search: off\n", want: model.SearchOn},
		{name: "in a second document", file: "theme: dark\n---\nsearch: off\n", want: model.SearchOn},
		{name: "not YAML", file: "search: off\ntheme: [\n", want: model.SearchOn},
		{name: "not settings", file: "off\n", want: model.SearchOn},
	} {
		t.Run(tt.name, func(t *testing.T) {
			k, path := load(t, tt.file)
			if s, read := k.Search(); s != tt.want || read != tt.read {
				t.Errorf("%s, read %v; want %s, %v", s, read, tt.want, tt.read)
			}
			write(t, path, "search: off\ntheme: light\n")
			k.Reload()
			if s, read := k.Search(); s != model.SearchOff || !read {
				t.Errorf("once saved off: %s, read %v", s, read)
			}
			write(t, path, "search: nope\ntheme: light\n")
			if !k.Reload() {
				t.Error("a bad save changed nothing")
			}
			if s, read := k.Search(); s != model.SearchOff || !read {
				t.Errorf("a bad save: %s, read %v", s, read)
			}
		})
	}
}
