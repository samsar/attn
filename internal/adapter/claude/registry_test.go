package claude

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// keyFile is the credential file Claude keeps beside pid 1001's record.
// Nothing may open it.
const keyFile = "1001.0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef.key"

// sessionsDir copies testdata/sessions into configDir and adds a mode-0000
// key file holding a record that would give a hint for any status, so
// reading it instead of <pid>.json would show.
func sessionsDir(t *testing.T, configDir string) string {
	t.Helper()
	dir := filepath.Join(configDir, "sessions")
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "sessions"))); err != nil {
		t.Fatal(err)
	}
	decoy := `{"pid":1001,"procStart":"Thu Oct  1 20:56:48 2026","status":"busy","statusUpdatedAt":1}`
	if err := os.WriteFile(filepath.Join(dir, keyFile), []byte(decoy), 0o000); err != nil {
		t.Fatal(err)
	}
	return dir
}

// kernelStart1001 is pid 1001's start as the kernel reports it, a fraction
// of a second after the second its registry procStart records.
var kernelStart1001 = time.Date(2026, 10, 1, 20, 56, 48, 420_000_000, time.UTC)

func TestRegistryRead(t *testing.T) {
	r := registry{dir: sessionsDir(t, t.TempDir())}

	rec, err := r.Read(1001)
	if err != nil {
		t.Fatal(err)
	}
	want := registryRecord{
		PID:             1001,
		SessionID:       "00000000-0000-4000-8000-000000001001",
		ProcStart:       "Thu Oct  1 20:56:48 2026",
		Status:          "waiting",
		StatusUpdatedAt: 1790805437515,
		Entrypoint:      "cli",
		Kind:            "interactive",
		Version:         "2.1.288",
	}
	if rec != want {
		t.Errorf("Read(1001) = %+v, want %+v", rec, want)
	}

	if _, err := r.Read(1003); err == nil {
		t.Error("a record cut short decoded")
	}
	// Only <pid>.json is ever opened: pid 4242 has no record, and the key file
	// beside 1001's isn't one.
	if _, err := r.Read(4242); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Read(4242) = %v, want fs.ErrNotExist", err)
	}
}

// A mistyped field is left zero; the rest of the record, SDK entrypoint
// included, still counts.
func TestRegistryReadToleratesAMistypedField(t *testing.T) {
	dir := t.TempDir()
	rec := `{"pid":9,"status":"busy","statusUpdatedAt":"yesterday","entrypoint":"sdk-cli","kind":"interactive"}`
	if err := os.WriteFile(filepath.Join(dir, "9.json"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := (registry{dir: dir}).Read(9)
	want := registryRecord{PID: 9, Status: "busy", Entrypoint: "sdk-cli", Kind: "interactive"}
	if err != nil || got != want {
		t.Errorf("Read = %+v, %v; want %+v", got, err, want)
	}
}

func TestRegistryReadOversized(t *testing.T) {
	dir := t.TempDir()
	big := `{"pid":7,"status":"idle","pad":"` + strings.Repeat("x", 64<<10) + `"}`
	if err := os.WriteFile(filepath.Join(dir, "7.json"), []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (registry{dir: dir}).Read(7); !errors.Is(err, errRegistryTooLarge) {
		t.Errorf("err = %v, want errRegistryTooLarge", err)
	}
}

func TestRegistryReadRefusesNonRegular(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "8.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := (registry{dir: dir}).Read(8); !errors.Is(err, errNotRegular) {
		t.Errorf("err = %v for a directory named 8.json, want errNotRegular", err)
	}
}

func TestSinceHint(t *testing.T) {
	updated := time.Date(2026, 10, 2, 10, 0, 0, 0, time.UTC)
	now := updated.Add(2 * time.Hour)
	base := registryRecord{
		PID:             1001,
		ProcStart:       "Thu Oct  1 20:56:48 2026",
		Status:          "waiting",
		StatusUpdatedAt: updated.UnixMilli(),
	}
	tests := []struct {
		name   string
		edit   func(*registryRecord)
		polled string
		want   time.Time
	}{
		{"every condition holds", nil, "waiting", updated},
		{"another pid's record", func(r *registryRecord) { r.PID = 1002 }, "waiting", time.Time{}},
		{"a stale record from a reused pid", func(r *registryRecord) { r.ProcStart = "Wed Sep 30 20:56:48 2026" }, "waiting", time.Time{}},
		{"procStart just inside the slack", func(r *registryRecord) { r.ProcStart = "Thu Oct  1 20:56:50 2026" }, "waiting", updated},
		{"procStart past the slack", func(r *registryRecord) { r.ProcStart = "Thu Oct  1 20:56:51 2026" }, "waiting", time.Time{}},
		{"an unparsable procStart", func(r *registryRecord) { r.ProcStart = "2026-10-01T20:56:48Z" }, "waiting", time.Time{}},
		{"a different status", nil, "idle", time.Time{}},
		{"shell normalizes to busy", func(r *registryRecord) { r.Status = "shell" }, "busy", updated},
		{"no polled status", nil, "", time.Time{}},
		{"no timestamp", func(r *registryRecord) { r.StatusUpdatedAt = 0 }, "waiting", time.Time{}},
		{"a timestamp in the future", func(r *registryRecord) { r.StatusUpdatedAt = now.Add(time.Second).UnixMilli() }, "waiting", time.Time{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := base
			if tt.edit != nil {
				tt.edit(&rec)
			}
			if got := sinceHint(rec, 1001, kernelStart1001, tt.polled, now); !got.Equal(tt.want) {
				t.Errorf("sinceHint = %s, want %s", got, tt.want)
			}
		})
	}
}

// The adapter backfills a run's ChangedAt from its registry record, skips
// SDK sessions, and rereads the registry only when the run's activity
// changes.
func TestObserveUsesRegistry(t *testing.T) {
	h := newHarness(t, nil)
	h.now = time.UnixMilli(1790805437515).Add(2 * time.Hour)
	h.starts[1001] = kernelStart1001
	dir := sessionsDir(t, h.configDir)
	h.fixture("waiting-for.json")

	key1001 := "pid:1001:" + strconv.FormatInt(kernelStart1001.UnixMicro(), 10)

	obs := h.observe()
	if obs.Ignored != 1 {
		t.Errorf("ignored %d, want 1: pid 1002 is an SDK session", obs.Ignored)
	}
	r1001 := findRun(t, obs, key1001)
	if want := time.UnixMilli(1790805437515); !r1001.ChangedAt.Equal(want) {
		t.Errorf("ChangedAt = %s, want the registry's %s", r1001.ChangedAt, want)
	}
	if r := findRun(t, obs, pidKey(1004)); !r.ChangedAt.IsZero() {
		t.Errorf("pid 1004 has no record but ChangedAt %s", r.ChangedAt)
	}

	// A rewritten record isn't reread while the activity stays the same.
	writeRecord(t, dir, 1001, "waiting", 1790805500000)
	if got := findRun(t, h.observe(), key1001).ChangedAt; !got.Equal(time.UnixMilli(1790805437515)) {
		t.Errorf("ChangedAt = %s after a rewrite with the same activity; the registry was read again", got)
	}

	// The session goes idle: the record is reread.
	writeRecord(t, dir, 1001, "idle", 1790805600000)
	h.output = []byte(`[{"pid":1001,"cwd":"/Users/test/projects/alpha","kind":"interactive","sessionId":"00000000-0000-4000-8000-000000001001","status":"idle"}]`)
	r := findRun(t, h.observe(), key1001)
	if r.Because != model.BecauseTurnDone || !r.ChangedAt.Equal(time.UnixMilli(1790805600000)) {
		t.Errorf("after going idle: %s, ChangedAt %s; want turn_done at the new timestamp", r.Because, r.ChangedAt)
	}
}

// A hook's recheck makes the next observation reread that record alone,
// though the poll shows the same activity.
func TestRecheckReadsTheRegistryAgain(t *testing.T) {
	h := newHarness(t, nil)
	h.now = time.UnixMilli(1790805437515).Add(2 * time.Hour)
	h.starts[1001] = kernelStart1001
	dir := sessionsDir(t, h.configDir)
	h.fixture("waiting-for.json")
	key1001 := "pid:1001:" + strconv.FormatInt(kernelStart1001.UnixMicro(), 10)
	h.observe()

	writeRecord(t, dir, 1001, "waiting", 1790805500000)
	h.adapter.Recheck(key1001)
	if got := findRun(t, h.observe(), key1001).ChangedAt; !got.Equal(time.UnixMilli(1790805500000)) {
		t.Errorf("ChangedAt = %s after a recheck, want the rewritten record's", got)
	}
	writeRecord(t, dir, 1001, "waiting", 1790805600000)
	if got := findRun(t, h.observe(), key1001).ChangedAt; !got.Equal(time.UnixMilli(1790805500000)) {
		t.Errorf("ChangedAt = %s: the recheck lasted past one observation", got)
	}
}

// A shell record (idle but for a background shell command) marks the run's
// work as background and is read at every observation, since a new turn
// begun while the command runs looks busy in the poll just as the shell
// did.
func TestObserveTakesAShellForBackgroundWork(t *testing.T) {
	h := newHarness(t, nil)
	h.now = time.UnixMilli(1790805437515).Add(2 * time.Hour)
	h.starts[1001] = kernelStart1001
	dir := sessionsDir(t, h.configDir)
	key1001 := "pid:1001:" + strconv.FormatInt(kernelStart1001.UnixMicro(), 10)
	h.output = []byte(`[{"pid":1001,"cwd":"/Users/test/projects/alpha","kind":"interactive","sessionId":"00000000-0000-4000-8000-000000001001","status":"busy"}]`)
	writeRecord(t, dir, 1001, "shell", 1790805500000)
	r := findRun(t, h.observe(), key1001)
	if r.Activity != model.ActivityRunning || !r.Background || r.Detail != "busy" || !r.ChangedAt.Equal(time.UnixMilli(1790805500000)) {
		t.Errorf("with a shell left running: %+v", r)
	}
	writeRecord(t, dir, 1001, "busy", 1790805600000)
	r = findRun(t, h.observe(), key1001)
	if r.Background || !r.ChangedAt.Equal(time.UnixMilli(1790805600000)) {
		t.Errorf("once a turn of its own began: %+v", r)
	}
	writeRecord(t, dir, 1001, "shell", 1790805700000)
	if r := findRun(t, h.observe(), key1001); r.Background {
		t.Errorf("a busy record was read again with the activity unchanged: %+v", r)
	}
}

func findRun(t *testing.T, obs harness.Observation, key string) (r node.Run) {
	t.Helper()
	for _, r := range obs.Runs {
		if r.Key == key {
			return r
		}
	}
	t.Fatalf("no run %s in %v", key, mappedRuns(obs.Runs))
	return r
}

func writeRecord(t *testing.T, dir string, pid int, status string, updatedAt int64) {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"pid": pid, "procStart": "Thu Oct  1 20:56:48 2026", "status": status,
		"statusUpdatedAt": updatedAt, "entrypoint": "cli", "kind": "interactive",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(pid)+".json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}
