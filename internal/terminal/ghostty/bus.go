package ghostty

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/samsar/attn/internal/terminal"
)

// Ghostty on the session bus: the name its single instance takes there, and the
// object its actions are on.
const (
	busName   = "com.mitchellh.ghostty"
	busObject = dbus.ObjectPath("/com/mitchellh/ghostty")
)

// busTimeout bounds one request over the session bus, connecting included. It
// answers in milliseconds.
const busTimeout = time.Second

// errBusSlow means the session bus, or the Ghostty on it, didn't answer within
// busTimeout.
var errBusSlow = errors.New("no answer on the session bus")

// SessionBus is the desktop's session bus, connected to for each request. It
// starts neither a bus nor a Ghostty.
type SessionBus struct{}

// Owner is the process of the Ghostty that has busName.
func (SessionBus) Owner(ctx context.Context) (int, error) {
	var pid uint32
	err := onBus(ctx, func(ctx context.Context, conn *dbus.Conn) error {
		return conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.GetConnectionUnixProcessID", 0, busName).Store(&pid)
	})
	if e, ok := errors.AsType[dbus.Error](err); ok && e.Name == "org.freedesktop.DBus.Error.NameHasNoOwner" {
		return 0, fmt.Errorf("no %s is on the session bus: %w", app, terminal.ErrNotFound)
	}
	return int(pid), err
}

// Present asks for Ghostty's present-surface action, as GTK exports it.
func (SessionBus) Present(ctx context.Context, surface uint64) error {
	return onBus(ctx, func(ctx context.Context, conn *dbus.Conn) error {
		return conn.Object(busName, busObject).CallWithContext(ctx, "org.gtk.Actions.Activate", dbus.FlagNoAutoStart,
			"present-surface", []dbus.Variant{dbus.MakeVariant(surface)}, map[string]dbus.Variant{}).Err
	})
}

// onBus runs ask with a connection to the session bus, all within busTimeout.
// A failure is terminal.ErrFailed.
func onBus(ctx context.Context, ask func(context.Context, *dbus.Conn) error) error {
	within, cancel := context.WithTimeout(ctx, busTimeout)
	defer cancel()
	err := connected(within, ask)
	switch {
	case err == nil:
		return nil
	case within.Err() != nil && ctx.Err() == nil:
		err = errBusSlow
	}
	return fmt.Errorf("ask %s: %w: %w", app, terminal.ErrFailed, err)
}

// connected runs ask with a connection of its own, which ends with ctx.
func connected(ctx context.Context, ask func(context.Context, *dbus.Conn) error) error {
	conn, err := dbus.SessionBusPrivateNoAutoStartup(dbus.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("reach the session bus: %w", err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.Auth(nil); err != nil {
		return fmt.Errorf("sign in to the session bus: %w", err)
	}
	if err := conn.Hello(); err != nil {
		return fmt.Errorf("join the session bus: %w", err)
	}
	return ask(ctx, conn)
}
