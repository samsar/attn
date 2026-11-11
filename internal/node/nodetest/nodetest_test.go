package nodetest

import "testing"

// TestLocal runs the contract's suite against the local node, in process.
func TestLocal(t *testing.T) {
	Run(t, InProcess)
}
