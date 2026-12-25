package codex

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/looks"
)

// hookAnswer is Codex's answer to hooks/list, a hook each: "<attn's or
// theirs> <trust>", then "off" for one you turned off.
func hookAnswer(hooks ...string) string {
	out := make([]string, 0, len(hooks))
	for i, h := range hooks {
		f := strings.Fields(h)
		command := "/Users/test/bin/fake-hook"
		if f[0] == "attn's" {
			command = Hooks("/opt/attn")[i].Command
		}
		out = append(out, fmt.Sprintf(`{"key":"PLANTED","command":%q,"enabled":%t,"trustStatus":%q,"sourcePath":"PLANTED"}`, command, len(f) < 3, f[1]))
	}
	return `{"data":[{"cwd":"/x","hooks":[` + strings.Join(out, ",") + `],"warnings":[],"errors":[]}]}`
}

func TestStanding(t *testing.T) {
	for _, tt := range []struct {
		answer string
		want   Standing
	}{
		{hookAnswer("attn's trusted", "theirs untrusted", "attn's trusted"), HooksTrusted},
		{hookAnswer("attn's managed"), HooksTrusted},
		{hookAnswer("attn's trusted", "attn's untrusted"), HooksUntrusted},
		{hookAnswer("attn's modified"), HooksUntrusted},
		{hookAnswer("attn's trusted off"), HooksUntrusted},
		{hookAnswer("attn's something-new"), HooksUntrusted},
		{hookAnswer("theirs trusted"), HooksOff},
		{fixture(t, "app-server-0.180.0/hooks-list.json"), HooksOff}, // none of attn's
		{`{"data":[]}`, HooksOff},
	} {
		var l hookList
		if !decode([]byte(tt.answer), &l) {
			t.Fatal("not JSON")
		}
		if got := l.standing(); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.answer, got, tt.want)
		}
	}
}

// asking has w's adapter ask this test's own binary, which gives answer, and
// goes without one for "".
func (w *world) asking(answer string) (say func(answer string)) {
	w.t.Helper()
	exe, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	path := filepath.Join(w.t.TempDir(), "answer.json")
	say = func(answer string) {
		if answer == "" {
			w.remove(path)
			return
		}
		w.write(path, answer)
	}
	say(answer)
	w.a.cfg.Bin, w.a.cfg.Env = exe, []string{fakeMode + "=hooks", "ATTN_TEST_ANSWER=" + path}
	return say
}

// answered waits for the question out, if any, and returns how the hooks
// stand.
func (w *world) answered() (installed bool, waiting string) {
	w.t.Helper()
	w.a.HooksInstalled()
	for {
		w.a.trust.mu.Lock()
		asking := w.a.trust.asking
		w.a.trust.mu.Unlock()
		if !asking {
			return w.a.HooksInstalled(), w.a.HooksWaiting()
		}
		time.Sleep(time.Millisecond)
	}
}

// Codex is asked about attn's hooks once they are in, and again as its files
// change; until it answers, what it last said holds.
func TestHooksWaitForYou(t *testing.T) {
	w := newWorld(t)
	say := w.asking(hookAnswer("attn's untrusted"))
	stands := func(when string, wantInstalled bool, wantWaiting string) {
		t.Helper()
		if installed, waiting := w.answered(); installed != wantInstalled || waiting != wantWaiting {
			t.Errorf("%s: installed %t, waiting %q", when, installed, waiting)
		}
	}
	stands("not in", false, "")
	if !w.a.trust.asked.IsZero() {
		t.Error("asked about none")
	}
	hooks, config := filepath.Join(w.dir, "hooks.json"), filepath.Join(w.dir, "config.toml")
	w.write(hooks, fmt.Sprintf(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":%q}]}]}}`, Hooks("/opt/attn")[0].Command))
	stands("put in", false, Trust)
	say(hookAnswer("attn's trusted"))
	stands("nothing changed", false, Trust)
	w.write(config, "[hooks]\n")
	w.pass(time.Second)
	stands("asked a second ago", false, Trust)
	w.pass(askEvery)
	stands("trusted", true, "")

	say("")
	w.write(config, "[hooks]\n\n")
	w.pass(askEvery)
	stands("no answer", true, "")
	w.write(config, "[hooks]\n\n\n")
	w.pass(askAfterFailing)
	stands("nor the next time", true, "")
	if n := strings.Count(w.log.String(), "level=WARN"); n != 1 {
		t.Errorf("warned %d times of it: %s", n, &w.log)
	}
	say(hookAnswer("attn's modified"))
	w.pass(askEvery)
	stands("not asked again so soon", true, "")
	w.pass(askAfterFailing)
	stands("asked again", false, Trust)
	w.remove(hooks)
	stands("taken out", false, "")
	if log := w.log.String(); strings.Contains(log, "PLANTED") || strings.Contains(log, w.dir) {
		t.Errorf("the log says too much: %s", log)
	}
}

// While the hooks wait for you, a change of Codex's files has it asked within
// seconds, since you may just have trusted them; once they are trusted, or after
// a time that failed, it waits the minute. An unchanged file is never asked about
// again, and a change made while Codex is asked is.
func TestHooksAskedAgainSoonWhileTheyWait(t *testing.T) {
	w := newWorld(t)
	say := w.asking(hookAnswer("attn's untrusted"))
	config, written := filepath.Join(w.dir, "config.toml"), "[hooks]\n"
	changes := func() {
		written += "\n"
		w.write(config, written)
	}
	stands := func(when, want string) {
		t.Helper()
		if installed, waiting := w.answered(); installed != (want == "") || waiting != want {
			t.Errorf("%s: installed %t, waiting %q; want %q", when, installed, waiting, want)
		}
	}
	w.write(filepath.Join(w.dir, "hooks.json"), fmt.Sprintf(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":%q}]}]}}`, Hooks("/opt/attn")[0].Command))
	stands("put in", Trust)

	say(hookAnswer("attn's trusted"))
	w.pass(askAfterFailing)
	stands("nothing changed", Trust)
	say(hookAnswer("attn's untrusted"))
	changes()
	stands("another change", Trust)
	say(hookAnswer("attn's trusted"))
	changes()
	w.pass(askWaiting - time.Millisecond)
	stands("asked just before", Trust)
	w.pass(time.Millisecond)
	stands("trusted", "")

	say(hookAnswer("attn's modified"))
	changes()
	w.pass(askEvery - time.Millisecond)
	stands("changed within the minute", "")
	w.pass(time.Millisecond)
	stands("the minute over", Trust)

	say("")
	changes()
	w.pass(askWaiting)
	stands("no answer", Trust)
	say(hookAnswer("attn's trusted"))
	changes()
	w.pass(askEvery - time.Millisecond)
	stands("changed soon after no answer", Trust)
	say(hookAnswer("attn's untrusted"))
	w.pass(time.Millisecond)
	stands("the minute after it over", Trust)

	say("")
	answer := strings.TrimPrefix(w.a.cfg.Env[1], "ATTN_TEST_ANSWER=")
	if err := syscall.Mkfifo(answer, 0o600); err != nil { // Codex answers once it is written to
		t.Fatal(err)
	}
	changes()
	w.pass(askWaiting)
	w.a.HooksInstalled()
	changes()
	w.a.HooksInstalled()
	w.a.trust.mu.Lock()
	asking := w.a.trust.asking
	w.a.trust.mu.Unlock()
	if !asking {
		t.Fatal("not being asked")
	}
	say(hookAnswer("attn's untrusted"))
	stands("changed while it was asked", Trust)
	say("")
	say(hookAnswer("attn's trusted"))
	w.pass(askWaiting)
	stands("asked of that change too", "")
}

// Where nothing tells that Codex runs attn's hooks, it says why and what to do,
// until one of them is heard.
func TestHooksUnsure(t *testing.T) {
	installed := fmt.Sprintf(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":%q}]}]}}`, Hooks("/opt/attn")[0].Command)
	for _, tt := range []struct {
		name  string
		setUp func(w *world)
		want  string // it begins with; "" once they run
		heard string // likewise, once one has been
	}{
		{"no codex", func(w *world) {
			w.a.cfg.Bin, w.a.cfg.LookPath = "", func(string) (string, error) { return "", exec.ErrNotFound }
		}, "attn finds no codex to ask whether it runs them: set harnesses: codex: path: in config.yaml", ""},
		{"no answer", func(w *world) { w.asking("{}")("") }, "attn couldn't ask Codex whether it runs attn's hooks: codex app-server gave no answer", ""},
		{"none listed", func(w *world) { w.asking(hookAnswer("theirs trusted")) }, "Codex lists none of them", "Codex lists none of them"},
		{"trusted", func(w *world) { w.asking(hookAnswer("attn's trusted")) }, "", ""},
	} {
		w := newWorld(t)
		tt.setUp(w)
		if w.answered(); w.a.HooksUnsure() != "" {
			t.Errorf("%s, none in: %q", tt.name, w.a.HooksUnsure())
		}
		check := func(when, want string) {
			t.Helper()
			installed, waiting := w.answered()
			got := w.a.HooksUnsure()
			if installed != (want == "") || waiting != "" || !strings.HasPrefix(got, want) || (got == "") != (want == "") || strings.Contains(got, "\n") {
				t.Errorf("%s, %s: installed %t, waiting %q, unsure %q; want %q", tt.name, when, installed, waiting, got, want)
			}
		}
		hooks := filepath.Join(w.dir, "hooks.json")
		w.write(hooks, installed)
		check("in", tt.want)
		w.hook(HookStop, threadN(1), "")
		check("one heard", tt.heard)
		w.write(hooks, installed+"\n")
		w.pass(askAfterFailing)
		check("changed since", tt.want)
	}
}

// Files that can't be looked at hold nothing up: the hooks stand as last seen.
func TestHooksOnAStalledVolume(t *testing.T) {
	w := newWorld(t)
	w.asking(hookAnswer("attn's trusted"))
	hooks := filepath.Join(w.dir, "hooks.json")
	w.write(hooks, fmt.Sprintf(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":%q}]}]}}`, Hooks("/opt/attn")[0].Command))
	if installed, _ := w.answered(); !installed {
		t.Fatal("not trusted")
	}
	w.a.each = looks.New(nil, hangLimit, maxStuck)
	w.remove(hooks)
	if err := syscall.Mkfifo(hooks, 0o600); err != nil {
		t.Fatal(err)
	}
	if installed, waiting := w.a.HooksInstalled(), w.a.HooksWaiting(); !installed || waiting != "" {
		t.Errorf("while it is stalled: installed %t, waiting %q", installed, waiting)
	}
	// The read that waits goes on once something writes there.
	f, err := os.OpenFile(hooks, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}
