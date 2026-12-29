package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
)

// replying returns an adapter whose TUIs 901 and 902 show ses_a, in tabs of
// both and on 902's screen, their plugins taking replies in its folder, if
// they do.
func replying(t *testing.T, takes ...string) *Adapter {
	t.Helper()
	a, _ := testAdapter(t, "", nil)
	a.cfg.Replies = filepath.Join(t.TempDir(), "opencode")
	for key, screen := range map[string]string{tuiKey: "ses_b", otherTUIKey: "ses_a"} {
		a.Take(withReporter(model.HookEvent{
			V: 1, Harness: ID, Event: ReportTabs, At: time.Now(), Screen: screen, Replies: slices.Contains(takes, key),
			Tabs: []model.HookTab{{SessionID: "ses_a"}, {SessionID: "ses_b"}},
		}, key))
	}
	return a
}

// left is the replies in a's folder, by file name.
func left(t *testing.T, a *Adapter) map[string]leftReply {
	t.Helper()
	out := map[string]leftReply{}
	entries, err := os.ReadDir(a.cfg.Replies)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	for _, e := range entries {
		path := filepath.Join(a.cfg.Replies, e.Name())
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s is for others to read: %v, %v", e.Name(), info.Mode(), err)
		}
		var r leftReply
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = r
	}
	return out
}

// Enqueue leaves the reply for the TUI with the session on its screen, and
// says what the plugin there says came of it. No reply stays in the folder.
func TestEnqueue(t *testing.T) {
	const words = "go on\nwith \"it\""
	for name, tt := range map[string]struct {
		takes   []string
		pid     int
		removes bool
		answers string // "-" for none
		is      error
		says    string
	}{
		"put on the queue":         {[]string{tuiKey, otherTUIKey}, 902, true, "", nil, ""},
		"by the TUI that can":      {[]string{tuiKey}, 901, true, "", nil, ""},
		"not begun":                {[]string{otherTUIKey}, 902, true, "SessionNotFoundError", node.ErrNotBegun, ""},
		"refused":                  {[]string{otherTUIKey}, 902, true, "ConflictError", nil, "OpenCode refused it (ConflictError)"},
		"the server said nothing":  {[]string{otherTUIKey}, 902, true, "unsure", node.ErrMaybeTyped, ""},
		"the plugin said nothing":  {[]string{otherTUIKey}, 902, true, "-", node.ErrMaybeTyped, ""},
		"never looked at":          {[]string{otherTUIKey}, 902, false, "-", nil, "the OpenCode that shows it didn't take it in 6s: is it stopped?"},
		"the TUIs began before it": {nil, 0, false, "-", errOldTUI, ""},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a := replying(t, tt.takes...)
				done := make(chan error, 1)
				go func() { done <- a.Enqueue(t.Context(), "ses_a", "attn-1", words) }()
				synctest.Wait()
				if tt.pid != 0 {
					file := strconv.Itoa(tt.pid) + "-attn-1.json"
					want := leftReply{ID: "msg_attn-1", Session: "ses_a", Text: words, Until: time.Now().Add(queuedIn).UnixMilli()}
					if got := left(t, a); len(got) != 1 || got[file] != want {
						t.Errorf("left %+v\nwant %s: %+v", got, file, want)
					}
					if tt.removes {
						if err := os.Remove(filepath.Join(a.cfg.Replies, file)); err != nil {
							t.Fatal(err)
						}
					}
				}
				if tt.answers != "-" {
					e, ok := ReadReply([]byte(`{"id":"msg_attn-1","error":"`+tt.answers+`"}`), time.Now())
					if _, forRun := a.Take(withReporter(e, otherTUIKey)); !ok || forRun {
						t.Errorf("the plugin's word: %+v, %v, a run's %v", e, ok, forRun)
					}
				}
				err := <-done
				if ok := tt.is == nil && tt.says == ""; ok != (err == nil) || (tt.is != nil && !errors.Is(err, tt.is)) || (tt.says != "" && (err == nil || err.Error() != tt.says)) {
					t.Errorf("Enqueue: %v; want %v %q", err, tt.is, tt.says)
				}
				if maybe := errors.Is(err, node.ErrMaybeTyped); maybe != errors.Is(tt.is, node.ErrMaybeTyped) {
					t.Errorf("it may be on the queue is %v: %v", maybe, err)
				}
				if err != nil && strings.Contains(err.Error(), "go on") {
					t.Errorf("the error quotes the reply: %v", err)
				}
				if got := left(t, a); len(got) != 0 || len(a.answers) != 0 {
					t.Errorf("after: %d left, %d waited for", len(got), len(a.answers))
				}
				e, _ := ReadReply([]byte(`{"id":"msg_attn-1"}`), time.Now())
				a.Take(withReporter(e, otherTUIKey)) // late: nobody waits
			})
		})
	}
	a := replying(t, tuiKey)
	if err := a.Enqueue(t.Context(), "ses_c", "attn-1", words); !errors.Is(err, errNoTUI) {
		t.Errorf("a session no TUI shows: %v", err)
	}
}

// Dequeue asks OpenCode's server to cancel the reply, then whether it holds it
// as a message, which it does once a turn took it.
func TestDequeue(t *testing.T) {
	gone := &procutil.ExitError{Code: 1, Stderr: "HTTP 404 Not Found\n"}
	down := &procutil.ExitError{Code: 1, Stderr: "HTTP 500 Internal Server Error\n"}
	for name, tt := range map[string]struct {
		cancel, get error
		on, fails   bool
	}{
		"on it":                    {nil, gone, true, false},
		"taken":                    {nil, nil, false, false},
		"its session is gone":      {gone, gone, true, false},
		"the server fails":         {down, nil, false, true},
		"the server fails to tell": {nil, down, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			a := replying(t)
			var ran []string
			a.cfg.Run = func(_ context.Context, c procutil.Cmd) ([]byte, error) {
				ran = append(ran, strings.Join(c.Args, " "))
				if c.Args[1] == "DELETE" {
					return nil, tt.cancel
				}
				return []byte(`{"data":{"text":"PLANTED"}}`), tt.get
			}
			on, err := a.Dequeue(t.Context(), resumed, "attn-1")
			if on != tt.on || (err != nil) != tt.fails {
				t.Errorf("Dequeue = %v, %v; want %v, an error %v", on, err, tt.on, tt.fails)
			}
			want := []string{"api DELETE /api/session/" + resumed + "/inbox/msg_attn-1", "api GET /api/session/" + resumed + "/message/msg_attn-1"}
			if errors.Is(tt.cancel, down) {
				want = want[:1]
			}
			if !slices.Equal(ran, want) {
				t.Errorf("ran %q\nwant %q", ran, want)
			}
		})
	}
}

// The first look drops the replies a node that was stopped left behind, and no
// later one does.
func TestRepliesAnEarlierNodeLeft(t *testing.T) {
	a := replying(t, tuiKey)
	path := filepath.Join(a.cfg.Replies, "901-attn-1.json")
	for i, want := range []int{0, 1} {
		if err := leaveReply(path, leftReply{Text: "go on"}); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Observe(t.Context()); err != nil && !errors.Is(err, ErrNoDatabase) {
			t.Fatal(err)
		}
		if got := left(t, a); len(got) != want {
			t.Errorf("after look %d: %d left, want %d", i+1, len(got), want)
		}
	}
}

// The TUI plugin sends the replies left for its own process, each once, on
// the session's queue, and says how that went without a word of them. One
// nobody waits for any more it drops.
func TestTheTUIPluginSendsReplies(t *testing.T) {
	soon, past := time.Now().Add(time.Minute).UnixMilli(), time.Now().Add(-time.Minute).UnixMilli()
	for refuses, says := range map[string]string{
		"":                                `{"id":"msg_attn-1"}`,
		`{"_tag":"SessionNotFoundError"}`: `{"id":"msg_attn-1","error":"SessionNotFoundError"}`,
		`{"name":"ClientError"}`:          `{"id":"msg_attn-1","error":"unsure"}`,
	} {
		dir, attnHome := t.TempDir(), home.Home{Path: t.TempDir()}
		t.Setenv("ATTN_HOME", attnHome.Path)
		client := map[string]any{}
		if refuses != "" {
			client["refuses"] = json.RawMessage(refuses)
		}
		b, err := json.Marshal(map[string]any{
			"tabs": []any{}, "route": map[string]string{"type": "session", "sessionID": "ses_a"}, "app": map[string]string{"version": "2.5.1"},
			"client": client, "wait": 1500,
			"left": map[string]leftReply{
				"PID-attn-1.json": {ID: "msg_attn-1", Session: "ses_a", Text: "go on\nPLANTED", Until: soon},
				"PID-attn-2.json": {ID: "msg_attn-2", Session: "ses_a", Text: "too late", Until: past},
				"1-attn-3.json":   {ID: "msg_attn-3", Session: "ses_a", Text: "another's", Until: soon},
				".attn-4":         {ID: "msg_attn-4", Session: "ses_a", Text: "half written", Until: soon},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		fixture := filepath.Join(t.TempDir(), "tui.json")
		if err := os.WriteFile(fixture, b, 0o600); err != nil {
			t.Fatal(err)
		}
		printed := runPlugin(t, "tui", fakeAttn(t, dir), fixture)
		sent, err := json.Marshal(printed["prompted"])
		if err != nil {
			t.Fatal(err)
		}
		if want := `[{"delivery":"queue","id":"msg_attn-1","sessionID":"ses_a","text":"go on\nPLANTED"}]`; string(sent) != want {
			t.Errorf("sent %s\nwant %s", sent, want)
		}
		var words []string
		for _, c := range calls(t, dir, 3) {
			if strings.Contains(c.input, "PLANTED") {
				t.Errorf("attn %s was told the reply's words", c.args)
			}
			switch {
			case c.args == "hook opencode reply":
				words = append(words, c.input)
			case !strings.Contains(c.input, `"closing"`) && !strings.Contains(c.input, `"replies":true`):
				t.Errorf("the TUI doesn't say it takes replies: %s", c.input)
			}
		}
		if !slices.Equal(words, []string{says}) {
			t.Errorf("told attn %q, want %s", words, says)
		}
		entries, err := os.ReadDir(attnHome.OpenCode())
		if err != nil || len(entries) != 2 {
			t.Errorf("%d files are left, want the two not its own: %v", len(entries), err)
		}
	}
}
