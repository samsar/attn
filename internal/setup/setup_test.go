package setup

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/home"
)

// What a board last started an agent on is read back as it was kept, beside
// your answers, which it leaves alone; with none, the file doesn't mention it.
func TestStartedRoundTrip(t *testing.T) {
	h := home.Home{Path: filepath.Join(t.TempDir(), "attn")}
	if a, err := Read(h); err != nil || !reflect.DeepEqual(a, Answers{}) {
		t.Fatalf("with no file: %+v, %v", a, err)
	}
	if err := os.MkdirAll(h.Path, 0o700); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	change := func(f func(*Answers)) Answers {
		t.Helper()
		if err := Change(h, f); err != nil {
			t.Fatal(err)
		}
		a, err := Read(h)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	answered := change(func(a *Answers) { a.At, a.Daily = at, true })
	if b, err := os.ReadFile(h.Setup()); err != nil || strings.Contains(string(b), "started") {
		t.Errorf("no start yet, and the file says %s, %v", b, err)
	}
	for _, started := range []Started{{Host: "box", Harness: "opencode"}, {Host: "box"}, {Harness: "codex"}, {}} {
		want := answered
		want.Started = started
		if got := change(func(a *Answers) { a.Started = started }); !reflect.DeepEqual(got, want) {
			t.Errorf("kept %+v, want %+v", got, want)
		}
	}
}
