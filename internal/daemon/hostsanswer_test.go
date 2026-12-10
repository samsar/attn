package daemon

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/version"
)

// GET /v1/hosts answers this Mac, an ssh host and an exec host byte for
// byte as attn did before hosts could name a provider: testdata/hosts.json
// was recorded from that build and is never rewritten. Only what differs by
// machine and build is filled in: the system, the build, and the time the
// daemon started.
func TestTheHostsAnswerIsUnchanged(t *testing.T) {
	h := shortHome(t)
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(t.TempDir(), "attn")
	if err := os.WriteFile(exe, []byte("attn\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.Config(), []byte("hosts:\n  vm:\n    ssh: dev@vm.example\n  lab:\n    exec: [/usr/bin/false]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var (
		held    []model.Host
		started time.Time
	)
	// Inside the bubble every host is held at one instant.
	synctest.Test(t, func(t *testing.T) {
		started = time.Now()
		_, hosts, _, err := withHosts(t.Context(), newGatedNode(), Options{Home: h, Executable: model.Executable{Path: exe}}, followed(nil), started,
			slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		held = hosts.Hosts()
	})
	s := apitest.Start(t, apitest.NewNode(node.Snapshot{}), apitest.Options{API: func(o *api.Options) { o.Hosts = servedHosts(held) }})
	rec := httptest.NewRecorder()
	s.API.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/hosts", nil))

	recorded, err := os.ReadFile(filepath.Join("testdata", "hosts.json"))
	if err != nil {
		t.Fatal(err)
	}
	since, err := json.Marshal(started)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.NewReplacer("{{os}}", runtime.GOOS, "{{arch}}", runtime.GOARCH, "{{version}}", version.Version, "{{commit}}", version.Commit,
		`"{{since}}"`, string(since)).Replace(string(recorded))
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Errorf("GET /v1/hosts: %d\n%s\nwant\n%s", rec.Code, rec.Body, want)
	}
}

// servedHosts serves hosts as a fleet would.
type servedHosts []model.Host

func (servedHosts) For(string) (node.Node, bool) { return nil, false }

func (h servedHosts) Hosts() []model.Host { return h }
