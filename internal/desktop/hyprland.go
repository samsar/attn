package desktop

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// HyprlandVar is the variable that names the running Hyprland, which hyprctl
// finds it by.
const HyprlandVar = "HYPRLAND_INSTANCE_SIGNATURE"

// A window takes its front tab's title a moment after that tab comes to the
// front, so among several windows the title is looked for this often.
const (
	titleLooks = 6
	titleEvery = 50 * time.Millisecond
)

// address is a window's, as Hyprland names it. Nothing else of a window
// reaches a command.
var address = regexp.MustCompile(`^0x[0-9a-f]{1,16}$`)

// Hyprland raises windows on Hyprland, through its command, hyprctl.
type Hyprland struct {
	// Run runs hyprctl with args, Env added to its environment, and returns
	// its stdout.
	Run func(ctx context.Context, env []string, args ...string) ([]byte, error)
	Env []string
}

// hyprWindow is a window as hyprctl clients -j lists it.
type hyprWindow struct {
	Address string `json:"address"`
	Title   string `json:"title"`
	PID     int    `json:"pid"`
	Mapped  bool   `json:"mapped"`
}

// Raise focuses w, on whichever workspace it is: the one window of its
// process, or, of several, the one with its title. It returns ErrNotFound for
// none, and ErrAmbiguous where the title doesn't tell.
func (h Hyprland) Raise(ctx context.Context, w Window) error {
	at, err := h.find(ctx, w)
	if err != nil {
		return err
	}
	if !address.MatchString(at) {
		return fmt.Errorf("%w: Hyprland named a window %q", ErrFailed, at)
	}
	// Hyprland's dispatch takes Lua where its config is in Lua, and a
	// dispatcher's name where it isn't.
	said, err := h.Run(ctx, h.Env, "dispatch", `hl.dsp.focus({ window = "address:`+at+`" })`)
	if done(said, err) {
		return nil
	}
	said, plainErr := h.Run(ctx, h.Env, "dispatch", "focuswindow", "address:"+at)
	switch {
	case done(said, plainErr):
		return nil
	case err == nil:
		err = plainErr
	}
	if err == nil {
		return fmt.Errorf("%w: Hyprland didn't focus the window", ErrFailed)
	}
	return fmt.Errorf("%w: focus the window: %w", ErrFailed, err)
}

// done reports whether hyprctl said a dispatch was done. It exits with
// success for some that weren't, as for a window that is gone.
func done(said []byte, err error) bool {
	return err == nil && strings.TrimSpace(string(said)) == "ok"
}

// find returns the address of w.
func (h Hyprland) find(ctx context.Context, w Window) (string, error) {
	for look := 1; ; look++ {
		of, err := h.of(ctx, w.PID)
		switch {
		case err != nil:
			return "", err
		case len(of) == 0:
			return "", fmt.Errorf("Hyprland, of process %d: %w", w.PID, ErrNotFound)
		case len(of) == 1:
			return of[0].Address, nil
		}
		var titled []hyprWindow
		for _, one := range of {
			if w.titled(one.Title) {
				titled = append(titled, one)
			}
		}
		if len(titled) == 1 {
			return titled[0].Address, nil
		}
		if look == titleLooks || w.Title == "" {
			return "", fmt.Errorf("process %d has %d windows, %d of the title: %w", w.PID, len(of), len(titled), ErrAmbiguous)
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("%w: %w", ErrFailed, ctx.Err())
		case <-time.After(titleEvery):
		}
	}
}

// of lists the windows of process pid.
func (h Hyprland) of(ctx context.Context, pid int) ([]hyprWindow, error) {
	said, err := h.Run(ctx, h.Env, "clients", "-j")
	if err != nil {
		return nil, fmt.Errorf("%w: list the windows: %w", ErrFailed, err)
	}
	var all, of []hyprWindow
	if err := json.Unmarshal(said, &all); err != nil {
		return nil, fmt.Errorf("%w: read the list of windows: %w", ErrFailed, err)
	}
	for _, w := range all {
		if w.PID == pid && w.Mapped {
			of = append(of, w)
		}
	}
	return of, nil
}
