package model

import "testing"

// on shows the status line everywhere, board only in a board's own tab,
// off nowhere; empty (an older daemon) or unknown values count as on.
func TestStatusLineShows(t *testing.T) {
	places := []Place{PlaceBoard, PlaceSplit, PlaceTab}
	for _, tt := range []struct {
		line StatusLine
		want []bool // by places
	}{
		{StatusLineOn, []bool{true, true, true}},
		{StatusLineBoard, []bool{true, false, false}},
		{StatusLineOff, []bool{false, false, false}},
		{"", []bool{true, true, true}},
		{"sometimes", []bool{true, true, true}},
	} {
		for i, p := range places {
			if got := tt.line.Shows(p); got != tt.want[i] {
				t.Errorf("%q in a %s: %v, want %v", tt.line, p, got, tt.want[i])
			}
		}
	}
	for _, l := range StatusLineChoices {
		if !l.Known() {
			t.Errorf("%q isn't known", l)
		}
	}
	if StatusLine("").Known() || StatusLine("On").Known() {
		t.Error("a status line that isn't one is known")
	}
}
