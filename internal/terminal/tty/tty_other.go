//go:build !darwin && !linux

// Package tty is a terminal's job control, on macOS and Linux alone: here
// every call fails, so nothing is put in a terminal's foreground.
package tty

import (
	"errors"

	"golang.org/x/sys/unix"
)

// Foreground fails.
func Foreground(uintptr) (int, error) { return 0, errors.ErrUnsupported }

// SetForeground fails.
func SetForeground(uintptr, int) error { return errors.ErrUnsupported }

// FromBackground fails, running nothing.
func FromBackground(func() error) error { return errors.ErrUnsupported }

// InterruptKeyAlone does nothing.
func InterruptKeyAlone(*unix.Termios) {}

// DiscardInput fails.
func DiscardInput(uintptr) error { return errors.ErrUnsupported }
