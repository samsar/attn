package hook

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
)

var t0 = time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)

func event(id string, at time.Time) model.HookEvent {
	return model.HookEvent{V: model.HookEventVersion, ID: id, At: at, Event: "Stop", SessionID: "s1"}
}

func testSpool(t *testing.T) Spool {
	t.Helper()
	return Spool{Path: filepath.Join(t.TempDir(), "spool", "hooks.jsonl")}
}

func TestAppendThenDrain(t *testing.T) {
	s := testSpool(t)
	for i, at := range []time.Time{t0.Add(2 * time.Second), t0, t0.Add(time.Second)} {
		if err := s.Append(event("e"+strconv.Itoa(i), at)); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Stat(s.Path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("spool %v, %v", info, err)
	}
	if dir, _ := os.Stat(filepath.Dir(s.Path)); dir.Mode().Perm() != 0o700 {
		t.Errorf("spool dir mode %v", dir.Mode().Perm())
	}
	events, bad, err := s.Drain()
	if err != nil || bad != 0 || len(events) != 3 {
		t.Fatalf("Drain = %+v, %d, %v", events, bad, err)
	}
	if events[0].ID != "e1" || events[1].ID != "e2" || events[2].ID != "e0" {
		t.Errorf("not oldest first: %+v", events)
	}
	if again, _, err := s.Drain(); err != nil || len(again) != 0 {
		t.Errorf("drained twice: %+v, %v", again, err)
	}
	if _, err := os.Stat(s.Path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the spool is still there: %v", err)
	}
}

// What a permission request wants never reaches the disk; the rest of the
// request does.
func TestSpoolKeepsNoWants(t *testing.T) {
	s := testSpool(t)
	e := event("e1", t0)
	e.Event, e.Tool, e.Wants = "PermissionRequest", "Bash", "curl -H 'Authorization: Bearer abc123'"
	if err := s.Append(e); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(s.Path); err != nil || strings.Contains(string(b), "abc123") {
		t.Fatalf("the spool holds %s, %v", b, err)
	}
	events, _, err := s.Drain()
	if err != nil || len(events) != 1 || events[0].Tool != "Bash" || events[0].Wants != "" {
		t.Errorf("Drain = %+v, %v", events, err)
	}
}

// A spool left aside by an unfinished drain is read too, and lines that
// aren't events are counted and skipped.
func TestDrainReadsWhatWasLeft(t *testing.T) {
	s := testSpool(t)
	if err := s.Append(event("new", t0.Add(time.Second))); err != nil {
		t.Fatal(err)
	}
	left := `{"v":1,"id":"old","at":"2026-10-03T12:00:00Z","event":"Stop"}` + "\n" +
		"not json\n" + `{"v":9,"event":"Stop"}` + "\n" + `{"v":1}` + "\n\n"
	if err := os.WriteFile(s.Path+drainingSuffix, []byte(left), 0o600); err != nil {
		t.Fatal(err)
	}
	events, bad, err := s.Drain()
	if err != nil || bad != 3 || len(events) != 2 || events[0].ID != "old" || events[1].ID != "new" {
		t.Errorf("Drain = %+v, %d, %v", events, bad, err)
	}
}

// A full spool takes nothing more: hooks lose events rather than fill the
// disk.
func TestAppendStopsAtTheCap(t *testing.T) {
	s := testSpool(t)
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.Path, []byte(strings.Repeat("x", maxSpoolBytes-10)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(event("e1", t0)); !errors.Is(err, ErrSpoolFull) {
		t.Errorf("Append = %v, want ErrSpoolFull", err)
	}
}

// Hooks append at once from many sessions; every line comes out whole.
func TestConcurrentAppends(t *testing.T) {
	s := testSpool(t)
	const n = 200
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			e := event("e"+strconv.Itoa(i), t0.Add(time.Duration(i)*time.Millisecond))
			e.Wants = strings.Repeat("w", 150)
			if err := s.Append(e); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	events, bad, err := s.Drain()
	if err != nil || bad != 0 || len(events) != n {
		t.Errorf("Drain = %d events, %d unreadable, %v", len(events), bad, err)
	}
}
