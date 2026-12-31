package texteditor

import (
	"errors"
	"io/fs"
	"os/exec"
	"slices"
	"testing"
)

func TestCommand(t *testing.T) {
	const file = "/tmp/a b/it's $HOME.md"
	for _, tc := range []struct {
		name, visual, editor string
		want                 []string
		wrong                string
	}{
		{name: "vi without either", want: []string{"vi"}},
		{name: "$EDITOR", editor: "nano", want: []string{"nano"}},
		{name: "$VISUAL first", visual: "code -w", editor: "nano", want: []string{"code", "-w"}},
		{name: "a blank $VISUAL is none", visual: "  ", editor: "nano", want: []string{"nano"}},
		{name: "quoted", visual: `"/Applications/My Editor.app/run" --wait 'a  b' ""`, want: []string{"/Applications/My Editor.app/run", "--wait", "a  b", ""}},
		{name: "escaped", visual: `/opt/my\ editor a"b\"c\d"e`, want: []string{"/opt/my editor", `ab"c\de`}},
		{name: "nothing is expanded or run", visual: "vim $HOME;ls `id` *", want: []string{"vim", "$HOME;ls", "`id`", "*"}},
		{name: "an open quote", visual: `vim "a`, wrong: "$VISUAL has a quote that isn't closed"},
		{name: "a lone backslash", editor: `vim \`, wrong: "$EDITOR ends in a backslash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"VISUAL": tc.visual, "EDITOR": tc.editor}
			got, err := Command(func(k string) string { return env[k] }, file)
			if tc.wrong != "" {
				if err == nil || err.Error() != tc.wrong {
					t.Fatalf("%q, %v, want %q", got, err, tc.wrong)
				}
				return
			}
			if want := append(slices.Clone(tc.want), file); err != nil || !slices.Equal(got, want) {
				t.Errorf("%q, %v, want %q", got, err, want)
			}
		})
	}
}

func TestFailure(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&exec.Error{Name: "code", Err: exec.ErrNotFound}, "there is no code, which $VISUAL or $EDITOR names"},
		{&fs.PathError{Op: "fork/exec", Path: "/opt/code", Err: fs.ErrNotExist}, "there is no code, which $VISUAL or $EDITOR names"},
		{exec.Command("/bin/sh", "-c", "exit 3").Run(), "your editor, code, failed: exit status 3"},
		{errors.New("no terminal"), "no terminal"},
	} {
		if got := Failure("/opt/code", tc.err); got.Error() != tc.want {
			t.Errorf("%v: %q, want %q", tc.err, got, tc.want)
		}
	}
}
