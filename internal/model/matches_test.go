package model

import "testing"

func TestCompareRecords(t *testing.T) {
	inOrder := []string{"0.0", "0.1", "9.0", "9.2", "9.10", "10.0", "100.3", "113700000.0", "113700000.1"}
	for i, a := range inOrder {
		for j, b := range inOrder {
			if got := CompareRecords(a, b); (got < 0) != (i < j) || (got > 0) != (i > j) {
				t.Errorf("%s beside %s: %d", a, b, got)
			}
		}
	}
}
