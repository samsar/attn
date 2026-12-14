package own

import (
	"context"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// The executable runs as soon as it is unpacked, while other goroutines
// start processes, as a node's do. One started as the file is written would
// hold it open until it execs, and Linux runs no file open for writing (text
// file busy).
func TestUnpackRunsWhileOthersStart(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	var others sync.WaitGroup
	for range 8 {
		others.Go(func() {
			for ctx.Err() == nil {
				_ = exec.CommandContext(ctx, "/bin/true").Run() // ended with ctx
			}
		})
	}
	defer others.Wait()
	defer cancel()
	// Big enough to take a while to write.
	b := fake(t, "3.8a", "mine\n#"+strings.Repeat("not much", 1<<15))
	dir := t.TempDir()
	for i := range 200 {
		path, err := b.Unpack(filepath.Join(dir, strconv.Itoa(i)))
		if err != nil {
			t.Fatal(err)
		}
		if out, err := exec.CommandContext(t.Context(), path).Output(); err != nil || string(out) != "mine\n" {
			t.Fatalf("unpacked %d times before, it said %q: %v", i, out, err)
		}
	}
}
