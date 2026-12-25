package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/adapter/adaptertest"
	"github.com/samsar/attn/internal/adapter/codex"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/local"
	"github.com/samsar/attn/internal/procutil"
)

// loginShellIn sets up a login shell whose PATH is a new folder, bin, and the
// third harness in it, its home a folder of its own.
func loginShellIn(t *testing.T) (bin, thirdHome string) {
	t.Helper()
	bin, thirdHome = t.TempDir(), t.TempDir()
	shell := filepath.Join(bin, "fakesh")
	if err := os.WriteFile(shell, []byte("#!/bin/sh\nexec /bin/sh -c \"$4\"\n"), 0o700); err != nil { // after -l -i -c
		t.Fatal(err)
	}
	adaptertest.CLI(t, bin)
	for name, value := range map[string]string{"HOME": t.TempDir(), "SHELL": shell, "PATH": bin, "CLAUDE_CONFIG_DIR": "", adaptertest.HomeEnv: thirdHome} {
		t.Setenv(name, value)
	}
	return bin, thirdHome
}

// log is what a node logs, written and read at once.
type log struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *log) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// hostNodeOf serves a node that runs the third harness alone in a home of its
// own until t ends.
func hostNodeOf(t *testing.T, third *adaptertest.Adapter) (home.Home, *local.Node, *log) {
	t.Helper()
	dir, err := os.MkdirTemp("", "attn") // short: a socket path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Chdir(t.TempDir()) // ServeNode moves into the home; put the test back after
	h, said, made := home.Home{Path: dir}, &log{}, make(chan *local.Node, 1)
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() {
		served <- daemon.ServeNode(ctx, daemon.NodeOptions{
			Home: h, Executable: os.Args[0], Log: slog.New(slog.NewTextHandler(said, &slog.HandlerOptions{Level: slog.LevelDebug})),
			NewNode: func(log *slog.Logger, _ model.HostKept) node.Node {
				n := local.New(harness.NewRegistry(third), local.Options{
					Host: "box", Log: log, Complete: completing(true), Served: &local.Served{LoginEnv: daemon.HostLoginEnv},
				})
				n.SetTakes([]string{adaptertest.ID})
				made <- n
				return n
			},
		})
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-served; err != nil {
			t.Error(err)
		}
	})
	select {
	case n := <-made:
		return h, n, said
	case <-time.After(10 * time.Second):
		t.Fatalf("no node after 10s: %s", said)
		return home.Home{}, nil, nil
	}
}

// awaits waits until ok holds, 10 seconds at most.
func awaits(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("not %s after 10s", what)
		}
	}
}

// attn node sign-in runs the third harness's own sign-in, and the node there
// asks it again as it ends, however it ended: signed in at once, asked anew
// when left with ctrl+c, and unknown where it won't say. No command of it, a
// check or the sign-in, has the variable its adapter says not to set, though
// its Kind adds it, and nothing attn says or keeps names the account it
// prints.
func TestSignInHere(t *testing.T) {
	k := adaptertest.Add(t)
	bin, thirdHome := loginShellIn(t)
	third := &adaptertest.Adapter{Asked: harness.Asking{Run: procutil.Run, Path: filepath.Join(bin, adaptertest.Command), Dir: bin}}
	h, n, said := hostNodeOf(t, third)
	health := func() node.HarnessHealth { return n.Snapshot().Health.Harness(adaptertest.ID) }
	asks := func() int { whys, _ := third.Heard(); return len(whys) }
	awaits(t, "signed out at first", func() bool { return health().SignedIn != nil && !*health().SignedIn })

	var answers []string
	signIn := func(want int) {
		t.Helper()
		var out, errs bytes.Buffer
		if got := codeOf(signInHere(t.Context(), deps{stdin: strings.NewReader(""), stdout: &out, stderr: &errs}, h, k, false)); got != want {
			t.Errorf("exit %d, want %d: %s", got, want, errs.String())
		}
		if out.String() != adaptertest.Account+"\n" {
			t.Errorf("its terminal shows %q, want what the sign-in prints", out.String())
		}
		answer, err := json.Marshal(n.Snapshot())
		if err != nil {
			t.Fatal(err)
		}
		answers = append(answers, string(answer))
	}

	put(t, thirdHome, adaptertest.Leaves)
	before := asks()
	signIn(exitInterrupted)
	awaits(t, "asked again after one left", func() bool { return asks() > before && health().SignedIn != nil && !*health().SignedIn })

	if err := os.Remove(filepath.Join(thirdHome, adaptertest.Leaves)); err != nil {
		t.Fatal(err)
	}
	signIn(0)
	awaits(t, "signed in", func() bool { return health().SignedIn != nil && *health().SignedIn })

	put(t, thirdHome, adaptertest.Broken)
	signIn(0)
	awaits(t, "unknown", func() bool { return health().SignedIn == nil })
	signIn(0)

	ran, err := os.ReadFile(filepath.Join(thirdHome, adaptertest.Ran))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(ran)), "\n")
	for _, l := range lines {
		if !strings.HasSuffix(l, " unset") {
			t.Errorf("ran %q, with the variable its adapter says not to set", l)
		}
	}
	if !slices.Contains(lines, "login --device unset") || !slices.Contains(lines, "login status unset") {
		t.Errorf("ran %q", lines)
	}
	for _, kept := range append(answers, said.String()) {
		if strings.Contains(kept, adaptertest.Account) {
			t.Errorf("it names the account: %s", kept)
		}
	}
}

// codeOf is what attn exits with for err, -1 for a failure with words of its
// own.
func codeOf(err error) int {
	if err == nil {
		return 0
	}
	if code, ok := errors.AsType[exitCode](err); ok {
		return int(code)
	}
	return -1
}

// A harness that isn't on the login PATH signs nothing in, saying where to get
// it, and one asked what its sign-in needs is left there by a ctrl+c, never
// starting it.
func TestSignInHereRunsNothing(t *testing.T) {
	k := adaptertest.Add(t)
	bin, thirdHome := loginShellIn(t)
	d, h := deps{stdin: strings.NewReader(""), stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}, home.Home{Path: t.TempDir()}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	left := k
	left.SignIn.Env = func(_ context.Context, q harness.Asking) []string { cancel(); return q.Env }
	if got := codeOf(signInHere(ctx, d, h, left, false)); got != exitInterrupted {
		t.Errorf("left as it was asked: exit %d", got)
	}
	if err := os.Remove(filepath.Join(bin, adaptertest.Command)); err != nil {
		t.Fatal(err)
	}
	const missing = "third-cli isn't on the login PATH here: install third"
	if err := signInHere(t.Context(), d, h, k, false); err == nil || err.Error() != missing {
		t.Errorf("not there: %v, want %q", err, missing)
	}
	if ran, err := os.ReadFile(filepath.Join(thirdHome, adaptertest.Ran)); err == nil {
		t.Errorf("ran %q", ran)
	}
}

// Neither doctor has one harness wait for another's sign-in: on this Mac each
// is being asked while the others are, and one that doesn't answer in time
// costs its own line alone; on a host too, where the third waits for Claude to
// be asked.
func TestTheDoctorsAskEachOnItsOwn(t *testing.T) {
	adaptertest.Add(t)
	bin, thirdHome := loginShellIn(t)
	c, _ := harnessCLI(t, "harnesses:\n  third:\n    enabled: true\n")
	c.onPath[adaptertest.Command] = filepath.Join(bin, adaptertest.Command)
	asked := map[string]chan struct{}{model.HarnessClaude: make(chan struct{}), adaptertest.ID: make(chan struct{})}
	other := map[string]string{model.HarnessClaude: adaptertest.ID, adaptertest.ID: model.HarnessClaude}
	c.asked = func(ctx context.Context, id string) error {
		close(asked[id])
		select {
		case <-asked[other[id]]:
		case <-ctx.Done():
			t.Errorf("%s was asked alone", id)
		}
		if id == adaptertest.ID {
			return context.DeadlineExceeded
		}
		return nil
	}
	c.run("doctor")
	out := c.stdout.String()
	if !strings.Contains(out, "✓ signin       signed in (claude.ai)\n") || !strings.Contains(out, "; attn can't tell whether it is signed in: it didn't answer in time\n") {
		t.Errorf("attn doctor says\n%s", out)
	}

	waits := filepath.Join(thirdHome, adaptertest.Waits)
	if err := syscall.Mkfifo(waits, 0o600); err != nil {
		t.Fatal(err)
	}
	claude := "#!/bin/sh\necho asked >" + waits + "\necho '{\"loggedIn\": true}'\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(claude), 0o700); err != nil {
		t.Fatal(err)
	}
	l := lookAtHost(t.Context(), home.Home{Path: t.TempDir()}, "box", []string{adaptertest.ID})
	if l.authErr != nil || !l.auth.SignedIn || len(l.others) != 1 || !reflect.DeepEqual(l.others[0].SignedIn, new(false)) {
		t.Errorf("on a host: claude %+v (%v), others %+v", l.auth, l.authErr, l.others)
	}
}

// Codex ends the sign-in it has as it begins another, so attn node sign-in asks
// first where Codex is signed in, or doesn't say, and begins none unless you say
// yes, nor where it needs none; signed out, it asks nothing. Wanted only if it is
// needed, it asks nothing of one that says it isn't, says so and begins none; one
// that doesn't say is asked about all the same. It says nothing of what Codex
// answers with.
func TestCodexsSignInAsksFirst(t *testing.T) {
	const begun, planted = "codex begins its sign-in", "PLANTED"
	k, _ := adapter.Kinds.Get(codex.ID)
	for _, tt := range []struct {
		name, status string
		exit         int
		needs        bool
		answer       string
		code         int
		says         string
		begins       bool
		ifNeeded     bool
	}{
		{"signed out", "Not logged in", 1, true, "", 0, "", true, false},
		{"signed in, yes", "Logged in using ChatGPT", 0, true, "y\n", 0, "Codex is signed in (chatgpt) here, and a new sign-in ends that one as it begins, even if you then leave it. Go on? [y/N] ", true, false},
		{"signed in, no", "Logged in using an API key - sk-" + planted, 0, true, "n\n", exitUnchanged, "Codex is signed in (api-key) here, and", false, false},
		{"signed in, no answer", "Logged in using ChatGPT", 0, true, "y", exitUnchanged, "Codex is signed in (chatgpt) here, and", false, false},
		{"another provider, no", "Not logged in", 1, false, "n\n", exitUnchanged, "Codex uses another provider here, and needs no sign-in. Sign in all the same? [y/N] ", false, false},
		{"another provider, yes", "Not logged in", 1, false, "y\n", 0, "Codex uses another provider here, and needs no sign-in. Sign in all the same? [y/N] ", true, false},
		{"it doesn't say, no", "Error loading configuration: " + planted, 1, true, "\n", exitUnchanged,
			"attn can't tell whether Codex is signed in here (codex login status exited with status 1), and a new sign-in ends any it has as it begins,", false, false},
		{"it doesn't say, yes", "Error loading configuration: " + planted, 1, true, "yes\n", 0, "attn can't tell whether Codex is signed in here", true, false},
		{"needed, signed out", "Not logged in", 1, true, "", 0, "", true, true},
		{"not needed", "Logged in using ChatGPT", 0, true, "y\n", exitNotNeeded, "Codex is signed in (chatgpt) here.\n", false, true},
		{"not needed, by another provider", "Not logged in", 1, false, "y\n", exitNotNeeded, "Codex uses another provider here, and needs no sign-in.\n", false, true},
		{"it doesn't say whether it's needed", "Error loading configuration: " + planted, 1, true, "n\n", exitUnchanged, "attn can't tell whether Codex is signed in here", false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bin, _ := loginShellIn(t)
			t.Setenv("CODEX_HOME", t.TempDir())
			script := fmt.Sprintf(`#!/bin/sh
case "$*" in
"login status") echo '%s' >&2; exit %d ;;
app-server) read -r l; echo '{"id":1,"result":{}}'; read -r l; read -r l; echo '{"id":2,"result":{"requiresOpenaiAuth":%t}}'; read -r l ;;
"login --device-auth") echo '%s' ;;
*) exit 9 ;;
esac
`, tt.status, tt.exit, tt.needs, begun)
			if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			var out, errs bytes.Buffer
			err := signInHere(t.Context(), deps{stdin: strings.NewReader(tt.answer), stdout: &out, stderr: &errs}, home.Home{Path: t.TempDir()}, k, tt.ifNeeded)
			asks := tt.says != "" && tt.code != exitNotNeeded
			if got := codeOf(err); got != tt.code || !strings.HasPrefix(out.String(), tt.says) || strings.Contains(out.String(), "[y/N]") != asks ||
				strings.Contains(out.String(), begun) != tt.begins || strings.Contains(out.String(), "Nothing changed.") != (tt.code == exitUnchanged) || !asks && tt.says != "" && out.String() != tt.says || strings.Contains(out.String()+errs.String(), planted) {
				t.Errorf("exit %d (%v), want %d; printed %q, %q", got, err, tt.code, out.String(), errs.String())
			}
		})
	}
}

// Whether a new sign-in ends the one Antigravity has isn't known, so attn node sign-in
// asks first as for Codex, in words that say so much and no more. It says nothing of what
// agy answers with, which names the account.
func TestAntigravitysSignInAsksFirst(t *testing.T) {
	const (
		begun, planted = "agy begins its sign-in", "planted-account@fake.example"
		in             = "Signed in as " + planted + " (Google OAuth)."
		out            = "Error: not signed in; run '\\''agy login'\\'' to sign in"
		unsure         = "Error: could not verify saved credentials: " + planted
	)
	k, _ := adapter.Kinds.Get(model.HarnessAntigravity)
	for _, tt := range []struct {
		name, status string
		exit         int
		answer       string
		code         int
		says         string
		begins       bool
		ifNeeded     bool
	}{
		{"signed out", out, 1, "", 0, "", true, false},
		{"signed in, yes", in, 0, "y\n", 0, "Antigravity is signed in here, and a new sign-in may end that one as it begins, even if you then leave it. Go on? [y/N] ", true, false},
		{"signed in, no", in, 0, "n\n", exitUnchanged, "Antigravity is signed in here, and a new sign-in may end that one", false, false},
		{"it couldn't check, no", unsure, 1, "\n", exitUnchanged,
			"attn can't tell whether Antigravity is signed in here (agy has a sign-in but couldn't check it, as when it can't reach Google), and a new sign-in may end any it has as it begins,", false, false},
		{"needed, signed out", out, 1, "", 0, "", true, true},
		{"not needed", in, 0, "y\n", exitNotNeeded, "Antigravity is signed in here.\n", false, true},
		{"it doesn't say whether it's needed", "agy says something new of " + planted, 1, "n\n", exitUnchanged, "attn can't tell whether Antigravity is signed in here (agy login --status gave an answer attn doesn't know", false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bin, _ := loginShellIn(t)
			t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "bus"))
			script := fmt.Sprintf(`#!/bin/sh
case "$*" in
"login --status") echo '%s' >&2; exit %d ;;
"login --no-browser") echo '%s' ;;
*) exit 9 ;;
esac
`, tt.status, tt.exit, begun)
			if err := os.WriteFile(filepath.Join(bin, "agy"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			var printed, errs bytes.Buffer
			err := signInHere(t.Context(), deps{stdin: strings.NewReader(tt.answer), stdout: &printed, stderr: &errs}, home.Home{Path: t.TempDir()}, k, tt.ifNeeded)
			asks := tt.says != "" && tt.code != exitNotNeeded
			if got := codeOf(err); got != tt.code || !strings.HasPrefix(printed.String(), tt.says) || strings.Contains(printed.String(), "[y/N]") != asks ||
				strings.Contains(printed.String(), begun) != tt.begins || strings.Contains(printed.String(), "Nothing changed.") != (tt.code == exitUnchanged) || strings.Contains(printed.String()+errs.String(), planted) {
				t.Errorf("exit %d (%v), want %d; printed %q, %q", got, err, tt.code, printed.String(), errs.String())
			}
		})
	}
}

// Claude's sign-in, which ends none, is never asked about: wanted only if it is
// needed, it begins unless Claude says it is signed in.
func TestClaudesSignInIfNeeded(t *testing.T) {
	const begun = "claude begins its sign-in\n"
	k, _ := adapter.Kinds.Get(model.HarnessClaude)
	for name, tt := range map[string]struct {
		status   string
		ifNeeded bool
		code     int
		prints   string
	}{
		"signed in":              {`{"loggedIn": true, "authMethod": "claude.ai"}`, true, exitNotNeeded, "Claude is signed in (claude.ai) here.\n"},
		"signed out":             {`{"loggedIn": false, "authMethod": "none"}`, true, 0, begun},
		"it doesn't say":         {`{}`, true, 0, begun},
		"signed in, and wanted":  {`{"loggedIn": true, "authMethod": "claude.ai"}`, false, 0, begun},
		"signed out, and wanted": {`{"loggedIn": false, "authMethod": "none"}`, false, 0, begun},
	} {
		bin, _ := loginShellIn(t)
		script := "#!/bin/sh\nif [ \"$2\" = status ]; then echo '" + tt.status + "'; else printf '" + strings.TrimSpace(begun) + "\\n'; fi\n"
		if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		var out, errs bytes.Buffer
		err := signInHere(t.Context(), deps{stdin: strings.NewReader(""), stdout: &out, stderr: &errs}, home.Home{Path: t.TempDir()}, k, tt.ifNeeded)
		if got := codeOf(err); got != tt.code || out.String() != tt.prints {
			t.Errorf("%s: exit %d (%v), printed %q; want %d, %q", name, got, err, out.String(), tt.code, tt.prints)
		}
	}
}

// A question left with a ctrl+c begins no sign-in, though nothing was typed.
func TestCodexsSignInLeftAsItAsks(t *testing.T) {
	bin, _ := loginShellIn(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	ran := filepath.Join(bin, "ran")
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\n[ \"$2\" = status ] || echo ran >"+ran+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	k, _ := adapter.Kinds.Get(codex.ID)
	stdin, typed := io.Pipe()
	defer typed.Close()
	ctx, cancel := context.WithCancel(t.Context())
	out := &log{}
	go func() {
		for !strings.Contains(out.String(), "[y/N]") {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	err := signInHere(ctx, deps{stdin: stdin, stdout: out, stderr: out}, home.Home{Path: t.TempDir()}, k, false)
	if got := codeOf(err); got != exitUnchanged {
		t.Errorf("exit %d (%v): %s", got, err, out)
	}
	if _, err := os.Stat(ran); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Codex's sign-in ran: %v", err)
	}
}

// A Codex whose home the login shell names wrongly can't sign in, nor say
// whether it is: attn says what is wrong, asking nothing.
func TestCodexsSignInWithoutItsHome(t *testing.T) {
	bin, _ := loginShellIn(t)
	gone, ran := filepath.Join(t.TempDir(), "gone"), filepath.Join(bin, "ran")
	t.Setenv("CODEX_HOME", gone)
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\necho ran >"+ran+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	k, _ := adapter.Kinds.Get(codex.ID)
	var out bytes.Buffer
	err := signInHere(t.Context(), deps{stdin: strings.NewReader("y\n"), stdout: &out, stderr: &out}, home.Home{Path: t.TempDir()}, k, false)
	if err == nil || err.Error() != codex.NoHome([]string{"CODEX_HOME=" + gone}) || out.Len() != 0 {
		t.Errorf("%v, printed %q", err, out.String())
	}
	if _, err := os.Stat(ran); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Codex ran: %v", err)
	}
}
