// Package awaketest makes the times a machine that slept reads, for tests of
// waits that leave its sleep out.
package awaketest

import (
	"time"
	"unsafe"
)

// Slept returns now as this machine's clock reads it after a sleep of d: the
// wall clock moved on, its monotonic reading as it was. now must have one.
func Slept(now time.Time, d time.Duration) time.Time {
	if now == now.Round(0) { //nolint:staticcheck // Equal would leave the reading out
		panic("awaketest.Slept: a time without a monotonic reading")
	}
	now = now.Add(d)
	// No function of time sets a reading alone, so this reaches into its Time:
	// its second field is that reading.
	(*struct {
		wall uint64
		ext  int64
		loc  *time.Location
	})(unsafe.Pointer(&now)).ext -= int64(d) //nolint:gosec // for tests alone, which fail if Time's fields change
	return now
}
