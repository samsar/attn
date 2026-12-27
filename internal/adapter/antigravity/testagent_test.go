//go:build !e2e

package antigravity

import (
	"github.com/samsar/attn/internal/platform"
	"testing"
)

func TestIgnoreStandIn(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		p.argv[0] = "/tmp/" + platform.TestAgentDir + "/agy"
		if got := w.look(); len(got.Runs) != 0 || got.Skipped != 0 {
			t.Fatal(got)
		}
		p.argv[0] = "/usr/bin/agy"
		if got := w.look(); len(got.Runs) != 1 {
			t.Fatal(got)
		}
	})
}
