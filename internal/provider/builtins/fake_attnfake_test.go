//go:build attnfake

package builtins

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/provider/fakeprov"
)

// A build with the attnfake tag has the fake provider, its machines the file
// ATTN_FAKE_PROVIDER names in the environment All is given.
func TestTheFakeProvider(t *testing.T) {
	path := filepath.Join(t.TempDir(), "machines.json")
	if err := os.WriteFile(path, []byte(`{"machines":[{"id":"sb1","state":"asleep","dial":["true"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fake, ok := All(Options{Env: []string{fakeprov.Env + "=" + path}, Log: slog.New(slog.DiscardHandler)})[fakeprov.Name]
	if !ok {
		t.Fatal("no fake provider in a build with the attnfake tag")
	}
	if got, err := fake.List(t.Context()); err != nil || len(got) != 1 || got[0].ID != "sb1" || got[0].State != model.MachineAsleep {
		t.Errorf("its machines: %+v, %v; want sb1 asleep", got, err)
	}
}
