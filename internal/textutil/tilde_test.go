package textutil

import "testing"

// Tilde writes every path in home from ~, and leaves alone a path that only
// starts the same way or holds home further in.
func TestTilde(t *testing.T) {
	const home = "/Users/sam"
	for _, tt := range []struct{ in, want string }{
		{"/Users/sam", "~"},
		{"/Users/sam/.claude/settings.json", "~/.claude/settings.json"},
		{"installed in /Users/sam/.claude/settings.json (11 events)", "installed in ~/.claude/settings.json (11 events)"},
		{"/Users/sam/a and /Users/sam/b", "~/a and ~/b"},
		{"in /Users/sam.", "in ~."},
		{"/Users/samantha/x", "/Users/samantha/x"},
		{"/x/Users/sam/y", "/x/Users/sam/y"},
		{"/Users/sam.old/y", "/Users/sam.old/y"},
		{"(/Users/sam)", "(~)"},
		{"nothing of it", "nothing of it"},
	} {
		if got := Tilde(tt.in, home); got != tt.want {
			t.Errorf("Tilde(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
	for _, home := range []string{"", "/"} {
		if got := Tilde("/Users/sam/x", home); got != "/Users/sam/x" {
			t.Errorf("Tilde with home %q = %q, want it unchanged", home, got)
		}
	}
	if got := Tilde("/Users/sam/x", "/Users/sam/"); got != "~/x" {
		t.Errorf("a home with a trailing slash: %q", got)
	}
}
