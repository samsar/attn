package wire

import (
	"encoding/json"
	"errors"
	"strconv"
	"testing"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// A host's answer is bounded by its bytes, but tiny entries make many of
// them; a page past its records, runs or exits is refused before its runs
// are folded.
func TestALogPageOverItsLimitsIsRefused(t *testing.T) {
	r := NewRemote(RemoteOptions{Name: "vm"})
	r.logs.epoch = "e"
	t.Run("records", func(t *testing.T) {
		page := node.Page{Epoch: "e", Records: make([]json.RawMessage, maxLogPage+1)}
		if err := r.takePage(page, maxLogPage); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("takePage = %v, want ErrTooLarge", err)
		}
	})
	t.Run("records when none were asked for", func(t *testing.T) {
		page := node.Page{Epoch: "e", Records: []json.RawMessage{json.RawMessage(`{"Seq":1}`)}}
		if err := r.takePage(page, 0); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("takePage = %v, want ErrTooLarge", err)
		}
	})
	t.Run("a view's runs", func(t *testing.T) {
		page := node.Page{Epoch: "e", View: &node.View{Seq: 1, Runs: make([]node.Run, maxRuns+1)}}
		if err := r.takePage(page, 0); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("takePage = %v, want ErrTooLarge", err)
		}
	})
	t.Run("a view's exits", func(t *testing.T) {
		exits := make(map[string]model.Exit, maxRuns+1)
		for i := 0; i <= maxRuns; i++ {
			exits[strconv.Itoa(i)] = model.ExitClosed
		}
		page := node.Page{Epoch: "e", View: &node.View{Seq: 1, Runs: make([]node.Run, 1), Exits: exits}}
		if err := r.takePage(page, 0); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("takePage = %v, want ErrTooLarge", err)
		}
	})
	t.Run("a record's runs", func(t *testing.T) {
		raw, err := json.Marshal(node.Record{Seq: 1, Runs: make([]node.Run, maxRuns+1)})
		if err != nil {
			t.Fatal(err)
		}
		page := node.Page{Epoch: "e", Records: []json.RawMessage{raw}}
		if err := r.takePage(page, 1); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("takePage = %v, want ErrTooLarge", err)
		}
	})
	t.Run("a record's exits", func(t *testing.T) {
		exits := make(map[string]model.Exit, maxRuns+1)
		for i := 0; i <= maxRuns; i++ {
			exits[strconv.Itoa(i)] = model.ExitClosed
		}
		raw, err := json.Marshal(node.Record{Seq: 1, Exits: exits})
		if err != nil {
			t.Fatal(err)
		}
		page := node.Page{Epoch: "e", Records: []json.RawMessage{raw}}
		if err := r.takePage(page, 1); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("takePage = %v, want ErrTooLarge", err)
		}
	})
	t.Run("a folded view's runs", func(t *testing.T) {
		r := NewRemote(RemoteOptions{Name: "vm"})
		r.logs.epoch = "e"
		runs := make([]node.Run, maxRuns)
		for i := range runs {
			runs[i].Key = strconv.Itoa(i)
		}
		r.logs.view = node.View{Runs: runs}
		raw, err := json.Marshal(node.Record{Seq: 1, Runs: []node.Run{{Key: "pid:1:1"}}})
		if err != nil {
			t.Fatal(err)
		}
		page := node.Page{Epoch: "e", Records: []json.RawMessage{raw}}
		if err := r.takePage(page, 1); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("takePage = %v, want ErrTooLarge", err)
		}
	})
}

// A legitimate page that would queue past the cap stops at the last record
// that fits, so the next read resumes there rather than refusing the host.
func TestALogPageStopsAtTheQueuedCap(t *testing.T) {
	r := NewRemote(RemoteOptions{Name: "vm"})
	r.logs.epoch = "e"
	runs := make([]node.Run, 500)
	for i := range runs {
		runs[i].Key = strconv.Itoa(i)
	}
	r.logs.view = node.View{Runs: runs}
	page := node.Page{Epoch: "e"}
	for i := range 401 {
		raw, err := json.Marshal(node.Record{Seq: uint64(i + 1)})
		if err != nil {
			t.Fatal(err)
		}
		page.Records = append(page.Records, raw)
	}
	if err := r.takePage(page, len(page.Records)); err != nil {
		t.Fatalf("takePage = %v, want nil", err)
	}
	if r.logs.folded != 400 || len(r.logs.queue) != 400 {
		t.Errorf("folded %d, queued %d; want 400 and 400", r.logs.folded, len(r.logs.queue))
	}
	raw, err := json.Marshal(node.Record{Seq: 401})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.takePage(node.Page{Epoch: "e", Records: []json.RawMessage{raw}}, 1); err != nil {
		t.Fatalf("the next page = %v, want nil", err)
	}
	if r.logs.folded != 401 {
		t.Errorf("folded %d after the next page, want 401", r.logs.folded)
	}
}

// A view handed over as the base is queued too, so its runs and exits count
// against the cap with the records that follow.
func TestAHeldViewCountsAgainstTheQueuedCap(t *testing.T) {
	r := NewRemote(RemoteOptions{Name: "vm"})
	r.logs.epoch = "e"
	r.logs.base = true
	runs := make([]node.Run, maxRuns)
	exits := make(map[string]model.Exit, maxRuns)
	for i := range runs {
		runs[i].Key = strconv.Itoa(i)
		exits[runs[i].Key] = model.ExitClosed
	}
	page := node.Page{Epoch: "e", View: &node.View{Seq: 0, Runs: runs, Exits: exits}}
	for i := range 2 {
		raw, err := json.Marshal(node.Record{Seq: uint64(i + 1)})
		if err != nil {
			t.Fatal(err)
		}
		page.Records = append(page.Records, raw)
	}
	if err := r.takePage(page, len(page.Records)); err != nil {
		t.Fatalf("takePage = %v, want nil", err)
	}
	if r.logs.folded != 1 || len(r.logs.queue) != 2 {
		t.Errorf("folded %d, queued %d; want 1 and 2", r.logs.folded, len(r.logs.queue))
	}
}

// Exits for runs the view no longer holds are still copied into each queued
// record, so they count against the cap too.
func TestALogPageStopsAtTheQueuedCapWithRecordExits(t *testing.T) {
	r := NewRemote(RemoteOptions{Name: "vm"})
	r.logs.epoch = "e"
	r.logs.view = node.View{Runs: []node.Run{{Key: "live"}}}
	page := node.Page{Epoch: "e"}
	for i := range 50 {
		exits := make(map[string]model.Exit, 5000)
		for j := range 5000 {
			exits["gone-"+strconv.Itoa(i)+"-"+strconv.Itoa(j)] = model.ExitClosed
		}
		raw, err := json.Marshal(node.Record{Seq: uint64(i + 1), Exits: exits})
		if err != nil {
			t.Fatal(err)
		}
		page.Records = append(page.Records, raw)
	}
	if err := r.takePage(page, len(page.Records)); err != nil {
		t.Fatalf("takePage = %v, want nil", err)
	}
	if r.logs.folded == 0 || r.logs.folded >= 50 || len(r.logs.queue) >= 50 {
		t.Fatalf("folded %d, queued %d; want some, under 50", r.logs.folded, len(r.logs.queue))
	}
	queued := 0
	for _, rec := range r.logs.queue {
		queued += len(rec.Runs) + len(rec.Exits)
	}
	if queued > maxQueuedRuns {
		t.Errorf("queued %d copies, over %d", queued, maxQueuedRuns)
	}
}

// A handshake is bounded too, so a node can't make every status copy an
// unbounded harness list.
func TestAHandshakeOverItsHarnessesIsCut(t *testing.T) {
	h := cleaned(Hello{Info: node.Info{Harnesses: make([]node.HarnessInfo, maxHarnesses+1)}})
	if len(h.Info.Harnesses) != maxHarnesses {
		t.Errorf("harnesses: %d, want %d", len(h.Info.Harnesses), maxHarnesses)
	}
}

// A snapshot naming more runs than a node may is refused.
func TestASnapshotOverItsRunsIsRefused(t *testing.T) {
	if err := checkSnapshot(node.Snapshot{Runs: make([]node.Run, maxRuns)}); err != nil {
		t.Fatalf("checkSnapshot at the cap = %v, want nil", err)
	}
	if err := checkSnapshot(node.Snapshot{Runs: make([]node.Run, maxRuns+1)}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("checkSnapshot over the cap = %v, want ErrTooLarge", err)
	}
}
