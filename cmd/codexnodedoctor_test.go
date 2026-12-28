package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/adapter/codex"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
)

// A host's doctor names its Codex in one line, asked of or not said at all: a ✗
// where it is signed out and nothing else there can run, a ! where something
// can, and for hooks you have yet to trust. What to do is done on the host.
func TestTheNodeDoctorOnCodex(t *testing.T) {
	there := func(change func(c *codexLook)) codexLook {
		c := codexLook{installed: true, path: "/usr/local/bin/codex", version: "0.180.0", auth: harness.Auth{SignedIn: true, Method: "chatgpt"}, hooked: true, stand: codex.HooksTrusted}
		if change != nil {
			change(&c)
		}
		return c
	}
	const at = "codex 0.180.0 at /usr/local/bin/codex; "
	const out = "not signed in: attn host signin box --harness codex signs it in; it runs attn's hooks"
	signedOut := func(c *codexLook) { c.auth = harness.Auth{} }
	for _, c := range []struct {
		name string
		look codexLook
		set  func(l *hostLook)
		want finding
	}{
		{"none", codexLook{}, nil, finding{verdict: pass, topic: "codex", text: "not on the login PATH: " + model.HarnessSite("codex") + " says how to install it, for its agents here"}},
		{"where attn didn't install itself", there(func(c *codexLook) { c.installed = false }), nil,
			finding{verdict: pass, topic: "codex", text: "at /usr/local/bin/codex; attn runs its agents only on a host it installed itself on, as attn host add does"}},
		{"all well", there(nil), nil, finding{verdict: pass, topic: "codex", text: at + "signed in (chatgpt); it runs attn's hooks"}},
		{"its version unknown", there(func(c *codexLook) { c.version = "" }), nil, finding{verdict: pass, topic: "codex", text: "/usr/local/bin/codex; signed in (chatgpt); it runs attn's hooks"}},
		{"no hooks yet", there(func(c *codexLook) { c.hooked, c.stand = false, "" }), nil, finding{verdict: pass, topic: "codex", text: at + "signed in (chatgpt); attn's hooks go in as an agent starts"}},
		{"hooks not trusted", there(func(c *codexLook) { c.stand = codex.HooksUntrusted }), nil,
			finding{verdict: warn, topic: "codex", text: at + "signed in (chatgpt); attn's hooks in it wait for you: trust them as a Codex agent opens there, or in its /hooks"}},
		{"hooks off", there(func(c *codexLook) { c.stand = codex.HooksOff }), nil,
			finding{verdict: warn, topic: "codex", text: at + "signed in (chatgpt); it lists none of attn's hooks, which are in it: its config, or your organization's, turns such hooks off"}},
		{"hooks unsure", there(func(c *codexLook) { c.stand, c.hooksErr = "", errors.New("it gave no answer") }), nil,
			finding{verdict: warn, topic: "codex", text: at + "signed in (chatgpt); attn couldn't learn whether it runs attn's hooks: it gave no answer"}},
		{"signed out beside Claude", there(signedOut), nil, finding{verdict: warn, topic: "codex", text: at + out}},
		{"signed out beside a Claude that doesn't say", there(signedOut), func(l *hostLook) { l.authErr = errors.New("no answer") }, finding{verdict: warn, topic: "codex", text: at + out}},
		{"signed out, as Claude is", there(signedOut), func(l *hostLook) { l.auth = harness.Auth{} }, finding{verdict: fail, topic: "codex", text: at + out}},
		{"signed out, no Claude", there(signedOut), func(l *hostLook) { l.claude = "" }, finding{verdict: fail, topic: "codex", text: at + out}},
		{"signed out beside OpenCode", there(signedOut), func(l *hostLook) {
			l.claude = ""
			l.opencode = openCodeLook{installed: true, path: "/usr/bin/opencode", version: "2.6.7", accounts: harness.Accounts{Models: true}}
		}, finding{verdict: warn, topic: "codex", text: at + out}},
		{"can't tell", there(func(c *codexLook) {
			c.auth, c.authErr = harness.Auth{}, &harness.NoAnswer{Err: errors.New("codex login status exited with status 1")}
		}), nil,
			finding{verdict: warn, topic: "codex", text: at + "attn can't tell whether it is signed in: codex login status exited with status 1; it runs attn's hooks"}},
		{"no home", there(func(c *codexLook) { c.noHome = "CODEX_HOME there is /gone" }), nil, finding{verdict: warn, topic: "codex", text: at + "CODEX_HOME there is /gone"}},
	} {
		l := theVM()
		l.with, l.codex = []string{codex.ID}, c.look
		if c.set != nil {
			c.set(&l)
		}
		all := l.findings()
		if got := all[len(all)-1]; got != c.want {
			t.Errorf("%s: %+v\nwant %+v", c.name, got, c.want)
		}
		if strings.Contains(c.want.text, "config.yaml") || strings.Contains(c.want.text, "attn install hooks") {
			t.Errorf("%s: words for this machine", c.name)
		}
	}
	l := theVM()
	l.codex = there(nil)
	for _, f := range l.findings() {
		if f.topic == codex.ID {
			t.Errorf("not asked of Codex, it says %+v", f)
		}
	}
}

// The host's doctor asks the Codex of the login shell, in that shell's
// environment, for its sign-in and for the hooks that are in it, and starts it
// nowhere that its home isn't.
func TestLookAtCodex(t *testing.T) {
	h := home.Home{Path: t.TempDir()}
	if err := os.MkdirAll(filepath.Dir(h.NodeInstallFile()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.NodeInstallFile(), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin, userHome := t.TempDir(), t.TempDir()
	script := `#!/bin/sh
case "$*" in
"login status") echo "Logged in using ChatGPT" >&2 ;;
app-server) read -r l; echo '{"id":1,"result":{}}'; read -r l; read -r l
	echo '{"id":2,"result":{"data":[{"hooks":[{"command":"` + codex.Hooks(h.Bin())[0].Command + `","enabled":true,"trustStatus":"untrusted"}]}]}}'; read -r l ;;
esac
`
	in := loginShell{path: bin, env: []string{"PATH=" + bin + ":/usr/bin:/bin"}, userHome: userHome}
	if got := lookAtCodex(t.Context(), h, in); got != (codexLook{}) {
		t.Errorf("none: %+v", got)
	}
	path := filepath.Join(bin, "codex")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	want := codexLook{installed: true, path: path, auth: harness.Auth{SignedIn: true, Method: "chatgpt"}}
	if got := lookAtCodex(t.Context(), h, in); got != want {
		t.Errorf("never ran: %+v, want %+v", got, want)
	}
	codexHome := filepath.Join(userHome, ".codex")
	if _, err := codex.Kind.Hooks.Put(harness.Site{In: codex.HooksFile(codexHome), Attn: h.Bin(), OnHost: true, MakesHome: true, Backups: t.TempDir(), Now: cliNow}); err != nil {
		t.Fatal(err)
	}
	want.hooked, want.stand = true, codex.HooksUntrusted
	if got := lookAtCodex(t.Context(), h, in); got != want {
		t.Errorf("its hooks in: %+v, want %+v", got, want)
	}
	in.env = append(in.env, "CODEX_HOME="+filepath.Join(userHome, "gone"))
	if got := lookAtCodex(t.Context(), h, in); got.noHome == "" || got.auth.SignedIn || got.hooked {
		t.Errorf("a home that isn't there: %+v", got)
	}
}
