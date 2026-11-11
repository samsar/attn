// Package launchd runs the attn daemon as a per-user launchd agent, which
// launchd starts at login and restarts after a crash. It writes the plist
// and drives launchctl's domain verbs (print, enable, bootstrap,
// kickstart, bootout) in the user's GUI domain, never as root.
package launchd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/procutil"
)

// BaseLabel is the default home's agent label. Other homes add a suffix,
// so each home has its own agent.
const BaseLabel = "com.github.samsar.attn.daemon"

// ErrNoGUISession means the user has no desktop login session (only ssh,
// say) for a launchd agent to run in.
var ErrNoGUISession = errors.New("no GUI login session for a launchd agent to run in")

const (
	// exitTimeout is how long launchd waits after SIGTERM: shutdown allows up
	// to 5s for requests, then stops the node.
	exitTimeout = 15 * time.Second
	callTimeout = 10 * time.Second
	maxOutput   = 64 << 10

	// Exit statuses of `launchctl print`.
	exitNoDomain  = 112 // the user has no GUI domain
	exitNoService = 113 // the agent isn't loaded
)

// systemPATH follows claude's own directory in the daemon's PATH.
// launchd's default (/usr/bin:/bin:/usr/sbin:/sbin) lacks Homebrew's,
// where an npm-installed claude finds node.
const systemPATH = "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"

// Options adjust an Agent. The zero value uses the real launchctl and the
// user's agents directory; tests override both.
type Options struct {
	Launchctl string // default /bin/launchctl
	AgentsDir string // default ~/Library/LaunchAgents
	UID       int    // whose GUI domain; default os.Getuid()
	Run       func(context.Context, procutil.Cmd) ([]byte, error)
	Geteuid   func() int // default os.Geteuid
}

type Agent struct {
	label string
	opts  Options
}

// New returns the agent of the home at homePath. defaultHome is ~/.attn,
// whose agent is BaseLabel.
func New(homePath, defaultHome string, opts Options) (*Agent, error) {
	if opts.AgentsDir == "" {
		dir, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("find ~/Library/LaunchAgents: %w", err)
		}
		opts.AgentsDir = filepath.Join(dir, "Library", "LaunchAgents")
	}
	if opts.Launchctl == "" {
		opts.Launchctl = "/bin/launchctl"
	}
	if opts.UID == 0 {
		opts.UID = os.Getuid()
	}
	if opts.Run == nil {
		opts.Run = procutil.Run
	}
	if opts.Geteuid == nil {
		opts.Geteuid = os.Geteuid
	}
	return &Agent{label: label(homePath, defaultHome), opts: opts}, nil
}

// label is BaseLabel for the default home, and for any other BaseLabel
// and 8 hex digits of its path's SHA-256, so installing attn for a second
// home never replaces the first's agent.
func label(homePath, defaultHome string) string {
	if filepath.Clean(homePath) == filepath.Clean(defaultHome) {
		return BaseLabel
	}
	sum := sha256.Sum256([]byte(filepath.Clean(homePath)))
	return BaseLabel + "." + hex.EncodeToString(sum[:4])
}

func (a *Agent) Label() string { return a.label }

// Path is the agent's plist path.
func (a *Agent) Path() string { return filepath.Join(a.opts.AgentsDir, a.label+".plist") }

func (a *Agent) domain() string { return "gui/" + strconv.Itoa(a.opts.UID) }
func (a *Agent) target() string { return a.domain() + "/" + a.label }

// Spec is what the agent runs: `attn daemon` for a home, polling a claude.
type Spec struct {
	// Program is the attn binary's absolute path as installed, not
	// resolved through symlinks, so an upgrade behind one needs no new
	// plist.
	Program string
	Home    string
	// Log receives the daemon's output, its JSON log.
	Log string
	// ClaudeBin is the absolute path of the claude to poll: launchd's
	// PATH wouldn't find ~/.local/bin, where Claude's installer puts it.
	// Its folder starts the daemon's PATH.
	ClaudeBin string
	// ClaudeBinInConfig says config.yaml names ClaudeBin (harnesses:
	// claude: path:), which the daemon reads at startup, so the plist
	// omits ATTN_CLAUDE_BIN, which would override it.
	ClaudeBinInConfig bool
	// ClaudeConfigDir is CLAUDE_CONFIG_DIR, if the installing shell set
	// it.
	ClaudeConfigDir string
}

// Render returns the plist for spec under label:
//
//   - RunAtLoad: loading the agent, at install and every login, starts
//     the daemon.
//   - KeepAlive {SuccessfulExit: false}: launchd restarts a daemon that
//     exits non-zero (a crash), at most every 10s, and leaves one that
//     exits 0 stopped: told to stop, another daemon already serving the
//     home, or refusing to start until the cause is fixed.
//   - ExitTimeOut: see exitTimeout.
//   - StandardOutPath and StandardErrorPath: the daemon's JSON log.
//   - EnvironmentVariables: the home, the claude to poll unless
//     config.yaml names it, Claude's config directory if not the default,
//     and a PATH starting with claude's directory. Nothing else from the
//     installing shell is carried over.
//
// Strings are XML-escaped, the only escaping a plist needs.
func Render(label string, spec Spec) ([]byte, error) {
	var buf bytes.Buffer
	err := plist.Execute(&buf, struct {
		Spec
		Label       string
		PATH        string
		ExitTimeout int
	}{spec, label, filepath.Dir(spec.ClaudeBin) + ":" + systemPATH, int(exitTimeout.Seconds())})
	if err != nil {
		return nil, fmt.Errorf("render the launchd plist: %w", err)
	}
	return buf.Bytes(), nil
}

var plist = template.Must(template.New("plist").Funcs(template.FuncMap{"xml": xmlText}).Parse(
	`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>{{xml .Label}}</string>
	<key>ProgramArguments</key>
	<array>
		<string>{{xml .Program}}</string>
		<string>daemon</string>
	</array>
	<key>WorkingDirectory</key>
	<string>{{xml .Home}}</string>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>ExitTimeOut</key>
	<integer>{{.ExitTimeout}}</integer>
	<key>StandardOutPath</key>
	<string>{{xml .Log}}</string>
	<key>StandardErrorPath</key>
	<string>{{xml .Log}}</string>
	<key>EnvironmentVariables</key>
	<dict>
		<key>ATTN_HOME</key>
		<string>{{xml .Home}}</string>
{{- if not .ClaudeBinInConfig}}
		<key>ATTN_CLAUDE_BIN</key>
		<string>{{xml .ClaudeBin}}</string>
{{- end}}
{{- if .ClaudeConfigDir}}
		<key>CLAUDE_CONFIG_DIR</key>
		<string>{{xml .ClaudeConfigDir}}</string>
{{- end}}
		<key>PATH</key>
		<string>{{xml .PATH}}</string>
	</dict>
</dict>
</plist>
`))

func xmlText(s string) (string, error) {
	var b strings.Builder
	if err := xml.EscapeText(&b, []byte(s)); err != nil {
		return "", err
	}
	return b.String(), nil
}

// Job is launchd's view of the agent.
type Job struct {
	Loaded bool
	// PID is the agent's running daemon, or 0 when none runs (as after
	// it exited 0).
	PID int
}

// Status asks launchd about the agent. A user without a GUI session gets
// ErrNoGUISession, since there is nowhere to load it.
func (a *Agent) Status(ctx context.Context) (Job, error) {
	out, err := a.launchctl(ctx, "print", a.target())
	exit, ok := errors.AsType[*procutil.ExitError](err)
	switch {
	case err == nil:
		return parsePrint(out)
	case ok && exit.Code == exitNoService:
		return Job{}, nil
	case ok && exit.Code == exitNoDomain:
		return Job{}, fmt.Errorf("%w for uid %d: log in to the Mac's desktop and run this again", ErrNoGUISession, a.opts.UID)
	}
	return Job{}, err
}

// parsePrint reads `launchctl print` for a loaded agent. The pid line is
// present only while the daemon runs. Only the service's own properties
// (one tab deep) count; nested blocks such as the environment have their
// own.
func parsePrint(out []byte) (Job, error) {
	job := Job{Loaded: true}
	for line := range strings.Lines(string(out)) {
		if !strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "\t\t") {
			continue
		}
		key, value, _ := strings.Cut(strings.TrimSpace(line), " = ")
		if key != "pid" {
			continue
		}
		pid, err := strconv.Atoi(value)
		if err != nil {
			return Job{}, fmt.Errorf("launchctl print: pid %q: %w", value, err)
		}
		job.PID = pid
	}
	return job, nil
}

// Preflight refuses what Install would, so a caller can check before
// stopping anything: running as root, a spec launchd couldn't run for
// long, or no GUI session (ErrNoGUISession). It changes nothing.
func (a *Agent) Preflight(ctx context.Context, spec Spec) error {
	if err := a.check(spec); err != nil {
		return err
	}
	_, err := a.Status(ctx)
	return err
}

// check refuses running as root (which would install the agent for root),
// relative paths (launchd has no useful directory to resolve them from),
// and a program in a temporary place (go run builds in one), which would
// be gone by the next login.
func (a *Agent) check(spec Spec) error {
	if a.opts.Geteuid() == 0 {
		return errors.New("install the launchd agent as your own user, not root: it is a per-user agent, and attn never needs sudo")
	}
	for name, path := range map[string]string{"daemon": spec.Program, "claude": spec.ClaudeBin} {
		if !filepath.IsAbs(path) {
			return fmt.Errorf("the launchd agent needs the %s's absolute path, not %q", name, path)
		}
	}
	if dir := executable.TemporaryDir(spec.Program); dir != "" {
		return fmt.Errorf("%s is a temporary build under %s, gone by the next login; "+
			"install attn where it stays (make build puts it in ./bin) and run its daemon install", spec.Program, dir)
	}
	return nil
}

// Install writes the plist and loads it, starting the daemon. A loaded
// agent is booted out first so launchd takes the new plist; enable undoes
// an earlier `launchctl disable`.
func (a *Agent) Install(ctx context.Context, spec Spec) error {
	if err := a.check(spec); err != nil {
		return err
	}
	data, err := Render(a.label, spec)
	if err != nil {
		return err
	}
	job, err := a.Status(ctx)
	if err != nil {
		return err
	}
	if job.Loaded {
		if _, err := a.launchctl(ctx, "bootout", a.target()); err != nil {
			return fmt.Errorf("unload the old launchd agent: %w", err)
		}
	}
	if err := a.write(data); err != nil {
		return err
	}
	if _, err := a.launchctl(ctx, "enable", a.target()); err != nil {
		return fmt.Errorf("enable the launchd agent: %w", err)
	}
	if _, err := a.launchctl(ctx, "bootstrap", a.domain(), a.Path()); err != nil {
		return fmt.Errorf("load the launchd agent: %w (`launchctl print %s` says more)", err, a.target())
	}
	return nil
}

// Kickstart has launchd start the loaded agent's daemon now, as at login.
// A running daemon is left alone; to restart, callers stop it first so it
// shuts down gracefully.
func (a *Agent) Kickstart(ctx context.Context) error {
	if _, err := a.launchctl(ctx, "kickstart", a.target()); err != nil {
		return fmt.Errorf("start the launchd agent's daemon: %w", err)
	}
	return nil
}

// Uninstall boots the agent out, stopping its daemon, and removes the
// plist. removed is false when there was nothing to undo.
func (a *Agent) Uninstall(ctx context.Context) (removed bool, err error) {
	job, err := a.Status(ctx)
	if err != nil {
		return false, err
	}
	if job.Loaded {
		if _, err := a.launchctl(ctx, "bootout", a.target()); err != nil {
			return false, fmt.Errorf("unload the launchd agent: %w", err)
		}
	}
	switch err := os.Remove(a.Path()); {
	case err == nil:
		return true, nil
	case !errors.Is(err, fs.ErrNotExist):
		return job.Loaded, fmt.Errorf("remove the launchd agent's plist: %w", err)
	}
	return job.Loaded, nil
}

// write puts the plist in place atomically, so launchd never reads half of
// one.
func (a *Agent) write(data []byte) (err error) {
	//nolint:gosec // G301: ~/Library/LaunchAgents is conventionally 0755, and holds no secrets
	if err := os.MkdirAll(a.opts.AgentsDir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", a.opts.AgentsDir, err)
	}
	tmp, err := os.CreateTemp(a.opts.AgentsDir, "."+a.label+".*.tmp")
	if err != nil {
		return fmt.Errorf("write the launchd plist: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(tmp.Name()))
		}
	}()
	_, werr := tmp.Write(data)
	// launchd refuses a plist others can write; 0644 is the norm.
	if err := errors.Join(werr, tmp.Sync(), tmp.Chmod(0o644), tmp.Close()); err != nil {
		return fmt.Errorf("write the launchd plist: %w", err)
	}
	if err := os.Rename(tmp.Name(), a.Path()); err != nil {
		return fmt.Errorf("place the launchd plist: %w", err)
	}
	return nil
}

// launchctl runs launchctl, bounded and capped like every subprocess.
func (a *Agent) launchctl(ctx context.Context, args ...string) ([]byte, error) {
	out, err := a.opts.Run(ctx, procutil.Cmd{
		Path: a.opts.Launchctl, Args: args, Env: os.Environ(),
		Timeout: callTimeout, MaxStdout: maxOutput, MaxStderr: maxOutput,
	})
	if err != nil {
		return nil, fmt.Errorf("launchctl %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}
