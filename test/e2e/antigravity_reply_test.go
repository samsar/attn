//go:build e2e

package e2e

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// TestAntigravityReplies has attn reply to an agy it runs: typed at its prompt, and
// delivered as agy's own record has it. Whenever agy begins to ask for your approval as
// attn types, the reply never answers it: it was taken before, or isn't submitted.
func TestAntigravityReplies(t *testing.T) {
	a, _, installed := agyHosting(t)
	if !installed.SaysPaste() {
		t.Skipf("tmux %s types no replies: they need 3.7", installed.Version)
	}
	// start is a new agent, its first turn done, and its process.
	start := func(name string) (id string, pid int) {
		t.Helper()
		out, code := attn(t, a.bin, a.env, "new", "--harness", "antigravity", a.folder(t, name))
		id, _ = startedAgent(t, out, code)
		pid = a.now(t, id).PID
		if out, code := attn(t, a.bin, a.env, "reply", id, "too early"); code == 0 || !strings.Contains(out, "not typed") {
			t.Errorf("a reply before its first prompt: exit %d\n%s", code, out)
		}
		a.tell(t, pid, "prompt e2e first")
		a.tell(t, pid, "stop")
		return id, pid
	}
	// rests waits until attn sees id's turn over, after the one it was at.
	rests := func(id, turn string) string {
		t.Helper()
		waitUntil(t, "its turn's end", func() bool {
			r := a.now(t, id)
			return isTurnDone(r) && r.SessionID != "" && r.Turn != turn
		})
		return a.now(t, id).Turn
	}
	note := func(name string, pid int) string { return filepath.Join(a.home, name+strconv.Itoa(pid)) }
	answered := func(what string, pid int) {
		t.Helper()
		if b, err := os.ReadFile(note(agyAnswered, pid)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: answered at the keyboard with %q, %v", what, b, err)
		}
	}
	prompts := func(id, text string) int {
		t.Helper()
		out, code := attn(t, a.bin, a.env, "agent", "log", id)
		if code != 0 {
			t.Fatalf("attn agent log: exit %d\n%s", code, out)
		}
		return strings.Count(out, text)
	}

	id, pid := start("e2e-replies")
	turn := rests(id, "")
	for _, text := range []string{"yes, go on", "e2e line one\n\n\tand 日本語 on three\n"} {
		out, code := attnWithStdin(t, a.bin, a.env, text, "reply", id, "-")
		if code != 0 || !strings.Contains(out, "✓ delivered  Antigravity took the reply") {
			t.Fatalf("attn reply: exit %d\n%s", code, out)
		}
		waitUntil(t, "it to work", func() bool { return isRunning(a.now(t, id)) })
		a.tell(t, pid, "stop")
		turn = rests(id, turn)
	}
	if yes, three := prompts(id, "yes, go on"), prompts(id, "and 日本語 on three"); yes != 1 || three != 1 {
		t.Errorf("agy took them %d and %d times", yes, three)
	}
	for _, tt := range []struct {
		args []string
		says string
	}{
		{[]string{"/clear", "--command"}, "give it the command in its session"},
		{[]string{"!touch e2e-never"}, "give it the command in its session"},
		{[]string{"y"}, "say it in a word or more"},
	} {
		if out, code := attn(t, a.bin, a.env, append([]string{"reply", id}, tt.args...)...); code == 0 || !strings.Contains(out, tt.says) {
			t.Errorf("attn reply %q: exit %d\n%s", tt.args, code, out)
		}
	}

	// It asks, and attn may not have seen it yet.
	a.tell(t, pid, "prompt e2e to approve")
	a.tell(t, pid, "waits run_command touch e2e-never")
	if out, code := attn(t, a.bin, a.env, "reply", id, "go on then"); code == 0 {
		t.Errorf("a reply as it asks: exit %d\n%s", code, out)
	}
	answered("as it asks", pid)

	left := false
	for i, after := range []string{"0s", "40ms", "90ms", "130ms", "250ms"} {
		id, pid := start(fmt.Sprintf("e2e-raises-%d", i))
		rests(id, "")
		if err := os.WriteFile(note(agyRaises, pid), []byte(after), 0o600); err != nil {
			t.Fatal(err)
		}
		const text = "e2e go on then"
		out, code := attn(t, a.bin, a.env, "reply", id, text)
		waitUntil(t, "it to ask", func() bool { return a.now(t, id).Because == model.BecauseApproval })
		answered("an approval "+after+" after the paste", pid)
		typed := prompts(id, text)
		switch delivered := strings.Contains(out, "✓ delivered"); {
		case delivered && (code != 0 || typed != 1), !delivered && (code == 0 || typed != 0 || !strings.Contains(out, "it didn't press Enter")):
			t.Errorf("an approval %s after the paste: exit %d, taken %d times\n%s", after, code, typed, out)
		}
		t.Logf("%s: %s", after, strings.TrimSpace(out))
		if code == 0 || left {
			continue
		}

		// What is left there would go with the next: not before you have been there.
		left = true
		a.tell(t, pid, "answer no")
		rests(id, "")
		if out, code := attn(t, a.bin, a.env, "reply", id, "e2e another"); code == 0 || !strings.Contains(out, "an earlier reply may still be at its prompt") {
			t.Errorf("the next reply: exit %d\n%s", code, out)
		}
		tm := attachIn(t, a.bin, a.env, id)
		tm.waitFor(t, "its screen", showsAll(agyMark, text))
		tm.send(t, "\x15\x1c") // clears it, and detaches
		if err := tm.exited(t); err != nil {
			t.Errorf("detaching: %v", err)
		}
		waitUntil(t, "no terminal to show it", func() bool { return !a.now(t, id).Attached })
		if out, code := attn(t, a.bin, a.env, "reply", id, "e2e another"); code != 0 || prompts(id, text) != 0 {
			t.Errorf("once you have been there: exit %d\n%s", code, out)
		}
	}
	if !left {
		t.Error("no approval came between the paste and Enter")
	}
	checkLog(t, a.attnHome, []string{"planted", "e2e go on", "e2e line one", "yes, go on"})
}
