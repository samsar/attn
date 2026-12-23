//go:build !darwin && !linux

package platform

import "errors"

// FreeBytes is supported only on macOS and Linux.
func FreeBytes(string) (int64, error) { return 0, errors.ErrUnsupported }
