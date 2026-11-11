package tmux

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
)

// A run's note replaces the status line's hint (what else needs you on the
// board, "attn's tmux" in a tab), with "#" shown literally; clearing it
// brings the hint back.
func TestNoteInEveryPlace(t *testing.T) {
	s, _ := server(t)
	const id = "r-000000000041"
	create(t, s, id, agentEnv())
	env := []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"}
	const note = "attn restarts the desk onto build v2 once you leave it, or after 2 minutes without a key"

	c, err := s.BoardCommand(t.Context(), id, model.StatusLineOn, model.ViewFull, 0)
	if err != nil {
		t.Fatal(err)
	}
	board := runSized(t, c, env, 160, 30, nil)
	waitFor(t, "the agent's screen with the way back", func() bool { return board.shows(agentMark) && board.shows(backToBoard) })
	if err := s.SetHints(t.Context(), map[string]string{id: "◆ 2 others need you"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "what else needs you", func() bool { return board.shows("◆ 2 others need you" + hintGap + backToBoard) })
	if err := s.SetNote(t.Context(), id, note); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the note in place of what else needs you", func() bool {
		return board.shows(note+hintGap+backToBoard) && !board.shows("others need you")
	})
	if err := s.SetNote(t.Context(), id, "#[fg=red] #{pid}"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the note as it is", func() bool { return board.shows("#[fg=red] #{pid}" + hintGap + backToBoard) })
	if err := s.SetNote(t.Context(), id, ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "what else needs you, the note taken off", func() bool { return board.shows("◆ 2 others need you" + hintGap + backToBoard) })
	board.send(t, "\x1c")
	if err := board.exited(t); err != nil {
		t.Fatal(err)
	}

	if err := s.SetNote(t.Context(), id, note); err != nil {
		t.Fatal(err)
	}
	tab := runSized(t, mustAttach(t, s, id), env, 160, 30, nil)
	waitFor(t, "the note in a tab, in place of attn's tmux", func() bool {
		return tab.shows(note+hintGap+detach) && !tab.shows(attnsTmux)
	})
	if err := s.SetNote(t.Context(), id, ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a tab's line, the note taken off", func() bool { return tab.shows(attnsTmux + hintGap + detach) })
	tab.send(t, "\x1c")
	if err := tab.exited(t); err != nil {
		t.Fatal(err)
	}

	if err := s.SetNote(t.Context(), "r-00000000004f", note); err == nil {
		t.Error("a note on a run the server lacks: no error")
	}
}

// LastKey is zero with no terminal attached, set (to the second) on attach,
// and moved on by each key; an unknown run is ErrNoSession.
func TestLastKey(t *testing.T) {
	s, _ := server(t)
	const id = "r-000000000042"
	create(t, s, id, agentEnv())
	env := []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"}
	if at, err := s.LastKey(t.Context(), id); err != nil || !at.IsZero() {
		t.Errorf("no terminal showing it: %v, %v; want zero", at, err)
	}
	before := time.Now().Truncate(time.Second)
	tab := runIn(t, mustAttach(t, s, id), env)
	waitFor(t, "the agent's screen", func() bool { return tab.shows(agentMark) })
	attached, err := s.LastKey(t.Context(), id)
	if err != nil || attached.Before(before) {
		t.Fatalf("attached: %v, %v; want %v or later", attached, err, before)
	}
	waitFor(t, "a key moving it on", func() bool {
		tab.send(t, "k")
		at, err := s.LastKey(t.Context(), id)
		return err == nil && at.After(attached)
	})
	tab.send(t, "\x1c")
	if err := tab.exited(t); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LastKey(t.Context(), "r-00000000004f"); !errors.Is(err, ErrNoSession) {
		t.Errorf("a run the server lacks: %v, want ErrNoSession", err)
	}
}
