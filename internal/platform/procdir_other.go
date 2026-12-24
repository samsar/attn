//go:build !darwin && !linux

package platform

import "errors"

// ProcDir is supported only on macOS and Linux.
func ProcDir(int) (string, error) { return "", errors.ErrUnsupported }
