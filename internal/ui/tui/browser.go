package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/samsar/attn/internal/textutil"
)

// openerWaitDelay is how long an opener that has exited is waited on for
// its stderr, which a browser it started can hold open for its whole life.
const openerWaitDelay = time.Second

// errNoXdgOpen means Linux has no xdg-open to hand a URL to.
var errNoXdgOpen = errors.New("xdg-open isn't installed")

// openURL opens url in your browser, as the board's own work: the daemon
// never opens anything. Run sets it as the board's browse; tests use a fake.
func openURL(ctx context.Context, url string) error {
	path, err := opener(runtime.GOOS, exec.LookPath)
	if err != nil {
		return err
	}
	return runOpener(ctx, path, url)
}

// opener is the command that hands a URL to the browser on goos: open on
// macOS, xdg-open on Linux, found by lookPath.
func opener(goos string, lookPath func(string) (string, error)) (string, error) {
	switch goos {
	case "darwin":
		return "/usr/bin/open", nil
	case "linux":
		path, err := lookPath("xdg-open")
		if errors.Is(err, exec.ErrNotFound) {
			return "", errNoXdgOpen
		}
		return path, err
	}
	return "", fmt.Errorf("attn opens a browser on macOS and Linux, not %s", goos)
}

// runOpener runs the opener at path on url in the board's environment, and
// says why it failed, from its stderr's first line where it wrote one. It
// isn't put in a process group of its own, or bounded but by ctx: either
// would kill a browser it started, and xdg-open may wait on one. An opener
// that exited well, leaving its stderr to the browser, opened it.
func runOpener(ctx context.Context, path, url string) error {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, path, url) //nolint:gosec // G204: the opener this platform names, given one URL, without a shell
	cmd.Env, cmd.Stderr, cmd.WaitDelay = os.Environ(), &stderr, openerWaitDelay
	err := cmd.Run()
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay):
		return nil
	case stderr.Len() > 0:
		line, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		return fmt.Errorf("%s: %s: %w", filepath.Base(path), textutil.Clean(line, maxOpenerWords), err)
	}
	return fmt.Errorf("%s: %w", filepath.Base(path), err)
}

// maxOpenerWords caps what an opener's stderr says in a toast.
const maxOpenerWords = 160
