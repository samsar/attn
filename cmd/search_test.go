package cmd

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/search/searchtest"
	"github.com/samsar/attn/internal/state"
)

// searchAPI serves an agent marked done, over an index of four conversations: the
// archived agent's, one of nobody's, one of nobody's that Claude has deleted, and one
// on a host.
func searchAPI(t *testing.T) (*apitest.Server, *searchtest.Index) {
	t.Helper()
	said := searchtest.New(t)
	runs := boardRuns()[:1]
	runs[0].Conversation.SessionID = searchtest.Session(1)
	s := apitest.Start(t, apitest.NewNode(node.Snapshot{Runs: runs, Health: healthy}), apitest.Options{
		Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow }, API: func(o *api.Options) { o.Search = said },
	})
	t.Setenv("ATTN_HOME", s.Home)
	if _, err := s.Client.Act(t.Context(), state.AgentID("local", "pid:1:1"), model.ActionDone, model.ActionRequest{}, "k-1"); err != nil {
		t.Fatal(err)
	}
	said.Say(searchtest.Session(1), "/w/atlas", cliNow.Add(-2*time.Hour), "why does the refresh race?", "The token refresh runs twice.", "refresh it once then")
	said.Report(searchtest.Session(1), "a0b1c2d3e4f500001", "The refresh is called from two places.")
	said.Say(searchtest.Session(2), "/w/my notes", cliNow.Add(-3*24*time.Hour), "write up the token refresh")
	said.Title(searchtest.Session(2), "Refresh notes")
	said.Say(searchtest.Session(3), "/w/old", cliNow.Add(-40*24*time.Hour), "an old refresh")
	said.AddHost("devbox").Say(searchtest.Session(4), "/home/you/atlas", cliNow.Add(-4*24*time.Hour), "refresh the box")
	said.Update()
	said.Delete(searchtest.Session(3))
	said.Update()
	return s, said
}

func TestSearch(t *testing.T) {
	_, said := searchAPI(t)
	c := &testCLI{t: t}
	if code := c.run("search", "refresh"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	golden(t, "search.golden", c.stdout.String())

	c = &testCLI{t: t, term: true}
	if code := c.run("search", "token", "refresh"); code != 0 || !strings.Contains(c.stdout.String(), "The \x1b[1mtoken\x1b[22m \x1b[1mrefresh\x1b[22m runs twice.") {
		t.Errorf("on a terminal: exit %d, %q", code, c.stdout.String())
	}
	c = &testCLI{t: t}
	if code := c.run("search", "nonesuch"); code != 0 || c.stdout.String() != "no conversation has a message with \"nonesuch\"\n" {
		t.Errorf("nothing found: exit %d, %q", code, c.stdout.String())
	}
	c = &testCLI{t: t}
	var found model.Found
	if code := c.run("search", "--json", "old"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	} else if err := json.Unmarshal(c.stdout.Bytes(), &found); err != nil || found.Matching != 1 || found.Conversations[0].Source != model.SaidInIndex {
		t.Errorf("--json: %+v, %v", found, err)
	}

	said.Setting = model.SearchOff
	said.Update()
	c = &testCLI{t: t}
	if code := c.run("search", "refresh"); code != 1 || !strings.Contains(c.stderr.String(), "config.yaml says search: off") {
		t.Errorf("off: exit %d, %q", code, c.stderr.String())
	}
}

func TestSearchUsage(t *testing.T) {
	startAPI(t, nil, healthy)
	for _, args := range [][]string{{"search"}, {"search", " "}, {"search", "--rebuild", "x"}, {"search", "--rebuild", "--json"}, {"search", "--yes", "x"}} {
		c := &testCLI{t: t}
		if code := c.run(args...); code != exitUsage || c.ensured != 0 {
			t.Errorf("%q: exit %d, daemon ensured %d times", args, code, c.ensured)
		}
	}
}

// Rebuilding says what is lost and asks, then builds again what there is.
func TestSearchRebuild(t *testing.T) {
	_, said := searchAPI(t)
	c := &testCLI{t: t}
	if code := c.run("search", "--rebuild"); code != 1 || !strings.Contains(c.stderr.String(), "pass --yes") {
		t.Errorf("with no terminal: exit %d, %q", code, c.stderr.String())
	}
	c = &testCLI{t: t, term: true, stdin: "n\n"}
	if code := c.run("search", "--rebuild"); code == 0 || !strings.Contains(c.stdout.String(), "what was said in 1 conversation, which has no transcript or copy left, is lost, and so are subagents' reports in those attn has only a copy of; what was said on a host is read again once attn is connected to it") {
		t.Errorf("declined: exit %d, %q", code, c.stdout.String())
	}
	if st := said.Status(); st.Conversations != 4 {
		t.Errorf("declined, and still: %+v", st)
	}
	c = &testCLI{t: t}
	if code := c.run("search", "--rebuild", "--yes"); code != 0 || !strings.Contains(c.stdout.String(), "in the background") {
		t.Errorf("exit %d, %q %q", code, c.stdout.String(), c.stderr.String())
	}
	said.Update()
	if st := said.Status(); st.Conversations != 3 || st.Alone != 0 {
		t.Errorf("rebuilt: %+v", st)
	}
}

// An archived agent found by what was said comes with the line; one whose
// title matches without it.
func TestAgentsArchivedFindsWhatWasSaid(t *testing.T) {
	_, said := searchAPI(t)
	c := &testCLI{t: t}
	if code := c.run("agents", "--archived", "--search", "twice"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	if out := c.stdout.String(); !strings.Contains(out, "1 of 1 off the board match \"twice\"") || !strings.Contains(out, "\n    claude: The token refresh runs twice.\n") {
		t.Errorf("by what was said:\n%s", out)
	}
	c = &testCLI{t: t}
	if code := c.run("agents", "--archived", "--search", "token"); code != 0 || strings.Contains(c.stdout.String(), "claude:") {
		t.Errorf("by its title: exit %d\n%s", code, c.stdout.String())
	}
	said.Setting = model.SearchOff
	said.Update()
	for _, mode := range [][]string{nil, {"--plain"}, {"--json"}} {
		c = &testCLI{t: t}
		out := &c.stdout
		if mode != nil {
			out = &c.stderr
		}
		if code := c.run(append([]string{"agents", "--archived", "--search", "token"}, mode...)...); code != 0 || !strings.Contains(out.String(), "conversations aren't searched: config.yaml says search: off") {
			t.Errorf("%v with search: off: exit %d, %q", mode, code, out.String())
		}
	}
}

// A line said between two agents moves neither's columns.
func TestPrintArchivedSaid(t *testing.T) {
	agent := func(id, title, folder string) model.Agent {
		return model.Agent{
			ID: id, Title: title, Folder: folder, Activity: model.ActivityEnded, Display: model.Display{Glyph: "✓"},
			Left: &model.Left{How: model.LeftMarkedDone, At: cliNow.Add(-time.Hour)},
		}
	}
	var out bytes.Buffer
	err := printArchived(&out, model.Archived{
		Search: "comma", Total: 9, Matching: 3,
		Agents: []model.Agent{agent("a", "commas", "atlas"), agent("b", "a much longer title", "quill"), agent("c", "comma splice", "a-long-folder")},
		Said:   map[string]model.SaidLine{"b": {Kind: model.RecordText, Line: "a trailing comma"}},
	}, model.Status{Trust: model.Trust{Level: model.TrustOK, Summary: "all is well"}}, cliNow, false)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "agents_archived_said.golden", out.String())
}

func TestSearchFinding(t *testing.T) {
	usual := model.SearchStatus{State: model.SearchReady, Conversations: 133, Messages: 6500, Bytes: 11_000_000, UpdatedAt: cliNow.Add(-2 * time.Second)}
	for _, tt := range []struct {
		name string
		edit func(*model.SearchStatus)
		v    verdict
		want string
	}{
		{"usual", func(*model.SearchStatus) {}, pass, "133 conversations, 11 MB · up to date 2s ago"},
		{"deleted ones", func(s *model.SearchStatus) { s.Alone = 2 }, pass, "133 conversations, 11 MB · up to date 2s ago; 2 conversations only the index still has, which attn search --rebuild would lose"},
		{"unreadable ones", func(s *model.SearchStatus) { s.Unread = 1 }, warn, "133 conversations, 11 MB · up to date 2s ago; it couldn't read 1 transcript, and tries again"},
		{"stuck", func(s *model.SearchStatus) { s.UpdatedAt = cliNow.Add(-time.Hour) }, warn, "133 conversations, 11 MB · up to date 1h ago"},
		{"building", func(s *model.SearchStatus) { s.State, s.UpdatedAt = model.SearchBuilding, time.Time{} }, pass, "133 conversations, 11 MB · still reading the transcripts"},
		{"taking in nothing", func(s *model.SearchStatus) { s.State, s.Why = model.SearchBuilding, "attn can't read it" }, warn,
			"133 conversations, 11 MB · still reading the transcripts; attn can't read it"},
		{"hosts", func(s *model.SearchStatus) {
			s.Hosts = []model.SearchHost{{Host: "devbox", State: model.SearchReady}, {Host: "old", State: model.SearchFailed, Why: "its attn is too old to give what was said there"}}
		}, pass, "133 conversations, 11 MB · up to date 2s ago · what is said on old isn't searched: its attn is too old to give what was said there"},
		{"off", func(s *model.SearchStatus) { *s = model.SearchStatus{State: model.SearchTurnedOff} }, pass, "conversations aren't searched: config.yaml says search: off"},
		{"failed", func(s *model.SearchStatus) {
			*s = model.SearchStatus{State: model.SearchFailed, Why: "the disk is full"}
		}, warn, "conversations aren't searched: the disk is full"},
	} {
		s := usual
		tt.edit(&s)
		if got := checkSearch(model.Status{Search: &s}, true, cliNow); got != (finding{verdict: tt.v, topic: searchTopic, text: tt.want}) {
			t.Errorf("%s: %+v", tt.name, got)
		}
	}
	if got := checkSearch(model.Status{}, false, cliNow); got.verdict != pass {
		t.Errorf("with no daemon: %+v", got)
	}
}
