package chief

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
)

// testBuild is the attn that starts a test's desk.
var testBuild = model.Build{Version: "v0.9.0-3-gabc1234", Commit: "abc1234", Executable: model.Executable{Path: "/opt/attn/bin/attn", Device: 16777230, Inode: 4242}}

// testTools is what a test's desk takes from the chief's attn mcp tools.
var testTools = Tools{Instructions: "attn's tools read attn", Ask: []string{"memory_forget"}}

// startedDesk returns a desk on h in a test home, started by testBuild at
// at.
func startedDesk(t *testing.T, h harness.Harness, at time.Time) (*Desk, home.Home) {
	t.Helper()
	hm := home.Home{Path: t.TempDir()}
	return New(Options{
		Home: hm, Attn: "/opt/attn/bin/attn",
		Harness: func(id string) (harness.Harness, bool) { return h, id == "claude" },
		Setting: func() model.ChiefSetting { return model.ChiefSetting{} },
		Build:   testBuild,
		Tools:   testTools,
		Now:     func() time.Time { return at },
	}), hm
}

// Each start records, in a private started.json beside the files it
// wrote, the build, the run, when, the recipe's fingerprint, which matches
// the recipe attn would start now, the relay version its attn mcp speaks,
// and the tools its settings ask about, which its harness was given; the
// daemon caches it, and a later daemon reads it back.
func TestStartedNotesEachStart(t *testing.T) {
	at := time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)
	fake := &fakeHarness{}
	d, hm := startedDesk(t, fake, at)
	if _, err := d.Prepare(nil, "r-0000000000a1", ""); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(d.Config(), "started.json")
	if m := modeOf(t, path); m != 0o600 {
		t.Errorf("started.json: mode %v, want 0600", m)
	}
	var onDisk Started
	if err := json.Unmarshal([]byte(readFile(t, path)), &onDisk); err != nil {
		t.Fatal(err)
	}
	now, err := d.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	want := Started{Build: testBuild, Run: "r-0000000000a1", At: at, Fingerprint: now, Relay: model.Relay, Ask: []string{"memory_forget"}}
	if !reflect.DeepEqual(onDisk, want) {
		t.Errorf("started.json says %+v\nwant %+v", onDisk, want)
	}
	if kept, err := d.LastStarted(); err != nil || !reflect.DeepEqual(kept, want) {
		t.Errorf("the start kept: %+v, %v", kept, err)
	}
	next := New(Options{Home: hm, Harness: d.opts.Harness, Setting: d.opts.Setting})
	if read, err := next.LastStarted(); err != nil || !reflect.DeepEqual(read, want) {
		t.Errorf("a daemon after it reads %+v, %v; want %+v", read, err, want)
	}
	if !slices.Equal(fake.asked.Ask, testTools.Ask) {
		t.Errorf("the harness was asked to ask about %q, want %q", fake.asked.Ask, testTools.Ask)
	}

	// The next start rewrites it whole.
	if _, err := d.Prepare(nil, "r-0000000000a2", ""); err != nil {
		t.Fatal(err)
	}
	if kept, err := d.LastStarted(); err != nil || kept.Run != "r-0000000000a2" {
		t.Errorf("after the next start: %+v, %v", kept, err)
	}
}

// A start an attn before the relay recorded, with neither relay nor ask,
// reads as relay 0, asking about nothing: its attn mcp serves its own
// tools.
func TestStartedBeforeTheRelay(t *testing.T) {
	d, _ := startedDesk(t, &fakeHarness{}, time.Now())
	if err := os.MkdirAll(d.Config(), 0o700); err != nil {
		t.Fatal(err)
	}
	old := `{"build":{"version":"v1","executable":{}},"run":"r-0000000000a1","started_at":"2026-10-21T09:00:00Z","prompt":"p","recipe":"r"}`
	if err := os.WriteFile(filepath.Join(d.Config(), "started.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err := d.LastStarted(); err != nil || s.Run != "r-0000000000a1" || s.Relay != 0 || s.Ask != nil {
		t.Errorf("a start before the relay: %+v, %v; want it read, relay 0, asking nothing", s, err)
	}
}

// A missing, unreadable or malformed started.json is no recorded start
// (ErrNoStart), read once and cached until the next start writes it.
func TestStartedOfAnotherShape(t *testing.T) {
	good := `{"build":{"version":"v1","executable":{}},"run":"r-0000000000a1","started_at":"2026-10-21T09:00:00Z","prompt":"p","recipe":"r"}`
	for name, content := range map[string]string{
		"missing":           "",
		"not json":          "{",
		"another's fields":  `{"build":{"version":"v1","executable":{}},"run":"r-1","started_at":"2026-10-21T09:00:00Z","prompt":"p","recipe":"r","more":1}`,
		"no run":            `{"build":{"version":"v1","executable":{}},"started_at":"2026-10-21T09:00:00Z","prompt":"p","recipe":"r"}`,
		"no build":          `{"build":{"executable":{}},"run":"r-1","started_at":"2026-10-21T09:00:00Z","prompt":"p","recipe":"r"}`,
		"no recipe":         `{"build":{"version":"v1","executable":{}},"run":"r-1","started_at":"2026-10-21T09:00:00Z","prompt":"p"}`,
		"no time":           `{"build":{"version":"v1","executable":{}},"run":"r-1","prompt":"p","recipe":"r"}`,
		"a folder in place": "dir",
	} {
		d, _ := startedDesk(t, &fakeHarness{}, time.Now())
		if err := os.MkdirAll(d.Config(), 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(d.Config(), "started.json")
		switch content {
		case "":
		case "dir":
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		default:
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := d.LastStarted(); !errors.Is(err, ErrNoStart) {
			t.Errorf("%s: %v, want ErrNoStart", name, err)
		}
		if content == "dir" {
			continue
		}
		// Read once: even fixed since, it is no start until a start writes it.
		if err := os.WriteFile(path, []byte(good), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := d.LastStarted(); !errors.Is(err, ErrNoStart) {
			t.Errorf("%s, read again: %v, want ErrNoStart kept", name, err)
		}
	}
}

// The current fingerprint is computed in memory, writing nothing, and
// recomputed only when its inputs change: prompt.local.md (by size or
// modification time) changes its prompt, and so its recipe; the harness's
// arguments change only its recipe.
func TestFingerprint(t *testing.T) {
	h := &fakeHarness{}
	d, _ := startedDesk(t, h, time.Now())
	if _, err := d.Prepare(nil, "r-0000000000a1", ""); err != nil {
		t.Fatal(err)
	}
	started, err := d.LastStarted()
	if err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadDir(d.Config())
	if err != nil {
		t.Fatal(err)
	}
	asks := h.asks
	now, err := d.Fingerprint()
	if err != nil || now != started.Fingerprint {
		t.Fatalf("nothing changed: %+v, %v; want the start's %+v", now, err, started.Fingerprint)
	}
	if _, err := d.Fingerprint(); err != nil || h.asks != asks+1 {
		t.Errorf("asked again with nothing changed: %d asks of the harness, want %d", h.asks, asks+1)
	}

	local := filepath.Join(d.Home(), "prompt.local.md")
	if err := os.WriteFile(local, []byte("Call me Alex.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	yours, err := d.Fingerprint()
	if err != nil || yours.Prompt == started.Prompt || yours.Recipe == started.Recipe {
		t.Errorf("prompt.local.md changed: %+v, %v; want its prompt and recipe both changed", yours, err)
	}
	if err := os.WriteFile(local, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if back, err := d.Fingerprint(); err != nil || back != started.Fingerprint {
		t.Errorf("prompt.local.md emptied again: %+v, %v; want the start's", back, err)
	}

	// The instructions of the chief's attn mcp tools, which its client reads
	// once, as it starts, are the recipe's.
	told := New(Options{Home: d.opts.Home, Attn: d.opts.Attn, Harness: d.opts.Harness, Setting: d.opts.Setting, Tools: Tools{Instructions: "other words"}})
	if other, err := told.Fingerprint(); err != nil || other.Prompt != started.Prompt || other.Recipe == started.Recipe {
		t.Errorf("other instructions: %+v, %v; want its recipe alone changed", other, err)
	}

	h.extra = []string{"--more"}
	// The recipe is requested again once its inputs change; here
	// prompt.local.md's time moves, as a save would move it.
	if err := os.Chtimes(local, time.Now(), time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	args, err := d.Fingerprint()
	if err != nil || args.Prompt != started.Prompt || args.Recipe == started.Recipe {
		t.Errorf("the arguments changed: %+v, %v; want its recipe alone changed", args, err)
	}

	after, err := os.ReadDir(d.Config())
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(config) {
		t.Errorf("the config folder holds %d entries after the fingerprints, %d before: nothing is written", len(after), len(config))
	}
	if again, err := d.LastStarted(); err != nil || !reflect.DeepEqual(again, started) {
		t.Errorf("started.json after the fingerprints: %+v, %v; want it as the start wrote it", again, err)
	}
}

// A desk attn won't start has no fingerprint, only the harness's refusal.
func TestFingerprintRefused(t *testing.T) {
	d, _ := startedDesk(t, &fakeHarness{refuse: &harness.NoDesk{Reason: "too old"}}, time.Now())
	if _, err := d.Fingerprint(); !errors.As(err, new(*Refusal)) {
		t.Errorf("a harness that refuses: %v, want a *Refusal", err)
	}
}

// A restored start is the desk's last start again, in started.json for a
// later daemon to read; if none was recorded before, there is none again
// and started.json is gone.
func TestRestore(t *testing.T) {
	d, hm := startedDesk(t, &fakeHarness{}, time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC))
	none := d.StartRecord()
	if _, err := d.Prepare(nil, "r-0000000000a1", ""); err != nil {
		t.Fatal(err)
	}
	first, err := d.LastStarted()
	if err != nil {
		t.Fatal(err)
	}
	before := d.StartRecord()
	if _, err := d.Prepare(nil, "r-0000000000a2", ""); err != nil {
		t.Fatal(err)
	}
	if err := d.Restore(before); err != nil {
		t.Fatal(err)
	}
	if kept, err := d.LastStarted(); err != nil || !reflect.DeepEqual(kept, first) {
		t.Errorf("put back: %+v, %v; want %+v", kept, err, first)
	}
	next := New(Options{Home: hm, Harness: d.opts.Harness, Setting: d.opts.Setting})
	if read, err := next.LastStarted(); err != nil || !reflect.DeepEqual(read, first) {
		t.Errorf("a daemon after it reads %+v, %v; want %+v", read, err, first)
	}

	if err := d.Restore(none); err != nil {
		t.Fatal(err)
	}
	if _, err := d.LastStarted(); !errors.Is(err, ErrNoStart) {
		t.Errorf("none put back: %v, want ErrNoStart", err)
	}
	if _, err := os.Stat(filepath.Join(d.Config(), "started.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("started.json once none was put back: %v, want it gone", err)
	}
	if err := d.Restore(none); err != nil {
		t.Errorf("none put back again: %v", err)
	}
}
