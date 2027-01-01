package ghostty

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/samsar/attn/internal/terminal"
)

// actions is a Ghostty's actions on the bus, as GTK exports them.
type actions struct{ asked chan string }

func (a actions) Activate(name string, args []dbus.Variant, _ map[string]dbus.Variant) *dbus.Error {
	if len(args) == 1 {
		name += " " + args[0].String()
	}
	a.asked <- name
	return nil
}

// A session bus of the test's own: with no Ghostty on it, Owner says so and
// starts none; with one, its process, and Present reaches its action.
func TestSessionBus(t *testing.T) {
	daemon, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("no dbus-daemon here")
	}
	cmd := exec.CommandContext(t.Context(), daemon, "--session", "--nofork", "--print-address", "--address=unix:path="+filepath.Join(t.TempDir(), "bus"))
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	address, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	address = strings.TrimSpace(address)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", address)

	if pid, err := (SessionBus{}).Owner(t.Context()); !errors.Is(err, terminal.ErrNotFound) {
		t.Errorf("no Ghostty: %d, %v", pid, err)
	}

	conn, err := dbus.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	a := actions{asked: make(chan string, 1)}
	if err := conn.Export(a, busObject, "org.gtk.Actions"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.RequestName(busName, dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}
	if pid, err := (SessionBus{}).Owner(t.Context()); pid != os.Getpid() || err != nil {
		t.Errorf("Owner = %d, %v; want this process, %d", pid, err, os.Getpid())
	}
	if err := (SessionBus{}).Present(t.Context(), 0x1f); err != nil {
		t.Fatal(err)
	}
	if got, want := <-a.asked, "present-surface @t 31"; got != want {
		t.Errorf("asked %q, want %q", got, want)
	}
}

// With no session bus a request fails at once. One that never answers is given
// up after busTimeout, which isn't the caller's deadline expiring.
func TestNoSessionBus(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(dir, "none"))
	if _, err := (SessionBus{}).Owner(t.Context()); !errors.Is(err, terminal.ErrFailed) {
		t.Errorf("no bus: %v", err)
	}

	stuck := filepath.Join(dir, "stuck")
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", stuck)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+stuck)
	began := time.Now()
	err = (SessionBus{}).Present(t.Context(), 1)
	if !errors.Is(err, errBusSlow) || !errors.Is(err, terminal.ErrFailed) || errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a bus that doesn't answer: %v", err)
	}
	if took := time.Since(began); took > 5*busTimeout {
		t.Errorf("gave up after %v", took)
	}
}
