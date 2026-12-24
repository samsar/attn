//go:build !darwin && !linux

package platform

import "errors"

// ProcExe is supported only on macOS and Linux.
func ProcExe(int) (string, error) { return "", errors.ErrUnsupported }
