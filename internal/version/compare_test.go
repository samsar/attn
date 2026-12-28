package version

import "testing"

func TestNewer(t *testing.T) {
	for _, tt := range []struct {
		a, b string
		want bool
	}{
		{"v0.5.0", "v0.4.9", true}, {"0.10.0", "v0.9.9", true}, {"v1.0.0", "v0.99.0", true},
		{"v0.5.0", "v0.5.0", false}, {"v0.4.0", "v0.5.0", false},
		{"v0.5.0", "dev", false}, {"v0.5.0-3-gabc", "v0.4.0", false}, {"nonsense", "v0.4.0", false},
	} {
		if got := Newer(tt.a, tt.b); got != tt.want {
			t.Errorf("Newer(%q, %q) = %v", tt.a, tt.b, got)
		}
	}
}
