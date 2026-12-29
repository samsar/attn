package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/search"
	"github.com/samsar/attn/internal/search/searchtest"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// searchFixture serves agents and the conversations of said, whose index is
// brought up to date as said's Update is called.
type searchFixture struct {
	*fixture
	said *searchtest.Index
}

func newSearchFixture(t *testing.T, runs ...node.Run) *searchFixture {
	t.Helper()
	said := searchtest.New(t)
	f := &searchFixture{said: said, fixture: newFixture(t, func(o *Options) { o.Search = said }, runs...)}
	f.node.mu.Lock()
	f.node.transcripts = said.Transcripts()
	f.node.mu.Unlock()
	return f
}

func (f *searchFixture) say(session string, texts ...string) {
	f.said.Say(session, "/w", testNow, texts...)
}

func searchPath(q string) string { return "/v1/search?" + url.Values{"q": {q}}.Encode() }

// A search answers each conversation with the agent it is of, on the board or
// off it, or how to resume one attn never knew; and what it finds opens at the
// message, in the agent's transcript or the conversation's own.
func TestSearch(t *testing.T) {
	known, gone := testRun("pid:1:1", model.ActivityRunning, ""), testRun("pid:2:2", model.ActivityNeedsYou, model.BecauseTurnDone)
	gone.Conversation.SessionID = searchtest.Session(2)
	f := newSearchFixture(t, known, gone)
	f.post(t, "pid:2:2", "done", "k-1", "")
	many := make([]string, 40)
	for i := range many {
		many[i] = fmt.Sprintf("filler %d", i)
	}
	many[20] = "the zebra crossing"
	f.say(known.Conversation.SessionID, many...)
	f.say(gone.Conversation.SessionID, "a zebra in the parser")
	f.say(searchtest.Session(77), "zebra stripes", "no more")
	f.said.Update()

	found := decode[model.Found](t, f.do(t, http.MethodGet, searchPath("ZEBRA"), nil), "application/json")
	if found.Matching != 3 || len(found.Conversations) != 3 || found.State != model.SearchReady || found.Note != "" || found.Search != "ZEBRA" {
		t.Fatalf("found %+v", found)
	}
	by := map[string]model.FoundConversation{}
	for _, c := range found.Conversations {
		by[c.SessionID] = c
	}
	agent := state.AgentID("local", "pid:1:1")
	if c := by[known.Conversation.SessionID]; c.Agent != agent || !c.OnBoard || !c.Current || c.Folder != "w" || c.Cwd != "/w" || c.AgentTitle == "" || c.Resume != nil || c.Matches != 1 || c.Said[0].Line != "the zebra crossing" ||
		!slices.Equal(c.Said[0].Marks, [][2]int{{4, 9}}) {
		t.Errorf("the board's: %+v", c)
	}
	if c := by[gone.Conversation.SessionID]; c.Agent != state.AgentID("local", "pid:2:2") || c.OnBoard {
		t.Errorf("Archived's: %+v", c)
	}
	unknown := by[searchtest.Session(77)]
	if unknown.Agent != "" || unknown.Source != model.SaidInTranscript || !strings.Contains(strings.Join(unknown.Resume, "\n"), "claude --resume "+searchtest.Session(77)) {
		t.Errorf("nobody's: %+v", unknown)
	}

	at := by[known.Conversation.SessionID].Said[0].Record
	tr := decode[model.Transcript](t, f.do(t, http.MethodGet, "/v1/agents/"+agent+"/transcript?limit=10&session="+known.Conversation.SessionID+"&at="+at, nil), "application/json")
	i := slices.IndexFunc(tr.Records, func(r model.Record) bool { return r.ID == at })
	if i != 5 || tr.Records[i].Text != "the zebra crossing" || len(tr.Records) != 10 || !tr.More || tr.Start == "" || tr.Agent != agent {
		t.Errorf("at the message: it is record %d of %d, more %v, start %q", i, len(tr.Records), tr.More, tr.Start)
	}
	own := "/v1/conversations/" + searchtest.Session(77) + "/transcript"
	tr = decode[model.Transcript](t, f.do(t, http.MethodGet, own+"?at="+unknown.Said[0].Record, nil), "application/json")
	if len(tr.Records) != 2 || tr.Records[0].Text != "zebra stripes" || tr.More || tr.Agent != "" || tr.SessionID != searchtest.Session(77) {
		t.Errorf("nobody's transcript: %+v", tr)
	}
	for path, want := range map[string]int{
		"/v1/conversations/" + searchtest.Session(78) + "/transcript": http.StatusNotFound,
		own + "?at=x":                http.StatusBadRequest,
		own + "?at=1.0&before=a.1":   http.StatusBadRequest,
		searchPath("x") + "&limit=0": http.StatusBadRequest,
	} {
		if rec := f.do(t, http.MethodGet, path, nil); rec.Code != want {
			t.Errorf("%s: %d, want %d", path, rec.Code, want)
		}
	}
	if none := f.do(t, http.MethodGet, searchPath("NEAR( *"), nil); none.Code != http.StatusOK {
		t.Errorf("FTS5's own syntax: %d %s", none.Code, none.Body)
	}
	if strings.Contains(strings.ToLower(f.log.String()), "zebra") {
		t.Errorf("the log holds what was searched for:\n%s", f.log)
	}
}

// A conversation Claude deleted opens at the message as the index kept it, its
// pages read on from there, and a plain read of it is still missing.
func TestTranscriptFromTheIndex(t *testing.T) {
	run := testRun("pid:1:1", model.ActivityRunning, "")
	f := newSearchFixture(t, run)
	session := run.Conversation.SessionID
	texts := make([]string, 9)
	for i := range texts {
		texts[i] = fmt.Sprintf("word%d", i)
	}
	texts[8] = strings.Repeat("long ", 2000)
	f.say(session, texts...)
	f.said.Update()
	found := decode[model.Found](t, f.do(t, http.MethodGet, searchPath("word4"), nil), "application/json")
	at := found.Conversations[0].Said[0].Record
	f.said.Delete(session)
	f.said.Update()
	found = decode[model.Found](t, f.do(t, http.MethodGet, searchPath("word4"), nil), "application/json")
	if c := found.Conversations[0]; c.Source != model.SaidInIndex || c.Resume != nil {
		t.Errorf("deleted: %+v", c)
	}
	words := func(tr model.Transcript) string {
		out := make([]string, len(tr.Records))
		for i, r := range tr.Records {
			out[i] = r.Text
		}
		return strings.Join(out, " ")
	}
	for _, path := range []string{"/v1/agents/" + state.AgentID("local", "pid:1:1") + "/transcript?", "/v1/conversations/" + session + "/transcript?"} {
		read := func(q string) model.Transcript {
			return decode[model.Transcript](t, f.do(t, http.MethodGet, path+q, nil), "application/json")
		}
		mid := read("limit=4&at=" + at)
		if words(mid) != "word2 word3 word4 word5" || !mid.Indexed || !mid.More || mid.Missing {
			t.Errorf("around it: %q, %+v", words(mid), mid)
		}
		if tr := read("before=" + mid.Start); words(tr) != "word0 word1" || tr.Start != "" || !tr.Indexed {
			t.Errorf("before: %q, start %q", words(tr), tr.Start)
		}
		end := read("after=" + mid.End)
		if last := end.Records[len(end.Records)-1]; len(end.Records) != 3 || end.More || !last.Cut || utf8.RuneCountInString(last.Text) > indexedRunes+1 {
			t.Errorf("after: %d records, more %v, the long one %d bytes", len(end.Records), end.More, len(last.Text))
		}
		if tr := read("after=" + end.End); len(tr.Records) != 0 || tr.End != end.End || tr.More {
			t.Errorf("at the end: %+v", tr)
		}
		if tr := read(""); !tr.Missing || tr.Indexed {
			t.Errorf("a plain read: %+v", tr)
		}
		for _, q := range []string{"before=index:x", "after=index:0", "before=index:-1", "after=index:"} {
			if res := f.do(t, http.MethodGet, path+q, nil); res.Code != http.StatusBadRequest {
				t.Errorf("%s: %d, want 400", q, res.Code)
			}
		}
	}
}

// apart is a host's node that stopped answering.
type apart struct{}

func (apart) Read(context.Context, node.TranscriptQuery) (model.Transcript, error) {
	return model.Transcript{}, fmt.Errorf("box went: %w", node.ErrNotAnswering)
}

func (apart) Search(context.Context, node.SearchQuery) (model.Matches, error) {
	return model.Matches{}, fmt.Errorf("box went: %w", node.ErrNotAnswering)
}

// hostSearch serves a search of this machine's conversations and of those on box,
// whose node reads them, with an agent on each.
type hostSearch struct {
	*fixture
	said   *searchtest.Index
	far    *searchtest.Host
	box    *fakeNode
	theirs node.Run
}

func newHostSearch(t *testing.T) *hostSearch {
	t.Helper()
	f := &hostSearch{said: searchtest.New(t), box: newFakeNode(), theirs: onHost("box", "pid:1:1")}
	f.far = f.said.AddHost("box")
	f.box.transcripts = f.far.Transcripts()
	f.fixture = newFixture(t, func(o *Options) {
		o.Search, o.Hosts = f.said, testFleet{local: o.Node, box: f.box}
		o.State = newTestState(t, sqlitetest.Open(t), func(so *state.Options) { so.Hosts = true })
		answeringHosts(o, "box")
	}, f.theirs)
	return f
}

// What was said on a host is found naming it, with its agent where it has one, and
// opens there at the message; while the host isn't answering, as the index has it,
// which says so. A conversation of this machine's isn't the host's of the same id.
func TestSearchOnAHost(t *testing.T) {
	f := newHostSearch(t)
	session, nobodys := f.theirs.Conversation.SessionID, searchtest.Session(9)
	f.said.Say(session, "/w", testNow, "the zebra here")
	f.far.Say(session, "/w", testNow, "no", "the zebra there", "so")
	f.far.Say(nobodys, "/w", testNow, "a zebra alone")
	f.said.Update()

	found := decode[model.Found](t, f.do(t, http.MethodGet, searchPath("zebra"), nil), "application/json")
	by := map[store.ConversationKey]model.FoundConversation{}
	for _, c := range found.Conversations {
		by[store.ConversationKey{Host: c.Host, Session: c.SessionID}] = c
	}
	agent := state.AgentID("box", f.theirs.Key)
	agents, alone := by[store.ConversationKey{Host: "box", Session: session}], by[store.ConversationKey{Host: "box", Session: nobodys}]
	if len(by) != 3 || agents.Agent != agent || !agents.OnBoard || alone.Agent != "" || alone.Resume != nil || by[store.ConversationKey{Session: session}].Agent != "" {
		t.Fatalf("found %+v", found.Conversations)
	}

	ofAgent, own := "/v1/agents/"+agent+"/transcript?", "/v1/conversations/"+nobodys+"/transcript?host=box&"
	read := func(path string) model.Transcript {
		t.Helper()
		return decode[model.Transcript](t, f.do(t, http.MethodGet, path, nil), "application/json")
	}
	matches := func(path string) model.Matches {
		t.Helper()
		return decode[model.Matches](t, f.do(t, http.MethodGet, strings.Replace(path, "/transcript?", "/transcript/matches?q=zebra&", 1), nil), "application/json")
	}
	if tr := read(ofAgent + "at=" + agents.Said[0].Record); len(tr.Records) != 3 || tr.Indexed || tr.Apart != "" {
		t.Errorf("the agent's: %+v", tr)
	}
	if tr := read(own + "at=" + alone.Said[0].Record); len(tr.Records) != 1 || tr.Records[0].Text != "a zebra alone" || tr.Indexed {
		t.Errorf("nobody's: %+v", tr)
	}
	if m := matches(own); m.Total != 1 || m.Indexed {
		t.Errorf("a search of nobody's: %+v", m)
	}

	f.box.transcripts = apart{}
	kept := read(ofAgent + "limit=2&at=" + agents.Said[0].Record)
	if len(kept.Records) != 2 || !kept.Indexed || kept.Apart != "box" || kept.Records[1].Text != "the zebra there" {
		t.Errorf("the agent's, apart: %+v", kept)
	}
	if tr := read(ofAgent + "after=" + kept.End); len(tr.Records) != 1 || tr.Apart != "box" {
		t.Errorf("on from there: %+v", tr)
	}
	if tr := read(own + "at=" + alone.Said[0].Record); len(tr.Records) != 1 || tr.Apart != "box" {
		t.Errorf("nobody's, apart: %+v", tr)
	}
	for _, path := range []string{ofAgent, own} {
		if m := matches(path); m.Total != 1 || !m.Indexed {
			t.Errorf("a search, apart: %+v", m)
		}
		if rec := f.do(t, http.MethodGet, path, nil); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("a plain read, apart: %d", rec.Code)
		}
	}
	for _, path := range []string{"/v1/conversations/" + nobodys + "/transcript", "/v1/conversations/" + nobodys + "/transcript?host=gone"} {
		if rec := f.do(t, http.MethodGet, path, nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
}

// Archived finds an agent by what was said, with the line; without the index it
// finds as before and says why, and a search answers that.
func TestArchivedSearchesWhatWasSaid(t *testing.T) {
	one, two := testRun("pid:1:1", model.ActivityNeedsYou, model.BecauseTurnDone), testRun("pid:2:2", model.ActivityNeedsYou, model.BecauseTurnDone)
	two.Conversation.SessionID = searchtest.Session(2)
	f := newSearchFixture(t, one, two)
	f.post(t, "pid:1:1", "done", "k-1", "")
	f.post(t, "pid:2:2", "done", "k-2", "")
	f.say(one.Conversation.SessionID, "the zebra crossing")
	archived := func(q string) model.Archived {
		t.Helper()
		return decode[model.Archived](t, f.do(t, http.MethodGet, "/v1/views/archived?search="+q, nil), "application/json")
	}
	if v := archived("zebra"); v.Matching != 0 || !strings.Contains(v.Note, "still reading") {
		t.Errorf("before the index is built: %+v", v)
	}
	f.said.Update()
	id := state.AgentID("local", "pid:1:1")
	if v := archived("zebra"); v.Matching != 1 || v.Agents[0].ID != id || v.Said[id].Line != "the zebra crossing" || v.Said[id].Session != one.Conversation.SessionID || v.Note != "" {
		t.Errorf("%+v", v)
	}
	if v := archived("projects"); v.Matching != 2 || v.Said != nil {
		t.Errorf("by its folder: %+v", v)
	}
	if v := archived(""); v.Matching != 2 || v.Note != "" {
		t.Errorf("without a search: %+v", v)
	}
	if st := decode[model.Status](t, f.do(t, http.MethodGet, "/v1/status", nil), "application/json"); st.Search == nil || st.Search.Conversations != 1 || st.Search.State != model.SearchReady {
		t.Errorf("the status: %+v", st.Search)
	}
	if st := decode[model.SearchStatus](t, f.do(t, http.MethodPost, "/v1/search/rebuild", nil), "application/json"); st.State != model.SearchBuilding {
		t.Errorf("rebuilding: %+v", st)
	}

	f.said.Setting = model.SearchOff
	f.said.Update()
	if v := archived("zebra"); v.Matching != 0 || !strings.Contains(v.Note, "search: off") {
		t.Errorf("off: %+v", v)
	}
	if v := archived("projects"); v.Matching != 2 {
		t.Errorf("off, by its folder: %+v", v)
	}
	for method, path := range map[string]string{http.MethodGet: searchPath("zebra"), http.MethodPost: "/v1/search/rebuild"} {
		rec := f.do(t, method, path, nil)
		if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusConflict || p.Type != problemSearchOff {
			t.Errorf("%s while off: %d %+v", path, rec.Code, p)
		}
	}
}

// slowSearch is an index that finds nothing in time.
type slowSearch struct{ Search }

func (slowSearch) Status() model.SearchStatus { return model.SearchStatus{State: model.SearchReady} }
func (slowSearch) Best(context.Context, string) (map[store.ConversationKey]search.Hit, error) {
	return nil, search.ErrTookTooLong
}
func (slowSearch) Find(context.Context, string, int) (model.Found, error) {
	return model.Found{}, search.ErrTookTooLong
}

type brokenSearch struct{ slowSearch }

func (brokenSearch) Find(context.Context, string, int) (model.Found, error) {
	return model.Found{}, errors.New("disk I/O error")
}

// A search given up on says so, one that fails is an error, and Archived
// answers without either, as a daemon with no index does.
func TestSearchThatFails(t *testing.T) {
	for _, tt := range []struct {
		name   string
		search Search
		code   int
		note   string
	}{
		{"too slow", slowSearch{}, http.StatusServiceUnavailable, "took too long"},
		{"broken", brokenSearch{}, http.StatusInternalServerError, "took too long"},
		{"none", nil, http.StatusServiceUnavailable, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, func(o *Options) { o.Search = tt.search }, testRun("pid:1:1", model.ActivityNeedsYou, model.BecauseTurnDone))
			f.post(t, "pid:1:1", "done", "k-1", "")
			if rec := f.do(t, http.MethodGet, searchPath("zebra"), nil); rec.Code != tt.code {
				t.Errorf("a search: %d %s", rec.Code, rec.Body)
			}
			v := decode[model.Archived](t, f.do(t, http.MethodGet, "/v1/views/archived?search=projects", nil), "application/json")
			if v.Matching != 1 || !strings.Contains(v.Note, tt.note) || (v.Note == "") != (tt.note == "") {
				t.Errorf("Archived: %+v", v)
			}
		})
	}
}

// searchExchanges are the search's own, for the spec: what it finds in each
// place a conversation can be, its transcripts, and its refusals.
func searchExchanges(t *testing.T) []exchange {
	t.Helper()
	board, left := testRun("pid:1:1", model.ActivityRunning, ""), testRun("pid:2:2", model.ActivityNeedsYou, model.BecauseTurnDone)
	left.Conversation.SessionID = searchtest.Session(2)
	f := newSearchFixture(t, board, left)
	f.post(t, "pid:2:2", "done", "k-1", "")
	f.say(searchtest.Session(1), "the zebra crossing", "then", "more")
	f.say(searchtest.Session(2), "a zebra in the parser", "then", "more")
	f.say(searchtest.Session(3), "zebra stripes", "then", "more")
	f.said.Report(searchtest.Session(3), "a0b1c2d3e4f500001", "the zebra survey")
	f.said.Update()

	var out []exchange
	record := func(method, path string, rec *httptest.ResponseRecorder) {
		out = append(out, exchange{method, path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()})
	}
	get := func(path string) *httptest.ResponseRecorder {
		rec := f.do(t, http.MethodGet, path, nil)
		record(http.MethodGet, path, rec)
		return rec
	}
	get("/v1/status")
	get("/v1/views/archived?search=zebra")
	get(searchPath("zebra") + "&limit=0") // 400
	found := decode[model.Found](t, get(searchPath("zebra")), "application/json")
	at := map[string]string{}
	for _, c := range found.Conversations {
		at[c.SessionID] = c.Said[len(c.Said)-1].Record
	}
	agent := "/v1/agents/" + state.AgentID("local", "pid:2:2") + "/transcript"
	own := "/v1/conversations/" + searchtest.Session(3) + "/transcript"
	get(agent + "?limit=1&at=0.0")
	get(own + "?limit=1&at=0.0")
	get(own + "?item=a0b1c2d3e4f500001")
	get(own + "/matches?q=zebra")
	get(own + "/matches?q=zebra&item=a0b1c2d3e4f500001")
	get("/v1/conversations/" + searchtest.Session(9) + "/transcript/matches?q=zebra") // 404
	get(own + "?at=x")                                                                // 400
	get("/v1/conversations/" + searchtest.Session(9) + "/transcript")                 // 404
	for _, n := range []int{2, 3} {
		f.said.Delete(searchtest.Session(n))
	}
	f.said.Update()
	get("/v1/status")
	get(searchPath("zebra"))
	get(agent + "?limit=1&at=0.0")
	get(own + "?limit=1&at=0.0")
	get(own + "/matches?q=zebra")
	// config.yaml unread: the index answers with what it has, saying why.
	f.said.Setting = ""
	f.said.Update()
	get("/v1/status")
	get(searchPath("zebra"))
	f.said.Setting = model.SearchOn
	f.said.Update()
	record(http.MethodPost, "/v1/search/rebuild", f.do(t, http.MethodPost, "/v1/search/rebuild", nil))
	get("/v1/views/archived?search=zebra") // its note
	get(searchPath("zebra"))

	f.said.Setting = model.SearchOff
	f.said.Update()
	get(searchPath("zebra"))                                                                           // 409
	get(own)                                                                                           // 409
	get(own + "/matches?q=zebra")                                                                      // 409
	record(http.MethodPost, "/v1/search/rebuild", f.do(t, http.MethodPost, "/v1/search/rebuild", nil)) // 409

	none := newFixture(t, nil)
	for _, path := range []string{searchPath("zebra"), own} {
		record(http.MethodGet, path, none.do(t, http.MethodGet, path, nil)) // 503
	}
	record(http.MethodPost, "/v1/search/rebuild", none.do(t, http.MethodPost, "/v1/search/rebuild", nil)) // 503
	broken := newSearchFixture(t)
	broken.say(searchtest.Session(1), "unread")
	if err := os.Chmod(broken.said.Transcript(searchtest.Session(1)), 0); err != nil {
		t.Fatal(err)
	}
	broken.said.Update()
	record(http.MethodGet, "/v1/status", broken.do(t, http.MethodGet, "/v1/status", nil))

	hosts := newHostSearch(t)
	hosts.said.AddHost("asleep").Away = true
	hosts.far.Say(searchtest.Session(9), "/w", testNow, "a zebra alone")
	hosts.said.Update()
	hosts.box.transcripts = apart{}
	for _, path := range []string{"/v1/status", searchPath("zebra"), "/v1/conversations/" + searchtest.Session(9) + "/transcript?host=box&at=0.0"} {
		record(http.MethodGet, path, hosts.do(t, http.MethodGet, path, nil))
	}
	return out
}
