package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
)

// signInCLI is a codex that says status on stderr and exits with code as codex
// login status, and account as codex app-server's answer to account/read,
// nothing for "". It says so of a home alone that CODEX_HOME names.
func signInCLI(t *testing.T, status string, code int, account string) (path string, env []string) {
	t.Helper()
	dir := t.TempDir()
	path = filepath.Join(dir, "codex")
	script := fmt.Sprintf(`#!/bin/sh
[ -n "$CODEX_HOME" ] && [ -z "$CODEX_THREAD_ID" ] || exit 9
case "$*" in
"login status") cat "%[1]s/status" >&2; exit %[2]d ;;
app-server)
	read -r line && echo '{"id":1,"result":{}}'
	read -r line && read -r line
	case "$line" in *account/read*) [ -s "%[1]s/account" ] && cat "%[1]s/account" ;; esac
	cat >/dev/null ;;
*) exit 8 ;;
esac
`, dir, code)
	for name, content := range map[string]string{"status": status, "account": account} {
		if account != "" || name == "status" {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path, []string{"PATH=/usr/bin:/bin", "CODEX_HOME=" + dir, "CODEX_THREAD_ID=x"}
}

// Codex says on stderr whether it is signed in, and is asked, where it isn't,
// whether it needs to be. What it says may hold part of a key and names the
// account: attn keeps a word of its own, and quotes nothing of an answer it
// doesn't know.
func TestAuth(t *testing.T) {
	const planted = "PLANTED"
	needs := func(needs string) string {
		return `{"id":2,"result":{"account":{"type":"chatgpt","email":"` + planted + `"},"requiresOpenaiAuth":` + needs + `}}` + "\n"
	}
	in := func(method string) harness.Auth { return harness.Auth{SignedIn: true, Method: method} }
	for _, tt := range []struct {
		name    string
		status  string
		code    int
		account string
		want    harness.Auth
		unknown string // why it is
	}{
		{"by ChatGPT", "Logged in using ChatGPT\n", 0, "", in("chatgpt"), ""},
		{"by a key", "Logged in using an API key - sk-" + planted + "***LANTED\n", 0, "", in("api-key"), ""},
		{"by a way of its own", "Logged in using " + planted + "\n", 0, "", in(""), ""},
		{"after a warning", "warning: " + planted + "\nLogged in using ChatGPT\n", 0, "", in("chatgpt"), ""},
		{"signed out", "Not logged in\n", 1, needs("true"), harness.Auth{}, ""},
		{"signed out, after a warning", "warning: " + planted + "\nNot logged in\n", 1, needs("true"), harness.Auth{}, ""},
		{"set to another provider", "Not logged in\n", 1, needs("false"), in("another-provider"), ""},
		{"signed out, saying no more", "Not logged in\n", 1, `{"id":2,"result":{"email":"` + planted + `"}}` + "\n", harness.Auth{}, "codex login status says it isn't, and attn couldn't ask whether it needs to be"},
		{"signed out, and refusing", "Not logged in\n", 1, `{"id":2,"error":{"code":-32600,"message":"` + planted + `"}}` + "\n", harness.Auth{}, "codex login status says it isn't, and attn couldn't ask whether it needs to be"},
		{"a config it can't read", "Error loading configuration: " + planted + "\n", 1, "", harness.Auth{}, "codex login status exited with status 1"},
		{"another exit", "Not logged in\n", 2, "", harness.Auth{}, "codex login status exited with status 2"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path, env := signInCLI(t, tt.status, tt.code, tt.account)
			got, err := New(Config{Bin: path}).Auth(t.Context(), env, harness.Routine)
			if got != tt.want || (err != nil) != (tt.unknown != "") {
				t.Fatalf("%+v, %v; want %+v, unknown %q", got, err, tt.want, tt.unknown)
			}
			if got.How() != tt.want.Method {
				t.Errorf("attn says %q of %q", got.How(), tt.want.Method)
			}
			if err == nil {
				return
			}
			if why := harness.WhyUnknown(err); !strings.HasPrefix(why, tt.unknown) || strings.Contains(err.Error(), planted) {
				t.Errorf("why: %q (%v), want %q", why, err, tt.unknown)
			}
		})
	}
}

func TestAuthWithoutAnAnswer(t *testing.T) {
	a := New(Config{LookPath: func(string) (string, error) { return "", errors.New("none") }})
	if _, err := a.Auth(t.Context(), nil, harness.Routine); !errors.Is(err, node.ErrNotInstalled) {
		t.Errorf("no codex: %v", err)
	}
	a = New(Config{Bin: "/opt/codex", WorkDir: "/w", Run: func(_ context.Context, c procutil.Cmd) ([]byte, error) {
		if c.Path != "/opt/codex" || strings.Join(c.Args, " ") != "login status" || c.Dir != "/w" || c.Timeout != authTimeout {
			t.Errorf("ran %+v", c)
		}
		return nil, context.DeadlineExceeded
	}})
	if _, err := a.Auth(t.Context(), nil, harness.Routine); !errors.Is(err, context.DeadlineExceeded) || !strings.HasPrefix(harness.WhyUnknown(err), "codex login status: ") {
		t.Errorf("no answer in time: %v", err)
	}
}

// One that ends while attn still writes to it is told of by how it ended, not by
// the pipe it left. What attn says first is more than a pipe holds here, so that
// it can't all be written before.
func TestAnAppServerThatDiesAsAttnWritesToIt(t *testing.T) {
	for _, tt := range []struct{ does, want string }{
		{"exit 0", "codex app-server didn't start"},
		{"exit 3", "codex app-server didn't start: exit status 3"},
	} {
		path := filepath.Join(t.TempDir(), "codex")
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+tt.does+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		asked := request{hello: strings.Repeat(" ", 1<<20), method: "account/read", params: "{}"}
		err := askServer(t.Context(), harness.Asking{Path: path, Env: []string{"PATH=/usr/bin:/bin"}}, asked, nil)
		if err == nil || err.Error() != tt.want {
			t.Errorf("%s: %v, want %q", tt.does, err, tt.want)
		}
	}
}

// An app-server that ends, or is ended, with no answer is told of in one line,
// for the doctor's and for the question before a sign-in.
func TestAuthOfAnAppServerThatDies(t *testing.T) {
	const (
		asked  = "codex login status says it isn't, and attn couldn't ask whether it needs to be: codex app-server "
		greets = "read -r l; echo '{\"id\":1,\"result\":{}}'; read -r l; read -r l; "
	)
	for _, tt := range []struct{ name, does, want string }{
		{"ending badly", greets + "exit 3", asked + "gave no answer: exit status 3"},
		{"ending badly, asked nothing", "exit 3", asked + "didn't start: exit status 3"},
		{"ending well", greets + "exit 0", asked + "gave no answer"},
		{"ending well, asked nothing", "exit 0", asked + "didn't start"},
	} {
		path := filepath.Join(t.TempDir(), "codex")
		script := "#!/bin/sh\n[ \"$1\" = app-server ] || { echo 'Not logged in' >&2; exit 1; }\n" + tt.does + "\n"
		if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		_, err := New(Config{Bin: path}).Auth(t.Context(), []string{"PATH=/usr/bin:/bin"}, harness.Routine)
		if got := harness.WhyUnknown(err); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
	late := harness.WhyUnknown(&harness.NoAnswer{Err: &unanswered{errNoAnswer, context.DeadlineExceeded}})
	if late != "codex app-server gave no answer in time" {
		t.Errorf("out of time: %q", late)
	}
}
