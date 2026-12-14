package wire

import (
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// A host's advertised harnesses are shown (attn show's version label) and
// used to match its runs, so their text is cleaned on arrival too.
func TestCleanedHarnesses(t *testing.T) {
	h := Hello{Info: node.Info{Harnesses: []node.HarnessInfo{{
		ID:           "\x1b[2Jevil",
		Name:         "n\x1b]52;c;x\x07",
		Capabilities: []string{"hooks\x1b"},
	}}}}
	got := cleaned(h)
	if len(got.Info.Harnesses) != 1 {
		t.Fatalf("%d harnesses, want 1", len(got.Info.Harnesses))
	}
	hh := got.Info.Harnesses[0]
	for name, s := range map[string]string{"id": hh.ID, "name": hh.Name, "capability": hh.Capabilities[0]} {
		if strings.ContainsRune(s, 0x1b) || strings.ContainsRune(s, 0x07) {
			t.Errorf("%s still holds an escape: %q", name, s)
		}
	}
}

// What a host's node says of its tmux is shown in Hosts and the toasts, so
// its text is cleaned and cut, and none of it lost.
func TestCleanedTmux(t *testing.T) {
	got := cleaned(Hello{Tmux: &model.HostTmux{Version: "3.8a\x1b[31m", Starts: true, Why: "why\x07", Own: "the system's \x1b[2J3.4 is too old" + strings.Repeat(" and on", 100)}}).Tmux
	if got.Version != "3.8a[31m" || !got.Starts || got.Why != "why" || !strings.HasPrefix(got.Own, "the system's [2J3.4 is too old and on") || len([]rune(got.Own)) > maxWhyRunes {
		t.Errorf("cleaned: %+v", got)
	}
}
