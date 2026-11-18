package api

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/model"
)

// Client builds: the daemon's own build isn't kept; another is kept with its
// actor and last request and logged once, naming client and actor but never
// a path; it is older when the file now at its path is the daemon's, else
// another build; a malformed header is ignored. GET /v1/status lists them.
func TestClientBuilds(t *testing.T) {
	dir := t.TempDir()
	daemonFile, oldFile := filepath.Join(dir, "bin", "attn"), filepath.Join(dir, "elsewhere", "attn")
	for _, path := range []string{daemonFile, oldFile} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(path), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	daemonExe, err := executable.At(daemonFile)
	if err != nil {
		t.Fatal(err)
	}
	other, err := executable.At(oldFile)
	if err != nil {
		t.Fatal(err)
	}
	own := model.Build{Version: "v2", Commit: "c2", Executable: daemonExe}
	// An older build at the daemon's own path: the file there since replaced by
	// the daemon's.
	older := model.Build{Version: "v1", Commit: "c1", Executable: model.Executable{Path: daemonFile, Device: daemonExe.Device, Inode: daemonExe.Inode + 1}}
	another := model.Build{Version: "v9", Commit: "c9", Executable: other}

	var logBuf bytes.Buffer
	now := testNow
	f := newFixture(t, func(o *Options) {
		o.Build = own
		o.Log = slog.New(slog.NewJSONHandler(&logBuf, nil))
		o.Now = func() time.Time { return now }
	})
	ask := func(agent, actor string, b string) {
		t.Helper()
		h := http.Header{"User-Agent": {agent}}
		if actor != "" {
			h.Set("X-Attn-Actor", actor)
		}
		if b != "" {
			h.Set(model.BuildHeader, b)
		}
		if rec := f.do(t, http.MethodGet, "/v1/views/board", h); rec.Code != http.StatusOK {
			t.Fatalf("GET: %d", rec.Code)
		}
	}
	ask("attn/v2", "", own.Header())
	ask("attn-mcp/v1", "chief", older.Header())
	ask("attn-mcp/v1", "chief", older.Header())
	now = now.Add(time.Minute)
	ask("attn-mcp/v9", "", another.Header())
	for _, junk := range []string{
		"v1 c1 1 2",               // a field short
		"v1 c1 1 2 relative/attn", // a relative path
		"v1 c1 x 2 /opt/attn",     // not a number
		"v 1 c1 1 2 /opt/attn",    // a field too many
		"v1;rm c1 1 2 /opt/attn",  // not git's characters
		"v1 c1 1 2 /opt/" + strings.Repeat("a", model.MaxBuildHeader), // too long
		"v1 c1 1 2 /opt/../attn", // not clean
	} {
		ask("curl/8", "", junk)
	}
	ask("curl/8", "", "")

	want := []model.ClientBuild{
		{Client: "attn-mcp", Version: "v9", LastRequest: now, Older: false},
		{Client: "attn-mcp", Actor: "chief", Version: "v1", LastRequest: testNow, Older: true},
	}
	if kept := f.srv.builds.list(now); fmt.Sprint(kept) != fmt.Sprint(want) {
		t.Errorf("clients kept %+v\nwant %+v", kept, want)
	}
	// The chief's is listed only while a desk runs on another build
	// (TestChiefsOlderMCPListed), and this daemon hosts no desk.
	st := decode[model.Status](t, f.do(t, http.MethodGet, "/v1/status", nil), "application/json")
	if fmt.Sprint(st.Clients) != fmt.Sprint(want[:1]) {
		t.Errorf("clients listed %+v\nwant %+v", st.Clients, want[:1])
	}
	logs := logBuf.String()
	if n := strings.Count(logs, "a client of another build than the daemon's asks it"); n != 2 {
		t.Errorf("logged %d builds, want each of the two once:\n%s", n, logs)
	}
	if !strings.Contains(logs, `"client":"attn-mcp","actor":"chief","version":"v1"`) || strings.Contains(logs, dir) {
		t.Errorf("the log names the client, the actor and the version, never a path:\n%s", logs)
	}

	// The chief's go once its desk reloads; any other an hour after its last
	// request.
	f.srv.builds.forget(chiefActor)
	now = now.Add(clientBuildFor + time.Second)
	if st := decode[model.Status](t, f.do(t, http.MethodGet, "/v1/status", nil), "application/json"); len(st.Clients) != 0 {
		t.Errorf("clients an hour on: %+v, want none", st.Clients)
	}
}

// At most 64 clients are kept, the one with the oldest last request
// forgotten for a new one; only the first 64 builds are logged, then one
// line says no more will be, however many more ask.
func TestClientBuildsBounded(t *testing.T) {
	var logBuf bytes.Buffer
	c := newClientBuilds(model.Build{Version: "own"}, slog.New(slog.NewJSONHandler(&logBuf, nil)))
	const builds = clientBuildsKept + 6
	for round := range 2 {
		for i := range builds {
			b := model.Build{Version: fmt.Sprintf("v%d", i), Commit: "c", Executable: model.Executable{Path: "/opt/attn", Device: 1, Inode: uint64(100 + i)}}
			c.heard(b.Header(), "attn-mcp", "", testNow.Add(time.Duration(round*builds+i)*time.Second))
		}
	}
	logs := logBuf.String()
	if n := strings.Count(logs, "a client of another build than the daemon's asks it"); n != clientBuildsKept {
		t.Errorf("logged %d builds of %d requests, want the first %d", n, 2*builds, clientBuildsKept)
	}
	if n := strings.Count(logs, "it logs no more of them"); n != 1 {
		t.Errorf("said %d times that it logs no more, want once", n)
	}
	got := c.list(testNow.Add(time.Minute))
	if len(got) != clientBuildsKept {
		t.Fatalf("%d clients kept, want %d", len(got), clientBuildsKept)
	}
	for _, cb := range got {
		if cb.Version == "v0" {
			t.Error("the client asked longest ago kept past the bound")
		}
	}
}

// heardSince counts a client acting for an actor on a build not the
// daemon's from a time on, for the hour it is kept: not one heard before
// it, nor one on the daemon's build, and each client and actor apart.
func TestClientBuildsHeardSince(t *testing.T) {
	c := newClientBuilds(v2, slog.New(slog.DiscardHandler))
	c.heard(deskBuild.Header(), "attn-mcp", "chief", testNow)
	c.heard(v2.Header(), "attn-mcp", "chief", testNow.Add(time.Minute))
	c.heard(deskBuild.Header(), "attn", "chief", testNow.Add(time.Minute))
	start, later := testNow.Add(time.Second), testNow.Add(time.Minute)
	for _, h := range []struct {
		name, client, actor string
		since, now          time.Time
		want                bool
	}{
		{"heard as it started", "attn-mcp", "chief", testNow, later, true},
		{"heard before it started, then on the daemon's build", "attn-mcp", "chief", start, later, false},
		{"an hour on", "attn-mcp", "chief", testNow, testNow.Add(time.Hour + time.Second), false},
		{"another client", "attn", "chief", start, later, true},
		{"another actor", "attn-mcp", "", testNow, later, false},
	} {
		if got := c.heardSince(h.client, h.actor, h.since, h.now); got != h.want {
			t.Errorf("%s: heard %v, want %v", h.name, got, h.want)
		}
	}
}
