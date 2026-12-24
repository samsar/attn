//go:build !darwin && !linux

package platform

import "errors"

// OpenFiles is supported only on macOS and Linux.
func OpenFiles(int) ([]OpenFile, error) { return nil, errors.ErrUnsupported }
