package state

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// JudgeHosting must not hold State.mu while probing remote servers via gone,
// and must deduplicate gone probes across multiple hosted runs on the same
// server.
func TestJudgeHostingProbesOutsideLockAndDeduplicates(t *testing.T) {
	f := newFixture(t)
	// Start 4 hosted runs on the same tmux server.
	for i := range 4 {
		runID := fmt.Sprintf("r-00000000000%d", i+1)
		if err := f.BeginHosted(node.RunSpec{ID: runID, Harness: HarnessClaude, Dir: fmt.Sprintf("/p/%d", i)}, t0); err != nil {
			t.Fatal(err)
		}
	}
	hosted := func(name, runID string) node.Run {
		r := run(name, model.ActivityNeedsYou, model.BecauseTurnDone)
		r.RunID = runID
		r.Conversation.SessionID = "sess-" + name
		return r
	}
	f.Apply(snapshot(
		hosted("a", "r-000000000001"),
		hosted("b", "r-000000000002"),
		hosted("c", "r-000000000003"),
		hosted("d", "r-000000000004"),
	), t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{
		"r-000000000001", "r-000000000002", "r-000000000003", "r-000000000004",
	}}, t0)
	// Runs vanish from snapshot so they are eligible to be judged lost.
	f.Apply(snapshot(), t0.Add(time.Minute))

	var calls atomic.Int32
	inGone := make(chan struct{})
	releaseGone := make(chan struct{})
	done := make(chan Judged, 1)
	go func() {
		done <- f.State.JudgeHosting("local", node.Hosting{}, func(string) (bool, error) {
			if calls.Add(1) == 1 {
				close(inGone)
				<-releaseGone
			}
			return true, nil
		}, t0.Add(2*time.Minute))
	}()

	<-inGone
	// State reads must not block while gone is in flight.
	readDone := make(chan struct{})
	go func() {
		_ = f.Seq()
		_ = f.Board("")
		close(readDone)
	}()
	select {
	case <-readDone:
	case <-time.After(time.Second):
		close(releaseGone)
		t.Fatal("State reads blocked while JudgeHosting called gone")
	}

	close(releaseGone)
	judged := <-done
	if got := calls.Load(); got != 1 {
		t.Errorf("gone called %d times for 4 runs on one server, want 1", got)
	}
	if len(judged.Resumes) != 4 {
		t.Errorf("resumes = %d, want 4", len(judged.Resumes))
	}
}

type blockingBackupStore struct {
	store.Store
	inBackup      chan struct{}
	releaseBackup chan struct{}
	calls         atomic.Int32
}

func (b *blockingBackupStore) Backup(ctx context.Context, kind string, now time.Time) (string, error) {
	if kind == store.BackupBeforeMerge && b.calls.Add(1) == 1 {
		close(b.inBackup)
		<-b.releaseBackup
	}
	return b.Store.Backup(ctx, kind, now)
}

// Apply must not hold State.mu while running VACUUM INTO before the first
// merge.
func TestMergeBackupRunsOutsideLock(t *testing.T) {
	f := newFixture(t)
	bs := &blockingBackupStore{
		Store:         f.store,
		inBackup:      make(chan struct{}),
		releaseBackup: make(chan struct{}),
	}
	f.store = bs

	// Create a session agent and an unattached job agent, then show the job
	// parked in the session's pane so Apply merges them and triggers
	// BackupBeforeMerge.
	f.Apply(snapshot(session(), paneless(parkedJob())), t0)

	done := make(chan bool, 1)
	go func() {
		done <- f.Apply(snapshot(parkedJob()), t0.Add(time.Minute))
	}()

	select {
	case <-bs.inBackup:
	case <-time.After(2 * time.Second):
		t.Fatal("expected BackupBeforeMerge to be called")
	}

	// State reads must not block while VACUUM INTO backup runs.
	readDone := make(chan struct{})
	go func() {
		_ = f.Seq()
		_ = f.Board("")
		close(readDone)
	}()
	select {
	case <-readDone:
	case <-time.After(time.Second):
		close(bs.releaseBackup)
		t.Fatal("State reads blocked while merge backup ran")
	}

	close(bs.releaseBackup)
	<-done
	if got := bs.calls.Load(); got != 1 {
		t.Errorf("backup calls = %d, want 1", got)
	}
}
