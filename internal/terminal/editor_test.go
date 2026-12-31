package terminal

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// An editor has the board's terminal itself, on its output too, and the board
// has it back after, whatever the editor did: one stopped as vim is at ctrl+z
// goes on, and ctrl+c ends the editor alone.
func TestEditorHasTheTerminal(t *testing.T) {
	const onTerminal = `[ -t 0 ] && [ -t 1 ] && [ -t 2 ] || exit 9; `
	t.Run("ends well", func(t *testing.T) {
		l := lendsAs(t, lendsToEditor, "/bin/sh", "-c", onTerminal+`printf '<editing>'; read -r _`)
		l.awaitsKeys(t, "<editing>")
		l.types(t, "words\r")
		l.backToTheBoard(t, false, false)
	})
	t.Run("stops itself", func(t *testing.T) {
		l := lendsAs(t, lendsToEditor, "/bin/sh", "-c", onTerminal+`printf '<editing>'; kill -TSTP 0; printf '<on>'; read -r _`)
		l.awaits(t, "<on>")
		l.awaitsKeys(t, "<on>")
		l.types(t, "\r")
		l.backToTheBoard(t, false, false)
	})
	t.Run("ctrl+c", func(t *testing.T) {
		l := lendsAs(t, lendsToEditor, "/bin/sh", "-c", `printf '<editing>'; exec sleep 600`)
		l.awaitsKeys(t, "<editing>")
		l.types(t, "\x03")
		l.backToTheBoard(t, true, false)
	})
}

// Without a terminal an editor just runs, and how it failed is its own error.
func TestEditorFails(t *testing.T) {
	wrote := filepath.Join(t.TempDir(), "wrote")
	h := NewEditor(t.Context(), []string{"/bin/sh", "-c", `echo words > "$0"`, wrote})
	h.SetStdin(strings.NewReader(""))
	h.SetStdout(&strings.Builder{})
	if err := h.Run(); err != nil {
		t.Fatal(err)
	}
	if text, err := os.ReadFile(wrote); err != nil || string(text) != "words\n" {
		t.Errorf("%q, %v", text, err)
	}
	if err := NewEditor(t.Context(), []string{"attn-no-such-editor", wrote}).Run(); !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("no such editor: %v", err)
	}
	err := NewEditor(t.Context(), []string{"/bin/sh", "-c", "exit 3"}).Run()
	if ended, ok := errors.AsType[*exec.ExitError](err); !ok || ended.ExitCode() != 3 {
		t.Errorf("exit 3: %v", err)
	}
}
