package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/model"
)

// chiefOf is the chief's readers: the fixture's reads, and m's memory.
type chiefOf struct {
	*fakeReader
	*fakeMemory
	*fakeProposals
}

// newCatalog is a catalog over r and the chief's c, closed as the test
// ends.
func newCatalog(t *testing.T, r Reader, c ChiefReader) *Catalog {
	t.Helper()
	cat, err := NewCatalog(t.Context(), r, c, Options{Version: "v0.4.0-test", Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cat.Close(); err != nil {
			t.Error(err)
		}
	})
	return cat
}

// decoded is l's tools as a client decodes them.
func decoded(t *testing.T, l List) []*mcp.Tool {
	t.Helper()
	out := make([]*mcp.Tool, 0, len(l.Tools))
	for _, raw := range l.Tools {
		var tool mcp.Tool
		if err := json.Unmarshal(raw, &tool); err != nil {
			t.Fatal(err)
		}
		out = append(out, &tool)
	}
	return out
}

// Each actor's list is attn mcp's as its own server lists it (the golden
// files): yours the reads, the chief's those, memory's 5 and its 3 change
// tools, with each one's instructions. Its fingerprint is the same for another catalog of
// the same tools, and differs for a description changed, or a tool left
// out.
func TestCatalogLists(t *testing.T) {
	cat := newCatalog(t, fixture(), chiefOf{fixture(), &fakeMemory{}, &fakeProposals{}})
	yours, ok := cat.List("")
	if !ok {
		t.Fatal("no list for you")
	}
	b, err := json.MarshalIndent(decoded(t, yours), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "tools.golden", string(b)+"\n")
	chiefs, ok := cat.List(Chief)
	if !ok {
		t.Fatal("no list for the chief")
	}
	var mem, changes []*mcp.Tool
	for _, tool := range decoded(t, chiefs) {
		switch {
		case strings.HasPrefix(tool.Name, "memory_"):
			mem = append(mem, tool)
		case slices.Contains([]string{"proposals", "propose", "write_card"}, tool.Name):
			changes = append(changes, tool)
		}
	}
	if b, err = json.MarshalIndent(mem, "", "  "); err != nil {
		t.Fatal(err)
	}
	golden(t, "memory_tools.golden", string(b)+"\n")
	if b, err = json.MarshalIndent(changes, "", "  "); err != nil {
		t.Fatal(err)
	}
	golden(t, "proposal_tools.golden", string(b)+"\n")
	if len(chiefs.Tools) != len(yourTools)+8 || yours.Instructions != instructions || chiefs.Instructions != ChiefInstructions || yours.Relay != model.Relay {
		t.Errorf("the chief's %d tools, your instructions %q, the chief's %q", len(chiefs.Tools), yours.Instructions, chiefs.Instructions)
	}
	if _, ok := cat.List("helper"); ok {
		t.Error("a list for an actor attn serves none")
	}

	again, _ := newCatalog(t, fixture(), chiefOf{fixture(), &fakeMemory{}, &fakeProposals{}}).List("")
	if again.Fingerprint != yours.Fingerprint || yours.Fingerprint == chiefs.Fingerprint {
		t.Errorf("fingerprints: yours %s, another catalog's %s, the chief's %s", yours.Fingerprint, again.Fingerprint, chiefs.Fingerprint)
	}
	a := cat.actors[""]
	changed := slices.Clone(a.tools)
	changed[0].json = []byte(strings.Replace(string(changed[0].json), "One agent", "One agent, by its id", 1))
	if listOf(yours.Instructions, changed).Fingerprint == yours.Fingerprint {
		t.Error("a description changed, the fingerprint didn't")
	}
	without, _ := cat.List(Chief, "memory_forget")
	if without.Has("memory_forget") || !without.Has("memory_note") || len(without.Tools) != len(yourTools)+7 || without.Fingerprint == chiefs.Fingerprint {
		t.Errorf("the chief's list without memory_forget: %d tools, fingerprint %s", len(without.Tools), without.Fingerprint)
	}
	if same, _ := cat.List(Chief, "act"); same.Fingerprint != chiefs.Fingerprint {
		t.Error("leaving out a tool the list doesn't have changed it")
	}
}

// The tools marked destructive are those the desk's settings ask about
// (Asked): memory_forget alone, the chief's.
func TestCatalogDestructive(t *testing.T) {
	cat := newCatalog(t, fixture(), chiefOf{fixture(), &fakeMemory{}, &fakeProposals{}})
	if got := cat.Destructive(Chief); !slices.Equal(got, Asked()) || !slices.Equal(got, []string{"memory_forget"}) {
		t.Errorf("the chief's destructive tools %q, asked %q", got, Asked())
	}
	if got := cat.Destructive(""); len(got) != 0 {
		t.Errorf("your destructive tools %q, want none", got)
	}
}

// Each call through the catalog answers as attn mcp's own server does (the
// golden files), reading the same; arguments a tool doesn't take are its
// error; a tool not in the actor's list is ErrNoTool, the chief's memory
// tools among them for you.
func TestCatalogCalls(t *testing.T) {
	for _, tt := range toolCases {
		t.Run(tt.name, func(t *testing.T) {
			r := fixture()
			cat := newCatalog(t, r, chiefOf{fixture(), &fakeMemory{}, &fakeProposals{}})
			args, err := json.Marshal(tt.args)
			if err != nil {
				t.Fatal(err)
			}
			if tt.args == nil {
				args = []byte("{}")
			}
			checkGolden(t, tt.name, callOf(t, cat, "", tt.tool, string(args)))
			if !slices.Equal(r.reads, tt.reads) {
				t.Errorf("read %q, want %q", r.reads, tt.reads)
			}
		})
	}
	m := &fakeMemory{}
	cat := newCatalog(t, fixture(), chiefOf{fixture(), m, &fakeProposals{}})
	if res := callOf(t, cat, "", "board", `{"limit":3}`); !res.IsError || !strings.Contains(textOfResult(t, res), "limit") {
		t.Errorf("an argument board doesn't take: %+v", res)
	}
	if got := textOfResult(t, callOf(t, cat, Chief, "memory_note", `{"text":"remember the canary"}`)); got != "Kept, as you #7.\n" || len(m.notes) != 1 {
		t.Errorf("the chief's memory_note: %q, kept %+v", got, m.notes)
	}
	for _, c := range []struct{ actor, tool string }{{"", "memory_note"}, {"", "act"}, {"helper", "board"}} {
		if _, err := cat.Call(t.Context(), c.actor, c.tool, json.RawMessage("{}")); !errors.Is(err, ErrNoTool) {
			t.Errorf("%q calling %s: %v, want ErrNoTool", c.actor, c.tool, err)
		}
	}
	if len(m.notes) != 1 {
		t.Errorf("a refused call kept a note: %+v", m.notes)
	}
}

// callOf is cat's answer to actor's call of tool with args.
func callOf(t *testing.T, cat *Catalog, actor, tool, args string) *mcp.CallToolResult {
	t.Helper()
	b, err := cat.Call(t.Context(), actor, tool, json.RawMessage(args))
	if err != nil {
		t.Fatal(err)
	}
	var res mcp.CallToolResult
	if err := json.Unmarshal(b, &res); err != nil {
		t.Fatal(err)
	}
	return &res
}

// stuckReader is the fixture with a daemon whose status never answers.
type stuckReader struct{ *fakeReader }

func (stuckReader) Status(ctx context.Context) (model.Status, error) {
	<-ctx.Done()
	return model.Status{}, ctx.Err()
}

// A call is cut at 25 s, the tool's error saying the daemon didn't answer
// in time, its reads cancelled.
func TestCatalogCallCut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cat := newCatalog(t, stuckReader{fixture()}, chiefOf{fixture(), &fakeMemory{}, &fakeProposals{}})
		start := time.Now()
		res := callOf(t, cat, "", "status", "{}")
		if !res.IsError || !strings.Contains(textOfResult(t, res), "didn't answer in time") || time.Since(start) != callTimeout {
			t.Errorf("after %v: %+v", time.Since(start), res)
		}
	})
}

// The probe a test build of attn adds is in every list and answers.
func TestCatalogProbe(t *testing.T) {
	defer func(was string) { probeTool = was }(probeTool)
	probeTool = "relay_probe"
	cat := newCatalog(t, fixture(), chiefOf{fixture(), &fakeMemory{}, &fakeProposals{}})
	for _, actor := range []string{"", Chief} {
		if l, _ := cat.List(actor); !l.Has("relay_probe") {
			t.Errorf("%q's list has no probe", actor)
		}
	}
	if got := textOfResult(t, callOf(t, cat, "", "relay_probe", "{}")); got != probeAnswer+"\n" {
		t.Errorf("the probe answered %q", got)
	}
}

// A catalog that can't be built, its context ended as its client connects,
// leaves no session of it running.
func TestCatalogBuildFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := NewCatalog(ctx, fixture(), chiefOf{fixture(), &fakeMemory{}, &fakeProposals{}}, Options{Version: "v0.4.0-test", Now: func() time.Time { return now }}); err == nil {
			t.Fatal("a catalog built with its context ended")
		}
	})
}
