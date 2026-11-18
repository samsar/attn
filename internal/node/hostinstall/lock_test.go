package hostinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/node/wire"
)

// One change of a host at a time: a second Lock on it waits until its ctx
// ends, saying attn is changing it already; another host's isn't held up.
// A lock removed with its host while another Lock waited for it is never
// held: that one takes the file at its path, which the next then waits
// for.
func TestLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		first, err := Lock(t.Context(), dir, "box")
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := Lock(ctx, dir, "box"); !errors.Is(err, wire.ErrBusy) {
			t.Errorf("a second lock: %v", err)
		}
		other, err := Lock(t.Context(), dir, "vm")
		if err != nil {
			t.Fatalf("another host's: %v", err)
		}
		other.Release()

		waiter := make(chan *HostLock)
		go func() {
			l, err := Lock(t.Context(), dir, "box")
			if err != nil {
				t.Error(err)
			}
			waiter <- l
		}()
		synctest.Wait()
		if err := first.Remove(); err != nil {
			t.Fatal(err)
		}
		second := <-waiter
		if _, err := os.Stat(filepath.Join(dir, "box.lock")); err != nil {
			t.Errorf("the lock the waiter holds isn't there: %v", err)
		}
		ctx, cancel = context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := Lock(ctx, dir, "box"); !errors.Is(err, wire.ErrBusy) {
			t.Errorf("a lock while the waiter holds it: %v", err)
		}
		if err := second.Remove(); err != nil {
			t.Fatal(err)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != "vm.lock" {
			t.Errorf("after the removes: %v, %v", entries, err)
		}
	})
}
