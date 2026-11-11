package api

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/safefile"
)

var jsonHeader = http.Header{"Content-Type": {"application/json"}}

func keyOf(m model.KeyMap, name string) string {
	b, _ := m.Binding(name)
	return strings.Join(b.Keys, " ")
}

// GET /v1/keys is the keys in use, with the reserved ones and their file;
// PATCH writes a change, answers the resulting keys and is news to the watch
// streams; /v1/actions and /v1/status agree.
func TestKeys(t *testing.T) {
	f := newFixture(t, nil, testRun("pid:1:1", model.ActivityRunning, ""))
	m := decode[model.KeyMap](t, f.do(t, http.MethodGet, "/v1/keys", nil), "application/json")
	if keyOf(m, keys.Archived) != "a" || len(m.Reserved) != 2 || m.Config.Path != f.config || m.Config.Exists {
		t.Fatalf("keys %+v", m.Config)
	}
	seq := f.srv.opts.State.Seq()
	rec := f.send(t, http.MethodPatch, "/v1/keys", jsonHeader, `{"set":{"done":["Z","ctrl+d"],"drop":[]}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH: %d %s", rec.Code, rec.Body)
	}
	m = decode[model.KeyMap](t, rec, "application/json")
	if keyOf(m, model.ActionDone) != "Z ctrl+d" || keyOf(m, model.ActionDrop) != "" || m.Config.Yours != 2 {
		t.Errorf("after: %+v", m)
	}
	if got := f.srv.opts.State.Seq(); got <= seq || f.srv.hub.seq != got {
		t.Errorf("seq %d, then %d, published %d", seq, got, f.srv.hub.seq)
	}
	b, err := os.ReadFile(f.config)
	if err != nil || string(b) != "keys:\n  done: [Z, ctrl+d]\n  drop: []\n" {
		t.Errorf("config.yaml: %v\n%s", err, b)
	}

	actions := decode[model.ActionList](t, f.do(t, http.MethodGet, "/v1/actions", nil), "application/json")
	byName := map[string]string{}
	for _, a := range actions.Actions {
		byName[a.Name] = a.Key
	}
	if byName[model.ActionDone] != "Z" || byName[model.ActionDrop] != "" || byName[model.ActionSeen] != "" || byName[model.ActionPark] != "p" {
		t.Errorf("the registry's keys: %v", byName)
	}
	if st := decode[model.Status](t, f.do(t, http.MethodGet, "/v1/status", nil), "application/json"); st.Config.Yours != 2 || !st.Config.Exists {
		t.Errorf("status config %+v", st.Config)
	}
}

// GET /v1/keys serves the mouse setting from config.yaml, wheel by default;
// a rebinding keeps it, in the file and in the answer.
func TestKeysServeTheMouse(t *testing.T) {
	f := newFixture(t, nil)
	if m := decode[model.KeyMap](t, f.do(t, http.MethodGet, "/v1/keys", nil), "application/json"); m.Mouse != model.MouseWheel {
		t.Errorf("without a file, the mouse is %q", m.Mouse)
	}
	if err := os.WriteFile(f.config, []byte("mouse: on\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.srv.opts.Keys.(*config.Keys).Reload()
	if m := decode[model.KeyMap](t, f.do(t, http.MethodGet, "/v1/keys", nil), "application/json"); m.Mouse != model.MouseOn {
		t.Errorf("with mouse: on, the mouse is %q", m.Mouse)
	}
	rec := f.send(t, http.MethodPatch, "/v1/keys", jsonHeader, `{"set":{"archived":["A"]}}`)
	if m := decode[model.KeyMap](t, rec, "application/json"); m.Mouse != model.MouseOn {
		t.Errorf("after a rebinding, the mouse is %q", m.Mouse)
	}
	if b, err := os.ReadFile(f.config); err != nil || string(b) != "mouse: on\nkeys:\n  archived: A\n" {
		t.Errorf("config.yaml: %v\n%s", err, b)
	}
}

// GET /v1/keys serves the theme from config.yaml, auto by default; PATCH sets
// it and the mouse in the file, answers them, and is news to the watch
// streams.
func TestKeysServeTheTheme(t *testing.T) {
	f := newFixture(t, nil)
	if m := decode[model.KeyMap](t, f.do(t, http.MethodGet, "/v1/keys", nil), "application/json"); m.Theme != model.ThemeAuto {
		t.Errorf("without a file, the theme is %q", m.Theme)
	}
	seq := f.srv.opts.State.Seq()
	rec := f.send(t, http.MethodPatch, "/v1/keys", jsonHeader, `{"theme":"light","mouse":"off"}`)
	if m := decode[model.KeyMap](t, rec, "application/json"); rec.Code != http.StatusOK || m.Theme != model.ThemeLight || m.Mouse != model.MouseOff {
		t.Errorf("PATCH: %d, theme %q, mouse %q", rec.Code, m.Theme, m.Mouse)
	}
	if f.srv.opts.State.Seq() <= seq {
		t.Error("a change of the settings was no news")
	}
	if b, err := os.ReadFile(f.config); err != nil || string(b) != "mouse: off\ntheme: light\n" {
		t.Errorf("config.yaml: %v\n%s", err, b)
	}
	if m := decode[model.KeyMap](t, f.do(t, http.MethodGet, "/v1/keys", nil), "application/json"); m.Theme != model.ThemeLight {
		t.Errorf("after the change, the theme is %q", m.Theme)
	}
}

// A change that can't be made is refused with why: a malformed body (400),
// one that would leave a problem (400), a file that can't take it now,
// including one attn can't read (409); anything else is a daemon failure
// (500), logged.
func TestChangeKeysRefused(t *testing.T) {
	f := newFixture(t, nil)
	for name, tt := range map[string]struct {
		header http.Header
		body   string
		status int
		detail string
	}{
		"no body":           {jsonHeader, "", 400, "decode the body: EOF"},
		"not JSON":          {jsonHeader, "{", 400, "decode the body"},
		"another field":     {jsonHeader, `{"keys":{}}`, 400, `unknown field "keys"`},
		"not its type":      {http.Header{"Content-Type": {"text/plain"}}, `{}`, 400, `must be application/json`},
		"an unknown name":   {jsonHeader, `{"set":{"archive":["A"]}}`, 400, `refused: there is no "archive" to give keys to`},
		"a binding gone":    {jsonHeader, `{"set":{"reply":["c"]}}`, 400, "refused: reply is gone: go_to_tab (Enter) goes to the agent"},
		"a reset of one":    {jsonHeader, `{"reset":["park_until"]}`, 400, "refused: park_until is gone: wait (Waiting on…), on a time"},
		"a key not taken":   {jsonHeader, `{"set":{"archived":["alt+a"]}}`, 400, `refused: archived: "alt+a" isn't a key attn takes`},
		"a conflict":        {jsonHeader, `{"set":{"archived":["d"]}}`, 400, "refused: d is both Details and Archived on the board"},
		"two JSON values":   {jsonHeader, `{} {}`, 400, "more than one JSON value"},
		"a reserved key":    {jsonHeader, `{"set":{"archived":["ctrl+c"]}}`, 400, "ctrl+c always quits"},
		"set and reset too": {jsonHeader, `{"set":{"archived":["b"]},"reset":["archived"]}`, 400, "both set and reset"},
		"a theme not one":   {jsonHeader, `{"theme":"black"}`, 400, `refused: theme: there is no "black"; it is auto, dark or light`},
		"a mouse not one":   {jsonHeader, `{"mouse":"yes"}`, 400, `refused: mouse: there is no "yes"; it is wheel, on or off`},
	} {
		rec := f.send(t, http.MethodPatch, "/v1/keys", tt.header, tt.body)
		p := decode[model.Problem](t, rec, "application/problem+json")
		if rec.Code != tt.status || p.Type != problemBadRequest || !strings.Contains(p.Detail, tt.detail) {
			t.Errorf("%s: %d %+v", name, rec.Code, p)
		}
	}

	if err := os.WriteFile(f.config, []byte("keys:\n  archive: A\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.srv.opts.Keys.(*config.Keys).Reload()
	rec := f.send(t, http.MethodPatch, "/v1/keys", jsonHeader, `{"set":{"archived":["A"]}}`)
	if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusConflict || p.Type != problemConfigBlocked ||
		!strings.HasPrefix(p.Detail, "config.yaml has a problem to fix first: line 2, column 3") {
		t.Errorf("a file with a problem: %d %+v", rec.Code, p)
	}

	// An unreadable file is yours to fix too, not attn's failure.
	if err := os.Chmod(f.config, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(f.config, 0o600) }) // so the test's directory can be removed
	if os.Geteuid() != 0 {
		rec = f.send(t, http.MethodPatch, "/v1/keys", jsonHeader, `{"set":{"archived":["A"]}}`)
		if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusConflict || p.Type != problemConfigBlocked ||
			!strings.HasPrefix(p.Detail, "config.yaml has a problem to fix first: attn can't change it as it is: ") || strings.Contains(f.log.String(), "request failed") {
			t.Errorf("an unreadable file: %d %+v", rec.Code, p)
		}
	}

	for _, tt := range []struct {
		err    error
		status int
		typ    string
	}{
		{fmt.Errorf("config.yaml: %w; nothing was written", safefile.ErrChanged), http.StatusConflict, problemConfigBlocked},
		{fmt.Errorf("%w: keys: is written in braces", config.ErrCantEdit), http.StatusConflict, problemConfigBlocked},
		{errors.New("disk full"), http.StatusInternalServerError, problemInternal},
	} {
		f := newFixture(t, func(o *Options) { o.Keys = failingKeys{o.Keys, tt.err} })
		seq := f.srv.opts.State.Seq()
		rec := f.send(t, http.MethodPatch, "/v1/keys", jsonHeader, `{"set":{"archived":["A"]}}`)
		if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != tt.status || p.Type != tt.typ || f.srv.opts.State.Seq() != seq {
			t.Errorf("%v: %d %+v", tt.err, rec.Code, p)
		}
		if logged := strings.Contains(f.log.String(), "change the keys: disk full"); logged != (tt.status == http.StatusInternalServerError) {
			t.Errorf("%v: logged %v", tt.err, logged)
		}
	}
}

// failingKeys serves Keys and fails every change with err.
type failingKeys struct {
	Keys
	err error
}

func (k failingKeys) Change(model.KeyChange) (model.KeyMap, error) { return model.KeyMap{}, k.err }

// Notify tells the watch streams of a change outside the agents.
func TestNotify(t *testing.T) {
	f := newFixture(t, nil)
	seq := f.srv.opts.State.Seq()
	f.srv.Notify()
	if got := f.srv.opts.State.Seq(); got != seq+1 || f.srv.hub.seq != got {
		t.Errorf("seq %d, then %d, published %d", seq, got, f.srv.hub.seq)
	}
}
