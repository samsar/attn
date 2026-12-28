package news

import (
	"testing"

	"github.com/samsar/attn/internal/version"
)

func TestReleases(t *testing.T) {
	for i, r := range Releases {
		if r.Headline == "" || len(r.Lines) == 0 || !version.Newer(r.Version, "v0.0.0") {
			t.Errorf("%+v", r)
		}
		if i > 0 && !version.Newer(Releases[i-1].Version, r.Version) {
			t.Errorf("%s comes after %s: newest first", r.Version, Releases[i-1].Version)
		}
	}
	newest := Releases[0].Version
	if got := Since("v0.0.1", newest); len(got) != len(Releases) {
		t.Errorf("since the first: %d of %d", len(got), len(Releases))
	}
	if got := Since(newest, newest); len(got) != 0 {
		t.Errorf("since the newest: %+v", got)
	}
}
