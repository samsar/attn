package terminal

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/samsar/attn/internal/procutil"
)

// Bounds on one osascript run. A script answers in well under a second,
// but the first time attn asks to control an app, macOS holds the script
// until the user answers its permission prompt, which the timeout allows
// for.
const (
	scriptTimeout   = 15 * time.Second
	maxScriptOutput = 4 << 10
)

// osascriptPath is the osascript the board runs. Only the end-to-end test
// overrides it, at link time, with a fake, so no test drives the real
// iTerm2 or Ghostty.
var osascriptPath = "/usr/bin/osascript"

// Scriptable reports whether apps are driven by AppleScript here.
const Scriptable = runtime.GOOS == "darwin"

// Script runs an AppleScript with args, which it reads as `on run argv`,
// and returns its result: Osascript, or a test's fake.
type Script func(ctx context.Context, source string, args ...string) (string, error)

// Osascript runs source with osascript, with a timeout, capped output, and
// its process group killed when cut short. args reach the script only as
// argv, never in its source, so no title or path can become AppleScript.
func Osascript(ctx context.Context, source string, args ...string) (string, error) {
	out, err := procutil.Run(ctx, osascriptCmd(source, args))
	return strings.TrimSpace(string(out)), err
}

// osascriptCmd builds the osascript command running source with args:
// each script line as its own -e, then the args. osascript parses options
// from the front, so the first arg must not start with a dash; the
// adapters pass an absolute path first.
func osascriptCmd(source string, args []string) procutil.Cmd {
	argv := make([]string, 0, 2*strings.Count(source, "\n")+2+len(args))
	for line := range strings.Lines(source) {
		argv = append(argv, "-e", strings.TrimSuffix(line, "\n"))
	}
	return procutil.Cmd{
		Path:      osascriptPath,
		Args:      append(argv, args...),
		Env:       scriptEnv(os.Environ()),
		Timeout:   scriptTimeout,
		MaxStdout: maxScriptOutput,
		MaxStderr: maxScriptOutput,
	}
}

// scriptVars are the board's environment variables osascript gets, besides
// the locale's (LC_*): LANG and CoreFoundation's text encoding decode the
// args, which can hold any title, and the rest are what any process
// expects.
var scriptVars = []string{"HOME", "USER", "LOGNAME", "PATH", "TMPDIR", "LANG", "__CF_USER_TEXT_ENCODING"}

// scriptEnv filters env for osascript. Nothing else passes, since the
// board's environment can hold tokens a system binary has no use for.
func scriptEnv(env []string) []string {
	var kept []string
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if slices.Contains(scriptVars, name) || strings.HasPrefix(name, "LC_") {
			kept = append(kept, kv)
		}
	}
	return kept
}

// Results of a focusing or opening script other than the id the app gave
// the tab.
const (
	resultNone    = "none"    // no tab matched, or the app isn't running
	resultSeveral = "several" // more than one tab matched; it focused none
	// resultFocused and resultOpened: it focused or opened a tab but could
	// read no id.
	resultFocused = "focused"
	resultOpened  = "opened"
	// resultTyped: it typed a line into a tab.
	resultTyped = "typed"
)

// Focused interprets a focusing script's result for app, returning Focus's
// errors: the id the app gives the focused tab, or "" if it read none
// ("focused"); ErrNotFound when no tab matched ("none"), ErrAmbiguous when
// several did ("several"); or why running it failed.
func Focused(app, out string, err error) (string, error) {
	switch {
	case err != nil:
		return "", failed(app, err)
	case out == resultNone:
		return "", fmt.Errorf("%s: %w", app, ErrNotFound)
	case out == resultSeveral:
		return "", fmt.Errorf("%s: %w", app, ErrAmbiguous)
	}
	return idOf(app, out, resultFocused)
}

// Opened interprets an opening script's result for app, returning
// OpenTab's and Split's errors: the id the app gave the new terminal, or
// "" if it read none ("opened"); ErrNotFound when it found no board to
// open beside ("none"); or why running it failed, as for Focused.
func Opened(app, out string, err error) (string, error) {
	switch {
	case err != nil:
		return "", failed(app, err)
	case out == resultNone:
		return "", fmt.Errorf("%s: %w", app, ErrNotFound)
	}
	return idOf(app, out, resultOpened)
}

// Typed interprets a typing script's result for app, returning Type's
// error: nil once it typed ("typed"); ErrNotFound when no tab matched
// ("none"); or why running it failed, as for Focused.
func Typed(app, out string, err error) error {
	switch {
	case err != nil:
		return failed(app, err)
	case out == resultNone:
		return fmt.Errorf("%s: %w", app, ErrNotFound)
	case out != resultTyped:
		return fmt.Errorf("%s answered %q: %w", app, out, ErrFailed)
	}
	return nil
}

// idOf returns the id in out from a successful script, or "" for done,
// its word for having read none. An id is one word, whatever the app makes
// it; any other answer is ErrFailed.
func idOf(app, out, done string) (string, error) {
	switch {
	case out == done:
		return "", nil
	case out == "" || strings.ContainsFunc(out, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }):
		return "", fmt.Errorf("%s answered %q: %w", app, out, ErrFailed)
	}
	return out, nil
}

// failed classifies a script failure for app: macOS not letting it
// control the app, or anything else.
func failed(app string, err error) error {
	if notPermitted(err) {
		return fmt.Errorf("%s: %w: %w", app, ErrNotPermitted, err)
	}
	return fmt.Errorf("ask %s: %w: %w", app, ErrFailed, err)
}

// notPermitted reports whether osascript failed because macOS didn't let
// it control the app: the user said no (-1743), or it couldn't ask (-1744).
func notPermitted(err error) bool {
	n, ok := ErrorNumber(err)
	return ok && (n == -1743 || n == -1744)
}

// scriptError matches how osascript ends an AppleScript error message:
// "execution error: iTerm2 got an error: Can’t get window 1. (-1728)".
var scriptError = regexp.MustCompile(`\((-?[0-9]+)\)$`)

// ErrorNumber returns the AppleScript error number a script failed with,
// if any: -1728 when what it asked for wasn't there, -600 when the app quit
// meanwhile, and so on. It identifies the failure without the error's own
// words.
func ErrorNumber(err error) (int, bool) {
	exit, ok := errors.AsType[*procutil.ExitError](err)
	if !ok {
		return 0, false
	}
	m := scriptError.FindStringSubmatch(exit.Stderr)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil
}
