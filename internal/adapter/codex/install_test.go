package codex

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
)

func TestWhereItsHooksGo(t *testing.T) {
	for _, tt := range []struct {
		dir    string
		onHost bool
		want   string
	}{
		{"", false, "/home/dev/.codex/hooks.json"},
		{"/work/codex", false, "/work/codex/hooks.json"},
		{"/work/codex", true, "/work/codex/hooks.json"},
		{"work", true, "/home/dev/.codex/hooks.json"},
	} {
		p := harness.Place{Getenv: func(name string) string {
			if name != homeEnv {
				t.Errorf("read %s", name)
			}
			return tt.dir
		}, UserHome: "/home/dev", OnHost: tt.onHost}
		if got := Kind.Hooks.In(p); got != tt.want {
			t.Errorf("CODEX_HOME %q, on a host %v: %q, want %q", tt.dir, tt.onHost, got, tt.want)
		}
	}
}

// attn's hooks go after the ones there, so that Codex, which knows a hook by
// its place, trusts those as before; and come out exactly.
func TestHooksInAndOut(t *testing.T) {
	const before = `{
  "description": "mine",
  "hooks": {
    "Stop": [
      {"hooks": [{"type": "command", "command": "/Users/test/bin/fake-hook"}]}
    ]
  }
}
`
	path := filepath.Join(t.TempDir(), "hooks.json")
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	site := harness.Site{In: path, Attn: "/opt/attn", Backups: t.TempDir(), Now: time.Now()}
	e, err := Kind.Hooks.Put(site)
	if err != nil || !e.Changed || !strings.Contains(e.Did, "12 events") || !strings.Contains(e.Next, Trust) || !Kind.Hooks.Stand(site).In {
		t.Fatalf("put: %+v, %v", e, err)
	}
	var file struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
				Async   bool   `json:"async"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	if stop := file.Hooks[HookStop]; len(stop) != 2 || stop[0].Hooks[0].Command != "/Users/test/bin/fake-hook" || !IsHookCommand(stop[1].Hooks[0].Command) {
		t.Errorf("Stop = %+v", stop)
	}
	for event, groups := range file.Hooks {
		h := groups[len(groups)-1].Hooks[0]
		if !slices.Contains(HookEvents, event) || h.Timeout == 0 || !strings.Contains(h.Command, "'/opt/attn' hook codex "+event) && !strings.Contains(h.Command, "/opt/attn hook codex "+event) {
			t.Errorf("%s runs %+v", event, h)
		}
		if async := event == HookPostToolUse || event == HookPreModelRequest; h.Async != async {
			t.Errorf("%s: async %t", event, h.Async)
		}
	}
	if m := file.Hooks[HookPreToolUse][0].Matcher; m != toolQuestion {
		t.Errorf("PreToolUse matches %q", m)
	}
	if e, err := Kind.Hooks.Put(site); err != nil || e.Changed {
		t.Errorf("put again: %+v, %v", e, err)
	}
	if e, err := Kind.Hooks.Take(site); err != nil || !e.Changed {
		t.Errorf("take: %+v, %v", e, err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != before {
		t.Errorf("left:\n%s\n%v", b, err)
	}
	if e, err := Kind.Hooks.Take(site); err != nil || e.Changed || e.Did != "" || Kind.Hooks.Stand(site).In {
		t.Errorf("take again: %+v, %v", e, err)
	}
}

func TestHooksWithoutAHome(t *testing.T) {
	site := harness.Site{In: filepath.Join(t.TempDir(), "gone", "hooks.json"), Attn: "/opt/attn", Now: time.Now()}
	if _, err := Kind.Hooks.Put(site); !errors.Is(err, ErrNoHome) {
		t.Errorf("err = %v", err)
	}
	if e, err := Kind.Hooks.Take(site); err != nil || e.Changed {
		t.Errorf("take: %+v, %v", e, err)
	}
}

// On a host, a Codex that never ran has nowhere for attn's hooks, which is no
// failure: they go in as an agent starts, which is about to make its home. That
// is ~/.codex alone, in a home folder that is there.
func TestAHostsHooksWithoutAHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".codex")
	site := harness.Site{In: HooksFile(home), Attn: "/home/dev/.attn/bin/attn", OnHost: true, Backups: t.TempDir(), Now: time.Now()}
	if e, err := Kind.Hooks.Put(site); err != nil || !e.NoHome || e.Changed || Kind.Hooks.Stand(site).In {
		t.Errorf("never ran: %+v, %v", e, err)
	}
	if _, err := os.Stat(home); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("made its home: %v", err)
	}
	site.MakesHome = true
	if e, err := Kind.Hooks.Put(site); err != nil || e.NoHome || !e.Changed || !Kind.Hooks.Stand(site).In {
		t.Errorf("as it starts: %+v, %v", e, err)
	}
	if info, err := os.Stat(home); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("its home: %v, %v", info, err)
	}
	site.In = HooksFile(filepath.Join(t.TempDir(), "gone", ".codex"))
	if e, err := Kind.Hooks.Put(site); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("no home folder: %+v, %v", e, err)
	}
}

// On a host attn puts right and takes out its own hooks alone: another attn's
// stay, and none go in beside them.
func TestAHostsHooksBesideAnothers(t *testing.T) {
	const others = `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/usr/bin/true"}]},{"hooks":[{"type":"command","command":"/opt/another/attn hook codex Stop"}]}]}}` + "\n"
	home := t.TempDir()
	site := harness.Site{In: HooksFile(home), Attn: "/home/dev/.attn/bin/attn", OnHost: true, Backups: t.TempDir(), Now: time.Now()}
	if err := os.WriteFile(site.In, []byte(others), 0o600); err != nil {
		t.Fatal(err)
	}
	same := func(when string) {
		t.Helper()
		if b, err := os.ReadFile(site.In); err != nil || string(b) != others {
			t.Errorf("%s:\n%s\n%v", when, b, err)
		}
	}
	if e, err := Kind.Hooks.Put(site); err != nil || !e.Theirs || e.Changed {
		t.Errorf("put: %+v, %v", e, err)
	}
	same("put")
	if e, err := Kind.Hooks.Take(site); err != nil || e.Changed {
		t.Errorf("take: %+v, %v", e, err)
	}
	same("taken out")
	site.OnHost = false
	if e, err := Kind.Hooks.Put(site); err != nil || e.Theirs || !e.Changed {
		t.Errorf("on this machine: %+v, %v", e, err)
	}
}

func TestIsHookCommand(t *testing.T) {
	for _, h := range Hooks("/some where/attn") {
		if !IsHookCommand(h.Command) {
			t.Errorf("%s isn't attn's", h.Command)
		}
	}
	for _, command := range []string{"", "attn hook Stop", "attn hook opencode event", "attn hook codex", "attn hook codex Nothing", "echo attn hook codex Stop"} {
		if IsHookCommand(command) {
			t.Errorf("%q is attn's in Codex", command)
		}
	}
}

func TestSessionVariables(t *testing.T) {
	for name, want := range map[string]bool{"CODEX_THREAD_ID": true, "CODEX_SANDBOX": true, "CODEX_HOME": false, "PATH": false} {
		if got := Kind.Env.Session(name); got != want {
			t.Errorf("%s: %t", name, got)
		}
	}
}
