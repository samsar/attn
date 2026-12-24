//go:build !darwin && !linux

package platform

import "errors"

// ProcArgs is supported only on macOS and Linux.
func ProcArgs(int) ([]string, error) { return nil, errors.ErrUnsupported }

// ProcEnv is supported only on macOS and Linux.
func ProcEnv(int) ([]string, error) { return nil, errors.ErrUnsupported }

// ProcVar is supported only on macOS and Linux.
func ProcVar(int, string) (string, error) { return "", errors.ErrUnsupported }
