//go:build !linux

package platform

import "time"

// ClockMoved matters only on Linux, where starts count from a boot time
// measured against the wall clock. macOS stamps a start with the wall
// clock at the time, which later clock changes don't affect.
func ClockMoved() (time.Duration, error) { return 0, nil }

// KeepBootTime matters only on Linux, the one platform that measures a
// boot time.
func KeepBootTime(string) error { return nil }
