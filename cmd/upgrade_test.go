package cmd

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/codex"
	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/setup"
	"github.com/samsar/attn/internal/ui/tui"
	"github.com/samsar/attn/internal/version"
)

// asVersion has this attn be version v.
func asVersion(t *testing.T, v string) {
	t.Helper()
	was := version.Version
	version.Version = v
	t.Cleanup(func() { version.Version = was })
}

// attnAt has the attn run be a file at path.
func (c *testCLI) attnAt(path string) {
	c.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("attn"), 0o700); err != nil {
		c.t.Fatal(err)
	}
	self, err := executable.At(path)
	if err != nil {
		c.t.Fatal(err)
	}
	c.self = self
}

// releasesAt serves GitHub's answer of which release is the newest, counting how
// often it is asked.
func releasesAt(t *testing.T, tag string) *int {
	t.Helper()
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		if r.URL.Path != "/latest" || r.UserAgent() != "attn" {
			t.Errorf("asked %s as %s", r.URL.Path, r.UserAgent())
		}
		w.Header().Set("Location", "https://example.test/releases/tag/"+tag)
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	t.Setenv(releasesVar, srv.URL)
	return &asked
}

// check is attn upgrade --check --json's answer.
func (c *testCLI) check() upgradeAnswer {
	c.t.Helper()
	c.stdout.Reset()
	if code := c.run("upgrade", "--check", "--json"); code != 0 {
		c.t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	var a upgradeAnswer
	if err := json.Unmarshal(c.stdout.Bytes(), &a); err != nil {
		c.t.Fatal(err)
	}
	return a
}

// Homebrew's attn learns of a newer one from Homebrew's copy of the formula, and
// is upgraded by brew, with GitHub never asked.
func TestUpgradeByBrew(t *testing.T) {
	asVersion(t, "v0.5.0")
	c, _ := harnessCLI(t, "")
	asked := releasesAt(t, "v9.9.9")
	prefix := t.TempDir()
	c.attnAt(filepath.Join(prefix, "Cellar", "attn", "0.5.0", "bin", "attn"))
	if a := c.check(); a != (upgradeAnswer{Version: "v0.5.0", Upgrade: "brew upgrade attn"}) {
		t.Errorf("with no copy of the formula: %+v", a)
	}
	formula := filepath.Join(prefix, "Library", "Taps", "samsar", "homebrew-tap", "Formula", "attn.rb")
	if err := os.MkdirAll(filepath.Dir(formula), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(formula, []byte("class Attn < Formula\n  version \"0.6.0\"\nend\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if a := c.check(); a.Newest != "v0.6.0" || !a.Newer {
		t.Errorf("a newer formula: %+v", a)
	}
	if code := c.run("upgrade"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	resolved, err := filepath.EvalSymlinks(prefix)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{resolved + "/bin/brew upgrade samsar/tap/attn"}; !slices.Equal(c.shown, want) {
		t.Errorf("ran %q, want %q", c.shown, want)
	}
	if code := c.run("upgrade", "--daily", "on"); code == 0 || *asked != 0 {
		t.Errorf("a daily look: exit %d, GitHub asked %d times", code, *asked)
	}
}

// The install script's attn runs that script again, and asks GitHub once a day
// at most, once you had it do so.
func TestUpgradeByScript(t *testing.T) {
	asVersion(t, "v0.5.0")
	c, userHome := harnessCLI(t, "")
	asked := releasesAt(t, "v0.6.0")
	c.attnAt(filepath.Join(userHome, scriptVersions, "0.5.0", "attn"))
	c.runsShown = func(stdin []byte) error {
		if !strings.HasPrefix(string(stdin), "#!/bin/sh\n") {
			t.Errorf("fed %.40q, want the install script", stdin)
		}
		return nil
	}
	if code := c.run("upgrade"); code != 0 || !slices.Equal(c.shown, []string{"ATTN_UPGRADING=1 /bin/sh -s"}) {
		t.Errorf("exit %d, ran %q: %s", code, c.shown, c.stderr.String())
	}
	if a := c.check(); a != (upgradeAnswer{Version: "v0.5.0", Newest: "v0.6.0", Newer: true, Upgrade: "attn upgrade"}) || *asked != 1 {
		t.Errorf("%+v, asked %d times", a, *asked)
	}

	b := boardSetup{c.deps()}
	if g := b.Glance(t.Context()); g.Newest != "" || *asked != 1 {
		t.Errorf("never told to look: %+v, asked %d times", g, *asked)
	}
	if code := c.run("upgrade", "--daily", "on"); code != 0 {
		t.Fatal(c.stderr.String())
	}
	for range 3 {
		if g := b.Glance(t.Context()); g.Newest != "v0.6.0" || *asked != 2 {
			t.Errorf("the day's look: %+v, asked %d times", g, *asked)
		}
	}
	c.elapsed = 25 * time.Hour
	if b.Glance(t.Context()); *asked != 3 {
		t.Errorf("a day on, asked %d times", *asked)
	}
}

func TestUpgradeByHand(t *testing.T) {
	c, _ := harnessCLI(t, "")
	if code := c.run("upgrade"); code != exitFailure || len(c.shown) != 0 {
		t.Errorf("exit %d, ran %q", code, c.shown)
	}
	if code := c.run("upgrade", "--daily", "sometimes"); code != exitUsage {
		t.Errorf("--daily sometimes: exit %d", code)
	}
}

// A board says once what a new version brought; a new home, which came with it,
// isn't told.
func TestNotes(t *testing.T) {
	asVersion(t, "v0.5.0")
	c, _ := harnessCLI(t, "")
	h := home.Home{Path: os.Getenv("ATTN_HOME")}
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	b := boardSetup{c.deps()}
	if g := b.Glance(t.Context()); len(g.Notes) != 0 {
		t.Errorf("a new home: %q", g.Notes)
	}
	version.Version = "v0.5.1"
	if g := b.Glance(t.Context()); !slices.Equal(g.Notes, []string{"attn is now v0.5.1"}) {
		t.Errorf("after an upgrade: %q", g.Notes)
	}
	if err := setup.Change(h, func(a *setup.Answers) { a.Seen = "v0.4.2"; a.Tell("trust them") }); err != nil {
		t.Fatal(err)
	}
	if g := b.Glance(t.Context()); len(g.Notes) != 2 || g.Notes[0] != "trust them" || !strings.HasPrefix(g.Notes[1], "attn is now v0.5.1: ") {
		t.Errorf("with a note left: %q", g.Notes)
	}
	if g := b.Glance(t.Context()); len(g.Notes) != 0 {
		t.Errorf("said again: %q", g.Notes)
	}
}

// A board whose attn was upgraded becomes the new one, where it stood.
func TestBoardReopens(t *testing.T) {
	startAPI(t, nil, healthy)
	c := &testCLI{t: t, term: true, tuiErr: &tui.ReopenError{View: "agents", Agent: "a-1"}}
	if code := c.run(); code != 0 || len(c.execs) != 1 || !slices.Equal(c.execs[0].argv, []string{boardBuild.Path, "--at-view=agents", "--at-agent=a-1"}) {
		t.Fatalf("exit %d, became %+v: %s", code, c.execs, c.stderr.String())
	}
	c.tuiErr = nil
	if code := c.run(c.execs[0].argv[1:]...); code != 0 || c.boardAt != (tui.Place{View: "agents", Agent: "a-1"}) {
		t.Errorf("exit %d, opened at %+v: %s", code, c.boardAt, c.stderr.String())
	}
}

// A new build's daemon adds the hooks that are new in it where setup put attn's
// in, leaves out those you took out, and touches no harness attn isn't in.
func TestRenewHooks(t *testing.T) {
	c, claudeSettings, codexHooks := setupCLI(t)
	log := slog.New(slog.DiscardHandler)
	c.setUp(0, "--yes", "--no-login")
	h := home.Home{Path: os.Getenv("ATTN_HOME")}
	d := c.deps()
	in := func(file string) string {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	was := in(claudeSettings) + in(codexHooks)
	d.renewHooks(t.Context(), log)
	if in(claudeSettings)+in(codexHooks) != was {
		t.Error("with nothing new it changed a file")
	}

	// As an earlier attn left them: it had no hook on the last event, and you took
	// out the first one's.
	first, last := claude.Hooks[0].Event, claude.Hooks[len(claude.Hooks)-1].Event
	var doc map[string]any
	if err := json.Unmarshal([]byte(in(claudeSettings)), &doc); err != nil {
		t.Fatal(err)
	}
	hooks := doc["hooks"].(map[string]any)
	delete(hooks, first)
	delete(hooks, last)
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeSettings, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := setup.Change(h, func(a *setup.Answers) {
		a.Hooks[claude.ID] = slices.DeleteFunc(a.Hooks[claude.ID], func(e string) bool { return e == last })
		delete(a.Hooks, codex.ID)
	}); err != nil {
		t.Fatal(err)
	}
	codexWas := in(codexHooks)
	// Your hooks run the same attn by a link of yours, and keep it.
	yours := filepath.Join(t.TempDir(), "attn")
	if err := os.Symlink(c.self.Path, yours); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeSettings, []byte(strings.ReplaceAll(in(claudeSettings), c.onPath["attn"], yours)), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		d.renewHooks(t.Context(), log)
		if err := json.Unmarshal([]byte(in(claudeSettings)), &doc); err != nil {
			t.Fatal(err)
		}
		hooks = doc["hooks"].(map[string]any)
		if hooks[first] != nil || hooks[last] == nil {
			t.Errorf("hooks on %s: %v, on %s: %v", first, hooks[first] != nil, last, hooks[last] != nil)
		}
	}
	if now := in(claudeSettings); strings.Contains(now, c.onPath["attn"]) || !strings.Contains(now, yours) {
		t.Error("the hooks don't run attn by your link any more")
	}
	if in(codexHooks) != codexWas {
		t.Error("it changed Codex's, which this home didn't put there")
	}
}
