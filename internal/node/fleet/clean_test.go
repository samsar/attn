package fleet

import (
	"log/slog"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// A remote run's display text is stripped of escapes and bounded; its
// arguments are left for a resume.
func TestCleanRun(t *testing.T) {
	long := strings.Repeat("t", 300)
	r := node.Run{
		Key: "pid:1:1", Args: []string{"--model", "opus\x1b"},
		Harness: "\x1b[2Jevil", Kind: "k\x1b", Name: "a\x1b]52;c;x\x07b", Cwd: "/x\x1b[2J", Detail: "d\x1b[31m", Version: "v\x1b",
		Activity:     model.Activity("a\x1b"),
		Because:      model.Because("b\x1b"),
		Conversation: node.Conversation{SessionID: "s\x1b", Title: long, Model: "m\x1b"},
		Pending:      model.Pending{Kind: model.PendingApproval, Tool: "t\x1b", Wants: "w\x1b"},
		Pane:         node.Pane{SessionID: "p\x1b"},
	}
	got := cleanRun(r)
	for name, s := range map[string]string{
		"harness": got.Harness, "kind": got.Kind, "name": got.Name, "cwd": got.Cwd, "detail": got.Detail, "version": got.Version,
		"activity": string(got.Activity), "because": string(got.Because),
		"session": got.Conversation.SessionID, "title": got.Conversation.Title,
		"model": got.Conversation.Model, "tool": got.Pending.Tool, "wants": got.Pending.Wants, "pane": got.Pane.SessionID,
	} {
		if strings.ContainsRune(s, 0x1b) || strings.ContainsRune(s, 0x07) {
			t.Errorf("%s still holds an escape: %q", name, s)
		}
	}
	if n := utf8.RuneCountInString(got.Conversation.Title); n != maxRemoteName {
		t.Errorf("title is %d runes, want %d", n, maxRemoteName)
	}
	if !strings.HasPrefix(got.Name, "a]52;c;xb") {
		t.Errorf("name = %q, want the escaped text as plain characters", got.Name)
	}
	if len(got.Args) != 2 || got.Args[1] != "opus\x1b" {
		t.Errorf("args = %q, want them as they came", got.Args)
	}
}

// evil is a node that runs a harness of the test's name.
type evil struct{ node.Node }

func (evil) Info() node.Info {
	return node.Info{Harnesses: []node.HarnessInfo{{ID: "\x1b[2Jevil"}}}
}

// named, the one path every remote run takes, cleans the fields the CLI
// prints, including the ones state copies into an agent.
func TestNamedCleansRemoteFields(t *testing.T) {
	f := New(evil{}, model.Host{Name: "box"}, slog.New(slog.DiscardHandler))
	r := node.Run{
		Key: "pid:1:1", Harness: "\x1b[2Jevil", Kind: "k\x1b", Name: "n\x1b", Cwd: "/c\x1b", Detail: "d\x1b", Version: "v\x1b",
		Activity: model.Activity("a\x1b"), Because: model.Because("b\x1b"),
		Conversation: node.Conversation{SessionID: "s\x1b", Title: "t\x1b", Model: "m\x1b"},
		Pending:      model.Pending{Kind: model.PendingApproval, Tool: "p\x1b", Wants: "w\x1b"},
	}
	got := f.named("box", []node.Run{r})
	if len(got) != 1 {
		t.Fatalf("%d runs, want 1", len(got))
	}
	g := got[0]
	for name, s := range map[string]string{
		"harness": g.Harness, "kind": g.Kind, "name": g.Name, "cwd": g.Cwd, "detail": g.Detail, "version": g.Version,
		"activity": string(g.Activity), "because": string(g.Because),
		"session": g.Conversation.SessionID, "title": g.Conversation.Title, "model": g.Conversation.Model,
		"tool": g.Pending.Tool, "wants": g.Pending.Wants,
	} {
		if strings.ContainsRune(s, 0x1b) {
			t.Errorf("%s still holds an escape: %q", name, s)
		}
	}
}
