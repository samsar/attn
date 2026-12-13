package daemon

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/provider/providertest"
)

// MarkCreate makes a provider's mark, an empty file whose time is the last
// create's, and fails where it can't. Clear takes it away under the create
// lock, never one made since it was read, nor while a create is under way.
func TestMarks(t *testing.T) {
	h := home.Home{Path: t.TempDir()}
	m := marks{home: h}
	if _, ok, err := m.At("exe"); ok || err != nil {
		t.Errorf("before any: %t, %v", ok, err)
	}
	if err := MarkCreate(h, "exe"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(h.Made("exe")); err != nil || info.Size() != 0 || info.Mode().Perm() != 0o600 {
		t.Errorf("the mark: %v, %v", info, err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(h.Made("exe"), old, old); err != nil {
		t.Fatal(err)
	}
	was, ok, err := m.At("exe")
	if !ok || err != nil || time.Since(was) < time.Hour {
		t.Fatalf("at %s, %t, %v", was, ok, err)
	}
	if err := MarkCreate(h, "exe"); err != nil {
		t.Fatal(err)
	}
	now, _, _ := m.At("exe")
	if time.Since(now) > time.Minute {
		t.Errorf("marked again: %s, want now", now)
	}
	if err := m.Clear(t.Context(), "exe", was); err != nil {
		t.Errorf("clearing the old mark: %v", err)
	}
	if _, ok, _ := m.At("exe"); !ok {
		t.Error("clearing an old mark took a newer one")
	}

	lock, err := CreateLock(t.Context(), h, "exe")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Clear(t.Context(), "exe", now); err == nil {
		t.Error("cleared while a create is under way")
	}
	lock.Release()
	if err := m.Clear(t.Context(), "exe", now); err != nil {
		t.Errorf("clearing it: %v", err)
	}
	if _, err := os.Stat(h.Made("exe")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the mark stays: %v", err)
	}

	if err := os.WriteFile(filepath.Join(h.Path, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := MarkCreate(home.Home{Path: filepath.Join(h.Path, "file")}, "exe"); err == nil {
		t.Error("marked where no file can be made")
	}
}

// With no host, the daemon asks a provider nothing until attn marks that
// it makes a machine there; then, with no restart, it says the machines of
// this attn's that no host holds, until none is left long after the mark.
// While config.yaml's hosts: can't be read it looks for none.
func TestKeptWithNoHost(t *testing.T) {
	h := shortHome(t)
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	gated := func(t *testing.T, fake provider.Provider) (g *gate, changes *int) {
		_, _, g, err := withProviders(t.Context(), newGatedNode(), Options{Home: h, Executable: model.Executable{Path: os.Args[0]}}, followed(nil),
			time.Now(), slog.New(slog.DiscardHandler), func(string) provider.Registry { return provider.Registry{"fake": fake} })
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		ran := make(chan struct{})
		changes = new(int)
		go func() { defer close(ran); g.Run(ctx, func() { *changes++ }) }()
		t.Cleanup(func() { cancel(); <-ran })
		synctest.Wait()
		return g, changes
	}
	made := provider.Machine{ID: "sb3-3fa9c2", State: model.MachineAsleep, Location: "sb3-3fa9c2 (lon)", Kind: "standalone", Ours: true}
	theirs := provider.Machine{ID: "other", State: model.MachineRunning}
	synctest.Test(t, func(t *testing.T) {
		fake := &providertest.Fake{About: provider.Info{Name: "fake"}, Machines: []provider.Machine{theirs, made}}
		g, changes := gated(t, fake)
		time.Sleep(time.Hour)
		synctest.Wait()
		if asked := fake.Asked(); len(asked) != 0 || g.Kept() != nil {
			t.Fatalf("with no host and no mark, asked %q; kept %+v", asked, g.Kept())
		}
		if err := MarkCreate(h, "fake"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		want := []model.KeptMachine{{Provider: "fake", Machine: "sb3-3fa9c2", Name: "sb3", State: model.MachineAsleep, Location: "sb3-3fa9c2 (lon)", Kind: "standalone"}}
		if !slices.Equal(g.Kept(), want) || *changes != 1 {
			t.Errorf("a minute after the mark, kept %+v, told %d times", g.Kept(), *changes)
		}
		fake.Set([]provider.Machine{theirs}, nil)
		time.Sleep(30 * time.Minute)
		synctest.Wait()
		if _, err := os.Stat(h.Made("fake")); !errors.Is(err, fs.ErrNotExist) || g.Kept() != nil || *changes != 2 {
			t.Errorf("once it is gone: the mark %v, kept %+v, told %d times", err, g.Kept(), *changes)
		}
		asked := len(fake.Asked())
		time.Sleep(time.Hour)
		synctest.Wait()
		if n := len(fake.Asked()); n != asked {
			t.Errorf("with no mark left, asked %d more times", n-asked)
		}
	})
	if err := os.WriteFile(h.Config(), []byte("hosts: {sb3: {provider: fake}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		if err := MarkCreate(h, "fake"); err != nil {
			t.Fatal(err)
		}
		fake := &providertest.Fake{About: provider.Info{Name: "fake"}, Machines: []provider.Machine{made}}
		g, _ := gated(t, fake)
		time.Sleep(time.Hour)
		synctest.Wait()
		if asked := fake.Asked(); len(asked) != 0 || g.Kept() != nil {
			t.Errorf("while hosts: can't be read, asked %q; kept %+v", asked, g.Kept())
		}
	})
}
