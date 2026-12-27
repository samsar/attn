//go:build !e2e

package codex

import (
	"github.com/samsar/attn/internal/platform"
	"testing"
)

func TestIgnoreStandIn(t *testing.T) {
	w := newWorld(t)
	p := w.run(100, "/tmp/"+platform.TestAgentDir+"/codex", "--no-daemon")
	w.opens(p, threadN(1))
	w.thread(threadN(1), p.dir).turn("one")
	if got := w.observe(); len(got.Runs) != 0 || got.Skipped != 0 {
		t.Fatal(got)
	}
	p.argv[0] = "/usr/bin/codex"
	if got := w.observe(); len(got.Runs) != 1 {
		t.Fatal(got)
	}
}
