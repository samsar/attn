package platform

import (
	"os"
	"testing"
)

// A guess too small is made larger until the kernel leaves room to spare.
func TestDescriptorsBeyondTheGuess(t *testing.T) {
	const held = 50
	for range held {
		f, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
	}
	all, err := descriptorsFrom(os.Getpid(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	got, err := descriptorsFrom(os.Getpid(), 1)
	if err != nil || len(got) != len(all) || len(got) < held {
		t.Errorf("%d descriptors from a guess of 1, %v; want %d", len(got), err, len(all))
	}
}
