//go:build !darwin && !linux

package platform

import (
	"errors"
	"time"
)

// ProcStart is supported only on macOS and Linux.
func ProcStart(int) (time.Time, error) {
	return time.Time{}, errors.ErrUnsupported
}

// ProcInfo is supported only on macOS and Linux.
func ProcInfo(int) (Proc, error) {
	return Proc{}, errors.ErrUnsupported
}

// ProcBasic is supported only on macOS and Linux.
func ProcBasic(int) (Proc, error) {
	return Proc{}, errors.ErrUnsupported
}

// processes is supported only on macOS and Linux.
func processes() ([]Proc, error) {
	return nil, errors.ErrUnsupported
}

// ProcUsage is supported only on macOS and Linux.
func ProcUsage(int) (Usage, error) {
	return Usage{}, errors.ErrUnsupported
}
