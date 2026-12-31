package opencode

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/textutil"
)

// Starting OpenCode in attn's tmux, as of OpenCode 2.5.1. A hosted TUI runs
// `opencode --session <id>`, which opens that session if it exists and
// otherwise begins the first session prompted from its home screen under
// that id, so a resume and a begin are one command. Its tabs are off, so
// the pane shows one session, and never your folder's saved tabs. Besides
// the TUI, attn runs two commands of OpenCode's, each bounded: `service
// start` before each start, so OpenCode's shared server starts in a clean
// environment rather than the pane's; and `api`, as `api POST …/interrupt` to
// stop a turn as you end an agent that works.

const (
	// cliConfigEnv is merged over OpenCode's cli.json, the TUI's settings,
	// and never written back.
	cliConfigEnv = "OPENCODE_CLI_CONFIG_CONTENT"
	// sessionEnv names the session whose shell a process runs in.
	sessionEnv = "OPENCODE_SESSION_ID"
)

// dropped are OpenCode's variables no run attn starts gets: the server's
// password, which stays OpenCode's, and those that pick a TUI's client,
// route or story, which would start it as something other than a TUI.
var dropped = []string{
	"OPENCODE_PASSWORD", "OPENCODE_SERVER_PASSWORD", "OPENCODE_CLIENT",
	"OPENCODE_ROUTE", "OPENCODE_DRIVE", "OPENCODE_STORY",
}

// Bounds on the commands of OpenCode's that attn runs, each within the
// wait around it: a start waits 8 s at least for its run, which leaves its
// TUI time to show, and a client 10 s for done or drop, which interrupts
// first. A server of another version is replaced as one starts, and OpenCode
// gives the old one 5 s to stop.
const (
	readyTimeout = 7 * time.Second
	apiTimeout   = 5 * time.Second
	maxCmdStdout = 4 << 10
	maxCmdStderr = 4 << 10
)

// ErrPluginNotCurrent means attn's plugin in OpenCode is missing or another
// attn's, so attn wouldn't see an agent it started.
var ErrPluginNotCurrent = errors.New("attn's plugin in OpenCode is missing or from another attn, so attn wouldn't see this agent: attn install hooks")

var (
	_ harness.Begins     = (*Adapter)(nil)
	_ harness.Interrupts = (*Adapter)(nil)
	_ harness.Readies    = (*Adapter)(nil)
	_ harness.Ending     = (*Adapter)(nil)
	_ harness.Arguments  = (*Adapter)(nil)
	_ harness.Restarts   = (*Adapter)(nil)
	_ harness.Moves      = (*Adapter)(nil)
)

// Launch returns `opencode --session <id>` with what of spec's arguments a
// start carries, in spec's environment as LaunchEnv gives it. The id is
// spec's Resume, else its Begin; a begin also keeps the prompt. The folder
// is the pane's. It refuses, wrapping node.ErrCantStart, an OpenCode it
// can't find or that isn't OpenCode 2, and one whose attn plugin isn't this
// attn's (on a host, wrapping node.ErrNotInstalled and node.ErrNoHooks);
// and, wrapping node.ErrCantBegin, an id that isn't OpenCode's. It refuses a
// first message of attn's (RunSpec.Prompt) too.
func (a *Adapter) Launch(spec node.RunSpec) (harness.Command, error) {
	if err := spec.NoPrompt(a.Name()); err != nil {
		return harness.Command{}, err
	}
	path, err := a.startable()
	if err != nil {
		return harness.Command{}, err
	}
	session := cmp.Or(spec.Resume, spec.Begin)
	if !sessionShape.MatchString(session) {
		return harness.Command{}, fmt.Errorf("%w: OpenCode begins a session only under an id of its own shape", node.ErrCantBegin)
	}
	argv := append([]string{path, "--session", session}, CarriedArgs(spec.Args)...)
	if spec.Resume == "" {
		argv = append(argv, promptOf(spec.Args)...)
	}
	env, replaced := LaunchEnv(spec.Env)
	if replaced {
		a.cfg.Log.Debug("replaced an " + cliConfigEnv + " that isn't a JSON object, to turn OpenCode's tabs off")
	}
	return harness.Command{Argv: argv, Env: env}, nil
}

// startable is the OpenCode a run starts with: found, OpenCode 2 where its
// path tells, and running this attn's plugin, so the run reports.
func (a *Adapter) startable() (string, error) {
	path := a.Path()
	if path == "" && a.cfg.OnHost {
		return "", node.ErrNotInstalled
	}
	if path == "" {
		return "", fmt.Errorf("%w: attn can't find opencode: ATTN_OPENCODE_BIN, config.yaml's harnesses: opencode: path:, or opencode on PATH", node.ErrCantStart)
	}
	if _, err := os.Stat(path); err != nil {
		return "", fmt.Errorf("%w: attn can't find opencode at %s: ATTN_OPENCODE_BIN, config.yaml's harnesses: opencode: path:, or opencode on PATH", node.ErrCantStart, path)
	}
	if v := a.InstalledVersion(path); v != "" && !V2(v) {
		return "", fmt.Errorf("%w: OpenCode %s is older than OpenCode 2, which attn needs", node.ErrCantStart, v)
	}
	err := a.pluginCurrent()
	switch {
	case err != nil && a.cfg.OnHost:
		return "", node.ErrNoHooks
	case err != nil:
		return "", fmt.Errorf("%w: %w", node.ErrCantStart, err)
	}
	return path, nil
}

// pluginCurrent returns nil when attn's plugin in OpenCode's config is the
// one this attn writes: the attn it runs is this one, and its files are
// those this attn writes for that path, as doctor compares them. Else
// ErrPluginNotCurrent.
func (a *Adapter) pluginCurrent() error {
	config := a.placed.Load().config
	attn, err := pluginAttn(config)
	if err != nil {
		a.cfg.Log.Debug("can't read which attn the plugin in OpenCode runs", "err", err)
		return ErrPluginNotCurrent
	}
	files, err := PluginFiles(attn)
	if err != nil {
		return ErrPluginNotCurrent
	}
	state, err := InspectPlugin(config, files)
	if err != nil || state != PluginCurrent || !samePath(attn, a.cfg.Attn) {
		return ErrPluginNotCurrent
	}
	return nil
}

// attnLine begins the line of attn's TUI plugin that names the attn it runs.
const attnLine = "const attn = "

// pluginAttn is the attn that attn's TUI plugin in configDir runs.
func pluginAttn(configDir string) (string, error) {
	f, err := os.Open(filepath.Join(PluginDir(configDir), "tui.js"))
	if err != nil {
		return "", err
	}
	defer f.Close()
	lines := bufio.NewScanner(io.LimitReader(f, 1<<20))
	for lines.Scan() {
		if quoted, ok := strings.CutPrefix(lines.Text(), attnLine); ok {
			var attn string
			if err := json.Unmarshal([]byte(quoted), &attn); err != nil {
				return "", fmt.Errorf("the attn it runs: %w", err)
			}
			return attn, nil
		}
	}
	if err := lines.Err(); err != nil {
		return "", err
	}
	return "", errors.New("it names no attn")
}

// samePath reports whether paths a and b lead to one file.
func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ai, aerr := os.Stat(a)
	bi, berr := os.Stat(b)
	return aerr == nil && berr == nil && os.SameFile(ai, bi)
}

// LaunchEnv returns env as a TUI attn starts gets it: without what ties it
// to another run (Inherited) or the variables in dropped, and with
// OpenCode's tabs off, merged into a JSON object you set in cliConfigEnv.
// replaced says a value that isn't a JSON object was replaced.
func LaunchEnv(env []string) (out []string, replaced bool) {
	inherited := Inherited(env)
	overlay := []byte(`{"tabs":{"mode":"off"}}`)
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		switch {
		case name == cliConfigEnv:
			overlay, replaced = tabsOff(value)
		case !slices.Contains(inherited, name) && !slices.Contains(dropped, name):
			out = append(out, kv)
		}
	}
	return append(out, cliConfigEnv+"="+string(overlay)), replaced
}

// tabsOff returns value, a JSON object of OpenCode's CLI settings, with
// tabs.mode off; one that isn't an object is replaced (replaced true).
func tabsOff(value string) (overlay []byte, replaced bool) {
	var settings map[string]any
	if err := json.Unmarshal([]byte(value), &settings); err != nil || settings == nil {
		settings, replaced = map[string]any{}, true
	}
	tabs, _ := settings["tabs"].(map[string]any)
	if tabs == nil {
		tabs = map[string]any{}
	}
	tabs["mode"] = "off"
	settings["tabs"] = tabs
	out, err := json.Marshal(settings)
	if err != nil {
		return []byte(`{"tabs":{"mode":"off"}}`), true
	}
	return out, replaced
}

// ServerEnv returns env as OpenCode's shared server may start in it: as
// LaunchEnv drops, plus tmux's variables and attn's own, so no shell
// OpenCode runs for any session can reach attn's tmux.
func ServerEnv(env []string) []string {
	inherited := Inherited(env)
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		switch {
		case name == "TMUX", name == "TMUX_PANE", strings.HasPrefix(name, "ATTN_"):
		case slices.Contains(inherited, name), slices.Contains(dropped, name):
		default:
			out = append(out, kv)
		}
	}
	return out
}

// Ready runs `opencode service start`, which starts OpenCode's shared
// server where none runs, in spec's folder and environment as ServerEnv
// gives it, and in a scope of its own where attn runs in a unit whose end
// would end it (Config.Scope). Otherwise the first TUI to start the server would pass it the
// pane's environment, attn's tmux socket with it, and the server runs every
// shell command of a session whose environment it has lost in its own.
func (a *Adapter) Ready(ctx context.Context, spec node.RunSpec) error {
	path, err := a.startable()
	if err != nil {
		return err
	}
	start := procutil.Cmd{
		Path: path, Args: []string{"service", "start"}, Env: ServerEnv(spec.Env), Dir: spec.Dir,
		Timeout: readyTimeout, MaxStdout: maxCmdStdout, MaxStderr: maxCmdStderr,
	}
	if a.cfg.Scope != nil {
		_, err = a.cfg.Scope.Run(ctx, a.cfg.Run, start)
	} else {
		_, err = a.cfg.Run(ctx, start)
	}
	if err != nil {
		a.cfg.Log.Warn("OpenCode's server didn't start, so an agent of it didn't", "err", procutil.ExitCause(err))
	}
	switch {
	case errors.Is(err, procutil.ErrTimeout):
		return fmt.Errorf("%w: OpenCode's server took longer than %s to start: try again in a moment", node.ErrCantStart, readyTimeout)
	case errors.Is(err, procutil.ErrNoScope):
		return fmt.Errorf("%w: OpenCode's server %w", node.ErrCantStart, err)
	case err != nil:
		return fmt.Errorf("%w: OpenCode's server didn't start: %s", node.ErrCantStart, saidBy(err))
	}
	return nil
}

// Interrupt stops session's turn through `opencode api`, only while a
// server that reports holds the session (else node.ErrNoProcess, and
// nothing runs, since `opencode api` would start a server of its own). It
// reports whether a turn was running.
func (a *Adapter) Interrupt(ctx context.Context, session string) (bool, error) {
	out, err := a.api(ctx, session, "POST", "/api/session/"+session+"/interrupt", maxCmdStdout)
	if err != nil {
		return false, err
	}
	var answer struct {
		Interrupted *bool `json:"interrupted"`
	}
	if err := json.NewDecoder(bytes.NewReader(out)).Decode(&answer); err != nil || answer.Interrupted == nil {
		return false, errors.New("opencode api answered something other than whether it interrupted")
	}
	return *answer.Interrupted, nil
}

// api has `opencode api` ask the server that holds session what method and path
// say, and returns its answer, maxStdout bytes at most. Without a server that
// reports it runs nothing.
func (a *Adapter) api(ctx context.Context, session, method, path string, maxStdout int64) ([]byte, error) {
	if !sessionShape.MatchString(session) {
		return nil, errors.New("not an OpenCode session id")
	}
	if _, _, ok := a.Server(session); !ok {
		return nil, fmt.Errorf("%w: OpenCode's server isn't running", node.ErrNoProcess)
	}
	bin := a.Path()
	if bin == "" {
		return nil, fmt.Errorf("%w: attn can't find opencode", node.ErrCantStart)
	}
	out, err := a.cfg.Run(ctx, procutil.Cmd{
		Path: bin, Args: []string{"api", method, path}, Env: ServerEnv(a.placed.Load().env),
		Timeout: apiTimeout, MaxStdout: maxStdout, MaxStderr: maxCmdStderr,
	})
	if err != nil {
		return nil, &saidError{said: "opencode api: " + saidBy(err), err: err}
	}
	return out, nil
}

// saidError is a command of OpenCode's that failed: its words, with what
// OpenCode said, for the agent's events, and the cause it wraps, which the
// log names by procutil.ExitCause, never with OpenCode's words.
type saidError struct {
	said string
	err  error
}

func (e *saidError) Error() string { return e.said }
func (e *saidError) Unwrap() error { return e.err }

// saidBy is err in words: a command's exit with the first line of what it
// said on stderr, else err's own words.
func saidBy(err error) string {
	exit, ok := errors.AsType[*procutil.ExitError](err)
	if !ok {
		return err.Error()
	}
	if line, _, _ := strings.Cut(exit.Stderr, "\n"); line != "" {
		return textutil.Clean(line, maxDetailRunes)
	}
	return fmt.Sprintf("exit status %d", exit.Code)
}

// End is SIGTERM, which OpenCode tears down from as from its terminal
// closing, restoring the terminal's modes.
func (*Adapter) End() (syscall.Signal, time.Duration) {
	return syscall.SIGTERM, model.HarnessWordsOf(ID).ExitWait(nil)
}

// Restarts: a hosted TUI starts again on the installed version in its pane,
// which ends no turn. Where the server runs an older one, starting it (Ready)
// has OpenCode replace it: the server of every OpenCode session.
func (*Adapter) Restarts() {}

// ownServer are the options that have a TUI use another server than the shared
// one, which every TUI that attn starts uses.
var ownServer = []string{"--standalone", "--server"}

// Moves says why the session a TUI started as argv shows can't be opened in attn's
// tmux too: another server than the shared one may be running a turn in it.
func (*Adapter) Moves(argv []string) string {
	if !Matches(argv) {
		return "attn can't tell how its OpenCode was started"
	}
	for _, a := range parse(argv[1:]) {
		if slices.Contains(ownServer, a.name) {
			return "it was started with " + a.name + ", and attn would open it on OpenCode's shared server, where a turn could run twice: quit it there, and u resumes the session in attn's tmux"
		}
	}
	return ""
}

// NewSession mints a session id as OpenCode does (schema/src/identifier.ts,
// descending): ses_, then the creation time in milliseconds times 4096
// plus a counter, bit-inverted and cut to 48 bits, in 12 hex digits, so a
// newer id sorts first; then 14 random base62 characters.
func (a *Adapter) NewSession() string {
	a.mintMu.Lock()
	ms := a.cfg.Now().UnixMilli()
	if ms != a.mintedAt {
		a.mintedAt, a.minted = ms, 0
	}
	a.minted++
	stamp := ^(uint64(ms)*0x1000 + a.minted)
	a.mintMu.Unlock()
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], stamp)
	return "ses_" + hex.EncodeToString(b[2:]) + base62(14)
}

// base62 is n random characters of OpenCode's base62 alphabet.
func base62(n int) string {
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	out := make([]byte, 0, n)
	var buf [32]byte
	for len(out) < n {
		_, _ = rand.Read(buf[:]) // crypto/rand.Read never fails
		for _, c := range buf {
			// 248 is the largest multiple of 62 a byte holds, so each
			// character is as likely as the others.
			if c < 248 && len(out) < n {
				out = append(out, alphabet[c%62])
			}
		}
	}
	return string(out)
}
