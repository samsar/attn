package rex

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/procutil"
)

// Bounds on one run of Rex's CLI. It answers in about 20 ms, each call a
// request to Rex's server over its socket, so one taking seconds is stuck.
// A call ends at callTimeout or the caller's deadline, whichever is
// sooner, since procutil.Run's timeout runs under the caller's context. A
// stuck call can thus end before the caller's overall bound (Enter's 5s),
// and the board's message about it names no time.
const (
	callTimeout = 3 * time.Second
	maxOutput   = 1 << 20
)

// The CLI's exit statuses: 3 means what it was asked for (a session, a
// block) isn't there; 4 means no server runs, and --autostart=false starts
// none.
const (
	exitNotFound = 3
	exitNoServer = 4
)

// noAutostart keeps every call from starting a server: a call to a Rex
// that isn't running fails at once (exitNoServer) instead of starting an
// empty one.
const noAutostart = "--autostart=false"

// bundleID is Rex's app, which open brings to the front.
const bundleID = "com.superlogical.rex"

// openPath is the open the board runs to bring Rex's app to the front.
var openPath = "/usr/bin/open"

// Run runs Rex's CLI with args, never starting a server, and returns its
// stdout: CLI.Run, or a test's fake. A failure is the CLI's exit status
// and output (procutil.ExitError), or why it couldn't run.
type Run func(ctx context.Context, args ...string) ([]byte, error)

// CLI is Rex's CLI, by its absolute path (Path).
type CLI struct {
	Path string
}

// Run runs the CLI with args, never starting a server, directly by path
// with no shell, so each argument arrives as one word whatever it holds;
// with a timeout, capped output, and only the environment variables any
// process expects, without the board's Rex pane, since each call names
// its session and block itself.
func (c CLI) Run(ctx context.Context, args ...string) ([]byte, error) {
	if c.Path == "" {
		return nil, fmt.Errorf("find %s's CLI: %w", app, fs.ErrNotExist)
	}
	return procutil.Run(ctx, procutil.Cmd{
		Path:      c.Path,
		Args:      append([]string{noAutostart}, args...),
		Env:       cliEnv(os.Environ()),
		Timeout:   callTimeout,
		MaxStdout: maxOutput,
		MaxStderr: maxOutput,
	})
}

// cliVars are the board's environment variables the CLI gets, besides the
// locale's (LC_*): HOME, by which it finds the server's socket, and what
// any process expects. Never REX_SESSION, REX_BLOCK or REX_CLIENT, which
// it would take as the session, block or app a call is about when the
// call names none.
var cliVars = []string{"HOME", "USER", "LOGNAME", "PATH", "TMPDIR", "LANG", "__CF_USER_TEXT_ENCODING"}

// cliEnv filters env for the CLI.
func cliEnv(env []string) []string {
	var kept []string
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if slices.Contains(cliVars, name) || strings.HasPrefix(name, "LC_") {
			kept = append(kept, kv)
		}
	}
	return kept
}

// Activate brings Rex's app to the front, as the Dock would, with open -b,
// which needs no macOS permission.
func Activate(ctx context.Context) error {
	_, err := procutil.Run(ctx, procutil.Cmd{
		Path:      openPath,
		Args:      []string{"-b", bundleID},
		Env:       cliEnv(os.Environ()),
		Timeout:   callTimeout,
		MaxStdout: maxOutput,
		MaxStderr: maxOutput,
	})
	if err != nil {
		return fmt.Errorf("bring %s to the front: %w", app, err)
	}
	return nil
}

// serverCLI is where Rex installs its server under the user's home; its
// bundle holds the CLI (Versions/Current is the one that runs).
const serverCLI = "Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app/Contents/MacOS/rex"

// Path returns the first executable Rex CLI among: REX_BIN_DIR, which Rex's
// server sets to the CLI's folder in every pane, used only when the board
// runs in Rex (inRex), since a process elsewhere may have inherited a
// stale one; Rex's server install under HOME; then rex on PATH, via
// lookPath. PATH comes last because a rex there may be another program.
// It returns "" if there is none, and the board then has no Rex to ask.
func Path(inRex bool, getenv func(string) string, lookPath func(string) (string, error)) string {
	var candidates []string
	if dir := getenv("REX_BIN_DIR"); inRex && filepath.IsAbs(dir) {
		candidates = append(candidates, filepath.Join(dir, "rex"))
	}
	if home := getenv("HOME"); filepath.IsAbs(home) {
		candidates = append(candidates, filepath.Join(home, serverCLI))
	}
	for _, path := range candidates {
		if executable(path) {
			return path
		}
	}
	if path, err := lookPath("rex"); err == nil && filepath.IsAbs(path) {
		return path
	}
	return ""
}

// executable reports whether path is a file someone may run.
func executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

// notRunning reports whether err means Rex's CLI found no server, or isn't
// installed: no Rex to ask, nothing hung.
func notRunning(err error) bool {
	if exit, ok := errors.AsType[*procutil.ExitError](err); ok {
		return exit.Code == exitNoServer
	}
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, exec.ErrNotFound)
}

// notFound reports whether err means Rex has no such session or block.
func notFound(err error) bool {
	exit, ok := errors.AsType[*procutil.ExitError](err)
	return ok && exit.Code == exitNotFound
}
