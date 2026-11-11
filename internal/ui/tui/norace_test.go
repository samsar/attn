//go:build !race

package tui

// raceDetector reports whether the tests run under the race detector, which
// makes timed code several times slower.
const raceDetector = false
