package adaptertest

import (
	"fmt"
	"os"
	"slices"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/adapter/realhome"
	"github.com/samsar/attn/internal/harness"
)

// Elsewhere has a package's tests find every harness's things below userHome,
// from its TestMain: it makes that HOME, and unsets the variables that name a
// harness's folder. The folders they named until then are yours, as those in
// your home are (realhome.YoursEnv). A test that has an installer look at or
// change one of them after that, whatever it sets, panics before anything is
// read or written.
func Elsewhere(userHome string) error {
	if err := os.Setenv(realhome.YoursEnv, realhome.Yours(os.Getenv)); err != nil {
		return err
	}
	if err := os.Setenv("HOME", userHome); err != nil {
		return err
	}
	for _, name := range adapter.Kinds.Places() {
		if err := os.Unsetenv(name); err != nil {
			return err
		}
	}
	adapter.Kinds = slices.Clone(adapter.Kinds)
	for i, k := range adapter.Kinds {
		adapter.Kinds[i].Hooks = notYours{Installer: k.Hooks, id: k.ID}
	}
	return realhome.Check(os.Getenv)
}

// notYours is an installer that stays out of your own folders.
type notYours struct {
	harness.Installer
	id string
}

func (n notYours) Put(s harness.Site) (harness.Edit, error) {
	n.check(s)
	return n.Installer.Put(s)
}

func (n notYours) Take(s harness.Site) (harness.Edit, error) {
	n.check(s)
	return n.Installer.Take(s)
}

func (n notYours) Stand(s harness.Site) harness.Stand {
	n.check(s)
	return n.Installer.Stand(s)
}

func (n notYours) check(s harness.Site) {
	if err := realhome.CheckPath(n.id, s.In); err != nil {
		panic(fmt.Sprintf("a test would touch a harness's folder: %v", err))
	}
}
