package chief

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
)

// toolsHarness is a harness whose sessions take an attn mcp of their own.
type toolsHarness struct{ harness.Harness }

func (toolsHarness) SessionTools(server string, mcp harness.Command, path string, allow []string) ([]byte, []string, error) {
	return []byte(strings.Join(slices.Concat([]string{server}, mcp.Argv, mcp.Env), " ") + "\n"), append([]string{"--tools", path}, allow...), nil
}

// A task's agent gets a file of its own, yours alone, that starts attn mcp as that
// task, and the arguments that name it; the next attn writes the files there are
// again with where it is, and nothing else. A harness whose sessions can't take
// one gets nothing.
func TestTaskTools(t *testing.T) {
	h := home.Home{Path: filepath.Join(t.TempDir(), "h")}
	at := func(attn string) *Desk {
		return New(Options{Home: h, Attn: attn, Setting: func() model.ChiefSetting { return model.ChiefSetting{} }, Harness: func(id string) (harness.Harness, bool) {
			if id == model.HarnessClaude {
				return toolsHarness{}, true
			}
			return noDesk{name: "Pi"}, id == "pi"
		}})
	}
	if err := at("/old/attn").RenewTaskTools(); err != nil {
		t.Errorf("with no tasks: %v", err)
	}
	file := filepath.Join(h.Path, "chief-tasks", "t-1.json")
	args, err := at("/old/attn").TaskTools(model.HarnessClaude, "t-1")
	if want := []string{"--tools", file, "card"}; err != nil || !slices.Equal(args, want) {
		t.Errorf("arguments %q, %v, want %q", args, err, want)
	}
	if got, want := readFile(t, file), "attn-task /old/attn mcp --as task:t-1 ATTN_HOME="+h.Path+"\n"; got != want {
		t.Errorf("wrote %q, want %q", got, want)
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the file's mode: %v, %v", info.Mode(), err)
	}
	for _, id := range []string{"pi", "none"} {
		if args, err := at("/old/attn").TaskTools(id, "t-2"); err != nil || args != nil {
			t.Errorf("on %s: %q, %v", id, args, err)
		}
	}
	if err := at("/new/attn").RenewTaskTools(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, file); !strings.HasPrefix(got, "attn-task /new/attn mcp --as task:t-1 ") {
		t.Errorf("another attn left %q", got)
	}
	if files, err := os.ReadDir(filepath.Dir(file)); err != nil || len(files) != 1 {
		t.Errorf("%d files: %v", len(files), err)
	}
}
