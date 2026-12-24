package codex

import (
	"path/filepath"
	"testing"
)

func TestCheck(t *testing.T) {
	check := func(h *testHome) Check {
		t.Helper()
		c, err := h.read.Check(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := check(newHome(t)); c.Sessions != 0 || c.Newest != 0 || c.NoIndex == "" {
		t.Errorf("an empty home: %+v", c)
	}
	h := newHome(t)
	for n := 1; n <= 7; n++ {
		h.rollout(threadN(n), begin(threadN(n), "").turn().String())
	}
	h.rollout(childThread, fixture(t, "rollouts-0.180.0/child.jsonl"))
	if c := check(h); c.Sessions != 7 || c.Newest != checkRollouts || c.Unknown != 0 || c.Skipped != 0 {
		t.Errorf("transcripts of a known form: %+v", c)
	}
	h.write(h.path(threadN(7)), `{"type":"thread_header"}`+"\n")
	h.write(filepath.Join(h.dir, indexFile), "not a database")
	if c := check(h); c.Sessions != 6 || c.Unknown != 1 || c.Skipped != 1 || c.NoIndex == "" {
		t.Errorf("one of another form: %+v", c)
	}
}
