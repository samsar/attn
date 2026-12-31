package home

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func TestResolve(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("ATTN_HOME", "relative/home")
	h, err := Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "relative/home"); h.Path != want {
		t.Errorf("Path = %q, want %q", h.Path, want)
	}

	t.Setenv("ATTN_HOME", "")
	t.Setenv("HOME", "/Users/test")
	if h, err := Resolve(); err != nil || h.Path != "/Users/test/.attn" {
		t.Errorf("default home = %q, %v", h.Path, err)
	}
}

func TestPaths(t *testing.T) {
	h := Home{Path: "/h"}
	for got, want := range map[string]string{
		h.Socket():        "/h/attn.sock",
		h.PIDFile():       "/h/daemon.pid",
		h.StartLockFile(): "/h/daemon.start.lock",
		h.LogsDir():       "/h/logs",
		h.DaemonLog():     "/h/logs/daemon.log",
		h.Chief():         "/h/chief",
		h.Agy():           "/h/agy",
		h.OpenCode():      "/h/opencode",
		h.ChiefConfig():   "/h/chief-config",
		h.ChiefTasks():    "/h/chief-tasks",
	} {
		if got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

func TestEnsureCreates(t *testing.T) {
	h := Home{Path: filepath.Join(t.TempDir(), "new", "home")}
	if err := h.Ensure(discard()); err != nil {
		t.Fatal(err)
	}
	if m := mode(t, h.Path); m != 0o700 {
		t.Errorf("home mode %v, want 0700", m)
	}
	if m := mode(t, h.LogsDir()); m != 0o700 {
		t.Errorf("logs mode %v, want 0700", m)
	}
	b, err := os.ReadFile(filepath.Join(h.Path, ".attn-home"))
	if err != nil || strings.TrimSpace(string(b)) != `{"format":1,"asks":true}` {
		t.Errorf("marker = %q, %v", b, err)
	}
	if !h.Asks() {
		t.Error("a home attn makes now doesn't ask first")
	}
	if err := os.WriteFile(filepath.Join(h.Path, ".attn-home"), []byte(`{"format":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if h.Asks() {
		t.Error("a home an older attn made asks first")
	}
	if err := h.Ensure(discard()); err != nil {
		t.Errorf("second Ensure: %v", err)
	}
}

func TestEnsureMarksAnEmptyDir(t *testing.T) {
	h := Home{Path: t.TempDir()}
	if err := h.Ensure(discard()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(h.Path, ".attn-home")); err != nil {
		t.Errorf("no marker: %v", err)
	}
}

// A claim cut short by a crash leaves a temporary marker, which mustn't
// make the home look foreign.
func TestEnsureIgnoresALeftoverTemporaryMarker(t *testing.T) {
	h := Home{Path: t.TempDir()}
	if err := os.WriteFile(filepath.Join(h.Path, ".attn-home.tmp-123456"), []byte(`{"form`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.Ensure(discard()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(h.Path, ".attn-home")); err != nil {
		t.Errorf("no marker: %v", err)
	}
}

func TestEnsureRefusesAForeignDir(t *testing.T) {
	h := Home{Path: t.TempDir()}
	if err := os.WriteFile(filepath.Join(h.Path, "notes.txt"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := h.Ensure(discard())
	if !errors.Is(err, ErrForeignHome) || !strings.Contains(err.Error(), h.Path) || !strings.Contains(err.Error(), "ATTN_HOME") {
		t.Errorf("err = %v, want ErrForeignHome naming the path and ATTN_HOME", err)
	}
	if _, err := os.Stat(filepath.Join(h.Path, ".attn-home")); err == nil {
		t.Error("a foreign directory was marked")
	}

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (Home{Path: file}).Ensure(discard()); !errors.Is(err, ErrForeignHome) {
		t.Errorf("a file as home: %v", err)
	}
}

// Clients racing to start the first daemon Ensure the same cold home at
// once. Each must find a whole marker, its own or a racer's, and none may
// reject a home a racer is halfway through claiming.
func TestEnsureConcurrent(t *testing.T) {
	const racers = 16
	root := t.TempDir()
	for round := range 32 {
		h := Home{Path: filepath.Join(root, strconv.Itoa(round))}
		if round%2 == 1 { // an empty directory made for attn
			if err := os.Mkdir(h.Path, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		errs := make(chan error, racers)
		var wg sync.WaitGroup
		for range racers {
			wg.Go(func() { errs <- h.Ensure(discard()) })
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
		}
	}
}

func TestEnsureRefusesAnotherFormat(t *testing.T) {
	h := Home{Path: t.TempDir()}
	if err := os.WriteFile(filepath.Join(h.Path, ".attn-home"), []byte(`{"format":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.Ensure(discard()); err == nil || !strings.Contains(err.Error(), "format 2") {
		t.Errorf("err = %v, want a refusal naming format 2", err)
	}
}

// Check changes nothing: an empty directory stays unmarked and a missing
// one isn't made.
func TestCheck(t *testing.T) {
	home := Home{Path: t.TempDir()}
	if err := home.Ensure(discard()); err != nil {
		t.Fatal(err)
	}
	if err := home.Check(); err != nil {
		t.Errorf("a home: %v", err)
	}
	empty := Home{Path: t.TempDir()}
	if err := empty.Check(); !errors.Is(err, ErrForeignHome) {
		t.Errorf("an empty directory: %v, want ErrForeignHome", err)
	}
	if _, err := os.Stat(filepath.Join(empty.Path, ".attn-home")); err == nil {
		t.Error("check marked an empty directory")
	}
	missing := Home{Path: filepath.Join(t.TempDir(), "missing")}
	if err := missing.Check(); !errors.Is(err, ErrForeignHome) {
		t.Errorf("a missing directory: %v, want ErrForeignHome", err)
	}
	if _, err := os.Stat(missing.Path); err == nil {
		t.Error("check made a missing directory")
	}
	other := Home{Path: t.TempDir()}
	if err := os.WriteFile(filepath.Join(other.Path, ".attn-home"), []byte(`{"format":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := other.Check(); err == nil || !strings.Contains(err.Error(), "format 2") {
		t.Errorf("another format: %v, want a refusal naming format 2", err)
	}
}

func TestEnsureTightensMode(t *testing.T) {
	h := Home{Path: t.TempDir()}
	if err := h.Ensure(discard()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(h.Path, 0o755); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	if err := h.Ensure(slog.New(slog.NewJSONHandler(&logs, nil))); err != nil {
		t.Fatal(err)
	}
	if m := mode(t, h.Path); m != 0o700 {
		t.Errorf("mode %v after Ensure, want 0700", m)
	}
	if !strings.Contains(logs.String(), `"level":"WARN"`) {
		t.Errorf("no WARN: %s", logs.String())
	}
}

// The socket path limit is the system's: 103 bytes on macOS, 107 on Linux.
func TestValidateSocketPath(t *testing.T) {
	limit := map[string]int{"darwin": 103, "linux": 107}[runtime.GOOS]
	if limit == 0 {
		t.Skipf("no socket path limit known for %s", runtime.GOOS)
	}
	if err := ValidateSocketPath("/" + strings.Repeat("s", limit-1)); err != nil {
		t.Errorf("%d bytes: %v", limit, err)
	}
	long := "/" + strings.Repeat("s", limit)
	err := ValidateSocketPath(long)
	if !errors.Is(err, ErrSocketPathTooLong) || !strings.Contains(err.Error(), long) || !strings.Contains(err.Error(), strconv.Itoa(limit)) {
		t.Errorf("%d bytes: %v", limit+1, err)
	}
}
