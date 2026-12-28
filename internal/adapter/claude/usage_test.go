package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
)

// cachedFixture is a global config shaped as Claude Code 2.1.289 writes it,
// every value faked, with the signed-in account's usage cached.
const cachedFixture = "testdata/globalconfig/cached-2.1.289.json"

// fakeIDs are the fixture's values attn must never pass on.
var fakeIDs = []string{"00000000-0000-4000-8000-000000000001", "someone@example.invalid", "Example Organization"}

// globalConfigWith writes the fixture, modified by edit, to a file of its
// own.
func globalConfigWith(t *testing.T, edit func(cfg map[string]any)) string {
	t.Helper()
	b, err := os.ReadFile(cachedFixture)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	edit(cfg)
	if b, err = json.MarshalIndent(cfg, "", "  "); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), ".claude.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// in returns the object at keys within cfg.
func in(cfg map[string]any, keys ...string) map[string]any {
	for _, k := range keys {
		cfg = cfg[k].(map[string]any)
	}
	return cfg
}

// The usage is Claude's one limit, always with both its windows, a window
// without a number where Claude caches no whole one.
func TestReadUsageCache(t *testing.T) {
	fetched := time.Date(2026, 9, 21, 14, 13, 20, 0, time.UTC)
	five := model.LimitWindow{Slot: "five_hour", Minutes: 300, UsedPercent: new(8.0), ResetsAt: time.Date(2026, 9, 21, 16, 39, 59, 540220000, time.UTC)}
	seven := model.LimitWindow{Slot: "seven_day", Minutes: 10080, UsedPercent: new(80.5), ResetsAt: time.Date(2026, 9, 24, 10, 59, 59, 540245000, time.UTC)}
	noFive, noSeven := model.LimitWindow{Slot: "five_hour", Minutes: 300}, model.LimitWindow{Slot: "seven_day", Minutes: 10080}
	cached := func(five, seven model.LimitWindow) harness.Usage {
		return harness.Usage{State: model.UsageCached, FetchedAt: fetched, Limits: []model.UsageLimit{{ID: "claude", ReportedAt: fetched, Windows: []model.LimitWindow{five, seven}}}}
	}
	// without is Claude's limit with both its windows and no number.
	without := func(state model.UsageCacheState) harness.Usage {
		return harness.Usage{State: state, Limits: []model.UsageLimit{{ID: "claude", Windows: []model.LimitWindow{noFive, noSeven}}}}
	}
	window := func(cfg map[string]any, name string) map[string]any {
		return in(cfg, "cachedUsageUtilization", "utilization", name)
	}
	tests := []struct {
		name string
		edit func(cfg map[string]any)
		want harness.Usage
	}{
		{"as Claude writes it", func(map[string]any) {}, cached(five, seven)},
		{"another account's", func(cfg map[string]any) {
			in(cfg, "cachedUsageUtilization")["accountUuid"] = "00000000-0000-4000-8000-000000000002"
		}, without(model.UsageOtherAccount)},
		{"for no account it names", func(cfg map[string]any) {
			delete(in(cfg, "cachedUsageUtilization"), "accountUuid")
		}, without(model.UsageOtherAccount)},
		{"none cached", func(cfg map[string]any) { delete(cfg, "cachedUsageUtilization") }, without(model.UsageNotCached)},
		{"a null cache", func(cfg map[string]any) { cfg["cachedUsageUtilization"] = nil }, without(model.UsageNotCached)},
		{"no account signed in", func(cfg map[string]any) { delete(cfg, "oauthAccount") }, without(model.UsageNoAccount)},
		{"an account without an id", func(cfg map[string]any) {
			delete(in(cfg, "oauthAccount"), "accountUuid")
		}, without(model.UsageNoAccount)},
		{"no fetch time", func(cfg map[string]any) {
			delete(in(cfg, "cachedUsageUtilization"), "fetchedAtMs")
		}, without(model.UsageNotCached)},
		{"a fetch time of another type", func(cfg map[string]any) {
			in(cfg, "cachedUsageUtilization")["fetchedAtMs"] = "yesterday"
		}, without(model.UsageNotCached)},
		{"no 5-hour window", func(cfg map[string]any) {
			in(cfg, "cachedUsageUtilization", "utilization")["five_hour"] = nil
		}, cached(noFive, seven)},
		{"a window without a number", func(cfg map[string]any) { window(cfg, "seven_day")["utilization"] = nil }, cached(five, noSeven)},
		{"a window without a reset", func(cfg map[string]any) { window(cfg, "seven_day")["resets_at"] = nil }, cached(five, noSeven)},
		{"a reset that isn't a time", func(cfg map[string]any) { window(cfg, "five_hour")["resets_at"] = "soon" }, cached(noFive, seven)},
		{"a negative number", func(cfg map[string]any) { window(cfg, "five_hour")["utilization"] = -1 }, cached(noFive, seven)},
		{"a number past any window's", func(cfg map[string]any) { window(cfg, "five_hour")["utilization"] = 1001 }, cached(noFive, seven)},
		{"a number of another type", func(cfg map[string]any) { window(cfg, "five_hour")["utilization"] = "8%" }, cached(noFive, seven)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ReadUsageCache(globalConfigWith(t, tt.edit))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got  %+v\nwant %+v", got, tt.want)
			}
			for _, id := range fakeIDs {
				if strings.Contains(fmt.Sprintf("%+v", got), id) {
					t.Errorf("%q passed on", id)
				}
			}
		})
	}
}

// A file attn can't read for usage is an error that names no path and
// nothing the file holds, beside Claude's limit without numbers.
func TestReadUsageCacheFails(t *testing.T) {
	dir := t.TempDir()
	b, err := os.ReadFile(cachedFixture)
	if err != nil {
		t.Fatal(err)
	}
	cut := filepath.Join(dir, "cut.json")
	if err := os.WriteFile(cut, b[:len(b)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	large := filepath.Join(dir, "large.json")
	if err := os.WriteFile(large, append(b, make([]byte, maxGlobalConfigBytes)...), 0o600); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, path string
		want       error
	}{
		{"missing", filepath.Join(dir, "missing.json"), fs.ErrNotExist},
		{"caught mid-write", cut, nil},
		{"too large", large, errGlobalConfigTooLarge},
		{"not a regular file", fifo, errNotRegular},
	}
	for _, tt := range tests {
		u, err := ReadUsageCache(tt.path)
		if err == nil || (tt.want != nil && !errors.Is(err, tt.want)) {
			t.Errorf("%s: %v, want %v", tt.name, err, tt.want)
			continue
		}
		if len(u.Limits) != 1 || len(u.Limits[0].Windows) != 2 || u.Limits[0].Windows[0].UsedPercent != nil || u.State != "" {
			t.Errorf("%s: %+v, want Claude's two windows without numbers", tt.name, u)
		}
		for _, leak := range append([]string{dir}, fakeIDs...) {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("%s: %q names %q", tt.name, err, leak)
			}
		}
	}
}

// envOf returns a getenv over vars.
func envOf(vars ...string) func(string) string {
	return func(name string) string {
		for _, kv := range vars {
			if k, v, _ := strings.Cut(kv, "="); k == name {
				return v
			}
		}
		return ""
	}
}

// Claude's global config is where Claude finds it: .claude.json in the
// home directory, or in CLAUDE_CONFIG_DIR when set, renamed for a custom
// OAuth endpoint, unless the config directory holds an older Claude's
// .config.json.
func TestGlobalConfig(t *testing.T) {
	userHome, configDir := t.TempDir(), t.TempDir()
	byDefault, withDir := envOf(), envOf("CLAUDE_CONFIG_DIR="+configDir)
	if got := GlobalConfig(byDefault, userHome); got != filepath.Join(userHome, ".claude.json") {
		t.Errorf("by default: %s", got)
	}
	if got := GlobalConfig(withDir, userHome); got != filepath.Join(configDir, ".claude.json") {
		t.Errorf("with CLAUDE_CONFIG_DIR: %s", got)
	}
	custom := envOf("CLAUDE_CONFIG_DIR="+configDir, "CLAUDE_CODE_CUSTOM_OAUTH_URL=https://claude.example.invalid")
	if got := GlobalConfig(custom, userHome); got != filepath.Join(configDir, ".claude-custom-oauth.json") {
		t.Errorf("with a custom OAuth endpoint: %s", got)
	}
	for _, dir := range []string{filepath.Join(userHome, ".claude"), configDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".config.json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := GlobalConfig(byDefault, userHome); got != filepath.Join(userHome, ".claude", ".config.json") {
		t.Errorf("an older Claude's, by default: %s", got)
	}
	if got := GlobalConfig(withDir, userHome); got != filepath.Join(configDir, ".config.json") {
		t.Errorf("an older Claude's, with CLAUDE_CONFIG_DIR: %s", got)
	}
}

// A refresh is /usage in print mode, by the poll's claude, in the attn
// home, with nothing of the user's alongside, marked as attn's own work,
// and bounded like every subprocess.
func TestRefreshUsage(t *testing.T) {
	h := newHarness(t, fetchedAgo(t, 0))
	if err := h.adapter.RefreshUsage(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(h.cmds) != 1 {
		t.Fatalf("%d runs", len(h.cmds))
	}
	c := h.cmds[0]
	wantArgs := []string{"-p", "/usage", "--safe-mode", "--strict-mcp-config", "--settings", `{"disableAllHooks":true}`, "--no-session-persistence"}
	if c.Path != fakeClaude || !slices.Equal(c.Args, wantArgs) || c.Dir != "/tmp/attn-home" {
		t.Errorf("ran %s %q in %s", c.Path, c.Args, c.Dir)
	}
	if want := []string{"PATH=/usr/bin", "CLAUDE_CONFIG_DIR=" + h.configDir, "ATTN_INTERNAL=1"}; !slices.Equal(c.Env, want) {
		t.Errorf("env = %q, want %q", c.Env, want)
	}
	if c.Stdin != nil || c.Timeout != refreshTimeout || c.MaxStdout != maxRefreshStdout || c.MaxStderr != maxRefreshStderr {
		t.Errorf("stdin %q, timeout %s, caps %d and %d", c.Stdin, c.Timeout, c.MaxStdout, c.MaxStderr)
	}
}

// fetchedAgo configures a global config whose usage Claude fetched d before
// testNow, the adapter's clock.
func fetchedAgo(t *testing.T, d time.Duration) func(*Config) {
	t.Helper()
	path := globalConfigWith(t, func(cfg map[string]any) {
		in(cfg, "cachedUsageUtilization")["fetchedAtMs"] = testNow.Add(-d).UnixMilli()
	})
	return func(c *Config) { c.UsageFile = path }
}

// A refresh worked only if Claude's cache is of a fetch since it began, or
// of the minute before, within which Claude answers from its cache.
func TestRefreshUsageLeavingTheCache(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.json")
	signedOut := globalConfigWith(t, func(cfg map[string]any) { delete(cfg, "oauthAccount") })
	for _, tt := range []struct {
		name    string
		cfg     func(*Config)
		renewed bool
	}{
		{"fetched within the minute", fetchedAgo(t, time.Minute), true},
		{"fetched before it", fetchedAgo(t, time.Minute+time.Millisecond), false},
		{"signed out", func(c *Config) { c.UsageFile = signedOut }, false},
		{"no global config", func(c *Config) { c.UsageFile = missing }, false},
	} {
		err := newHarness(t, tt.cfg).adapter.RefreshUsage(t.Context())
		if tt.renewed && err != nil || !tt.renewed && (err == nil || err.Error() != "claude -p /usage left the usage cache as it was") {
			t.Errorf("%s: %v", tt.name, err)
		}
	}
}

func TestRefreshUsageFails(t *testing.T) {
	tests := []struct {
		name   string
		cfg    func(*Config)
		runErr error
		want   error
	}{
		{"claude runs too long", nil, procutil.ErrTimeout, procutil.ErrTimeout},
		{"no claude", func(c *Config) { c.LookPath = func(string) (string, error) { return "", os.ErrNotExist } }, nil, ErrClaudeNotFound},
		{"a helper left behind", fetchedAgo(t, 0), fmt.Errorf("%w for 1s", procutil.ErrOutputLeftOpen), nil},
	}
	for _, tt := range tests {
		h := newHarness(t, tt.cfg)
		h.runErr = tt.runErr
		err := h.adapter.RefreshUsage(t.Context())
		if (tt.want == nil) != (err == nil) || (tt.want != nil && !errors.Is(err, tt.want)) {
			t.Errorf("%s: %v, want %v", tt.name, err, tt.want)
		}
	}
	// Claude's stderr may quote the user's settings or account, so the failure
	// is described by its exit status alone.
	h := newHarness(t, nil)
	h.runErr = &procutil.ExitError{Code: 1, Stderr: "Invalid API key for test@example.com"}
	if err := h.adapter.RefreshUsage(t.Context()); err == nil || err.Error() != "claude -p /usage exited with status 1" {
		t.Errorf("claude exits non-zero: %v", err)
	}
	h = newHarness(t, func(c *Config) { c.ClaudeBin = "claude" })
	if err := h.adapter.RefreshUsage(t.Context()); err == nil || len(h.cmds) != 0 {
		t.Errorf("a relative ATTN_CLAUDE_BIN ran: %v", err)
	}
}

func BenchmarkReadUsageCacheLarge(b *testing.B) {
	raw, err := os.ReadFile(cachedFixture)
	if err != nil {
		b.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		b.Fatal(err)
	}
	projects := make(map[string]any, 400)
	entry := map[string]any{
		"allowedTools":    []string{"Read", "Edit", "Bash", "Grep", "Glob"},
		"history":         strings.Repeat("recent prompt history item ", 200),
		"hasTrustDialog":  true,
		"lastCost":        1.23,
		"lastTotalInput":  123456,
		"lastTotalOutput": 12345,
		"mcpContextUris":  []string{"file:///a", "file:///b"},
		"exampleFiles":    []string{"main.go", "server.go", "client.go"},
	}
	for i := range 400 {
		projects[fmt.Sprintf("/Users/test/projects/repo-%03d", i)] = entry
	}
	cfg["projects"] = projects
	data, err := json.Marshal(cfg)
	if err != nil {
		b.Fatal(err)
	}
	path := filepath.Join(b.TempDir(), ".claude.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for range b.N {
		u, err := ReadUsageCache(path)
		if err != nil || u.State != model.UsageCached {
			b.Fatalf("ReadUsageCache: %+v, %v", u, err)
		}
	}
}
