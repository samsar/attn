package client_test

import (
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/search/searchtest"
)

func TestSearch(t *testing.T) {
	said := searchtest.New(t)
	said.Say(searchtest.Session(1), "/w", time.Now(), "one", "the zebra & the crossing", "three")
	said.Say(searchtest.Session(2), "/w", time.Now().Add(-time.Hour), "a zebra")
	said.Update()
	n := apitest.NewNode(node.Snapshot{})
	n.SetTranscripts(said.Transcripts())
	c := apitest.Start(t, n, apitest.Options{API: func(o *api.Options) { o.Search = said }}).Client

	found, err := c.Search(t.Context(), "zebra", 1)
	if err != nil || found.Matching != 2 || len(found.Conversations) != 1 || found.Conversations[0].SessionID != searchtest.Session(1) {
		t.Fatalf("found %+v, %v", found, err)
	}
	if f, err := c.Search(t.Context(), "zebra & crossing", 0); err != nil || f.Matching != 1 || f.Search != "zebra & crossing" {
		t.Errorf("words that need escaping: %+v, %v", f, err)
	}
	at := found.Conversations[0].Said[0].Record
	tr, err := c.ConversationTranscript(t.Context(), searchtest.Session(1), model.TranscriptQuery{Session: "ignored", At: at, Limit: 2})
	if err != nil || len(tr.Records) != 2 || tr.Records[1].ID != at || !tr.More {
		t.Errorf("at it: %+v, %v", tr, err)
	}
	if st, err := c.RebuildSearch(t.Context()); err != nil || st.State != model.SearchBuilding {
		t.Errorf("rebuilding: %+v, %v", st, err)
	}
}

// The words searched for are in no error, however the request fails: errors
// are logged.
func TestSearchErrorsLeaveOutTheWords(t *testing.T) {
	garbled := serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := w.Write([]byte("{")); err != nil {
			t.Error(err)
		}
	}))
	hungUp := serve(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	for name, c := range map[string]*client.Client{
		"garbled": garbled, "hung up": hungUp, "no daemon": client.New(filepath.Join(t.TempDir(), "none.sock")),
	} {
		for _, read := range []func() error{
			func() error { _, err := c.Search(t.Context(), "sesame", 0); return err },
			func() error { _, err := c.Archived(t.Context(), "sesame"); return err },
			func() error { _, err := c.Board(t.Context(), "sesame"); return err },
		} {
			err := read()
			if err == nil || strings.Contains(err.Error(), "sesame") {
				t.Errorf("%s: %v", name, err)
			}
			if _, ok := errors.AsType[*net.OpError](err); name == "no daemon" && (!ok || !errors.Is(err, client.ErrDaemonUnreachable)) {
				t.Errorf("no daemon: %v", err)
			}
		}
	}
}
