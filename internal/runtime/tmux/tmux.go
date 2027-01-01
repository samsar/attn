// Package tmux is the runtime attn hosts agents in (see
// docs/architecture.md): a private tmux server on a socket in ATTN_HOME,
// reading only attn's configuration, so it is invisible: no prefix, no
// status bar, one detach key. Each run is a session named by its run id,
// whose single pane's process is the agent itself (see launch.go). The
// server outlives the daemon and every client; attn finds its runs again
// by listing it.
//
// When it starts the server, attn resolves tmux to its real path (for
// Homebrew, the versioned Cellar path) and records it, and runs every
// client with that binary while the server lives, so an upgrade can't pair
// a running server with clients of another version.
package tmux

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/runtime/tmux/own"
)

// Bounds on one tmux command: a local server answers in milliseconds, and
// the longest output is a session listing.
const (
	commandTimeout = 5 * time.Second
	maxStdout      = 1 << 20
	maxStderr      = 64 << 10
	// dialTimeout bounds the check that a server answers on the socket.
	dialTimeout = time.Second
	// scopeTimeout bounds starting the server in its scope: systemd-run
	// waits on the user's manager before tmux runs.
	scopeTimeout = 10 * time.Second
)

// Names in the server's directory. The socket name is no longer than the
// daemon's (attn.sock), so if the daemon socket fits the system's path
// limit (home.ValidateSocketPath), this one fits too.
const (
	socketName = "sock"
	configName = "tmux.conf"
	// recordName holds the path of the tmux that started the server.
	recordName = "binary"
	// ownName is the folder attn's own tmux is unpacked under.
	ownName = "own"
)

// runOption is the session option holding a run's id; a session without
// it isn't an attn run.
const runOption = "@attn_run"

// runIDPattern limits run ids, which name a session and a file.
var runIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

var (
	// ErrNoServer means no tmux server answers on attn's socket.
	ErrNoServer  = errors.New("attn's tmux server isn't running")
	ErrNoSession = errors.New("no such run in attn's tmux")
	// ErrNotShown means the caller is in a pane of attn's tmux that no
	// terminal shows, so there is no terminal to switch to the run.
	ErrNotShown = errors.New("no terminal shows this pane of attn's tmux")
	// ErrNoClient means the target terminal is no longer attached to
	// attn's tmux.
	ErrNoClient = errors.New("that terminal no longer shows attn's tmux")
)

// Options configure a Server. The function fields are test seams; New
// fills in real ones when they are nil.
type Options struct {
	// Env is the caller's environment; tmux gets only HOME, USER and
	// LOGNAME from it, because a server bases every pane's environment on
	// the one it started with.
	Env []string
	// Exec is the command a pane runs, with its run file's path appended,
	// to become the run (attn exec-run, which calls ExecRun). It must
	// begin with an absolute path.
	Exec []string
	// LookPaths lists each file named file on PATH that may be run, in
	// PATH's order; nil walks this process's PATH.
	LookPaths func(file string) []string
	// Homebrew lists more places to look for tmux, since a daemon launchd
	// runs has no Homebrew directory on its PATH. Empty off macOS.
	Homebrew []string
	// Own is the tmux this attn carries, run where none of those will do;
	// nil means own.Embedded, which only the Linux builds have.
	Own func() (own.Tmux, bool)
	Run func(context.Context, procutil.Cmd) ([]byte, error)
	// Verify reports whether path is a tmux on disk. nil uses the real -V
	// check; tests that fake Run set their own.
	Verify func(ctx context.Context, path string) bool
	// Scope, where set, is the command the server starts under, so it
	// lives in a cgroup of its own and outlives what started it; nil
	// starts it as a child of this process's session.
	Scope *procutil.Scope
}

// Server is attn's tmux server, kept in dir with its socket, configuration
// and binary record. Its methods are safe for concurrent use.
type Server struct {
	dir  string
	opts Options
	env  []string
	// mu serializes starting runs and ending the server, so whether a
	// server runs, which tmux starts it, and its record stay in agreement.
	mu sync.Mutex
	// verifyMu guards verified, the recorded binary whose -V attn checked,
	// and fallbackPath/fallbackAt when the recorded binary is gone.
	verifyMu     sync.Mutex
	verified     string
	fallbackPath string
	fallbackAt   time.Time
}

// fallbackBinaryTTL bounds how long a fallback tmux binary discovery is cached
// when the recorded binary is missing.
const fallbackBinaryTTL = 30 * time.Second

// clientsSep separates list-sessions output from list-clients output in
// ListWithClients. It does not start with '-' (so tmux won't parse it as a
// flag) and cannot appear in sessionFormat (4 space-separated tokens).
const clientsSep = "ATTN_CLIENTS"

// New returns the server kept in dir, which needn't exist yet.
func New(dir string, opts Options) *Server {
	if opts.LookPaths == nil {
		opts.LookPaths = lookPaths
	}
	if opts.Homebrew == nil && runtime.GOOS == "darwin" {
		// Homebrew's link on Apple silicon, then on Intel Macs.
		opts.Homebrew = []string{"/opt/homebrew/bin/tmux", "/usr/local/bin/tmux"}
	}
	if opts.Own == nil {
		opts.Own = own.Embedded
	}
	if opts.Run == nil {
		opts.Run = procutil.Run
	}
	s := &Server{dir: dir, opts: opts, env: tmuxEnv(opts.Env)}
	if s.opts.Verify == nil {
		s.opts.Verify = s.verifyTmux
	}
	return s
}

// Socket is the server's socket (tmux -S).
func (s *Server) Socket() string { return filepath.Join(s.dir, socketName) }

// ConfigFile is the configuration the server reads (tmux -f).
func (s *Server) ConfigFile() string { return filepath.Join(s.dir, configName) }

func (s *Server) recordFile() string { return filepath.Join(s.dir, recordName) }

func (s *Server) ownDir() string { return filepath.Join(s.dir, ownName) }

// Spec is a run for the server to host.
type Spec struct {
	// ID is the run id (letters, digits and dashes); it names the session.
	ID string
	// Harness is the id of the run's harness, which says how a run
	// replacing it waits for it to end (ExecRun).
	Harness string
	// Dir is the absolute directory the run starts in.
	Dir string
	// Argv is the command; Argv[0] is an absolute path.
	Argv []string
	// Env is the run's environment. tmux's values replace those it sets
	// for a pane (TERM and kin, TMUX, TMUX_PANE), and variables naming the
	// requesting terminal are dropped (PaneKeeps).
	Env []string
	// Quits says its program quits on ctrl+c, and then ends what it began,
	// which a hangup would leave running (quit.go).
	Quits bool
	// Typing says to note whether something is typed at its prompt that wasn't
	// sent (typing.go), for a run attn types to by itself.
	Typing bool
	// Replaces, for Respawn only, is the process now in the pane, which
	// the new run waits out. Note is a line printed on the pane before the
	// run starts, once any replaced process has exited.
	Replaces Process
	Note     string
}

// Process identifies one process unambiguously: its pid and its start time
// as the kernel reports it.
type Process struct {
	PID   int
	Start time.Time
}

func (spec Spec) check() error {
	switch {
	case !runIDPattern.MatchString(spec.ID):
		return fmt.Errorf("run id %q: letters, digits and dashes only", spec.ID)
	case !filepath.IsAbs(spec.Dir):
		return fmt.Errorf("run %s: its folder %q isn't absolute", spec.ID, spec.Dir)
	case len(spec.Argv) == 0 || !filepath.IsAbs(spec.Argv[0]):
		return fmt.Errorf("run %s: its command must begin with an absolute path", spec.ID)
	}
	return nil
}

// Create starts spec's run in its own session, starting the server first
// if none runs, and returns the hosting server. It is idempotent per run
// id. If a server answers at first and then stops, Create returns
// ErrNoServer rather than start a new one, which could run the run twice.
// The run's values reach the pane in a file (launch.go), not tmux's
// command line.
func (s *Server) Create(ctx context.Context, spec Spec) (Host, error) {
	if err := spec.check(); err != nil {
		return Host{}, err
	}
	if len(s.opts.Exec) == 0 || !filepath.IsAbs(s.opts.Exec[0]) {
		return Host{}, fmt.Errorf("start run %s: attn's tmux has no command to start runs with", spec.ID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// A pane that never started leaves its run file, and the environment in
	// it, behind. Sweep here, not only in writeLaunch: a run already hosted
	// returns before writing one.
	if err := s.sweepLaunches(); err != nil {
		return Host{}, err
	}
	bin, running, err := s.creator(ctx)
	if err != nil {
		return Host{}, err
	}
	switch host, has, err := s.hosting(ctx, bin, spec.ID); {
	case errors.Is(err, ErrNoServer) && !running:
		// No server: new-session starts one.
	case err != nil:
		return Host{}, err
	case has:
		return host, nil
	}
	file, err := s.writeLaunch(spec)
	if err != nil {
		return Host{}, fmt.Errorf("write run %s's file: %w", spec.ID, err)
	}
	// Arguments go through literal because tmux ends a command at a
	// trailing ";". ExecRun moves the pane to the run's directory. -P
	// prints the server, which may be the one this command started.
	args := []string{"new-session", "-d", "-P", "-F", serverFormat, "-s", spec.ID, "--"}
	for _, a := range append(slices.Clone(s.opts.Exec), file) {
		args = append(args, literal(a))
	}
	// One command list, so the option is set even on a run that exits at
	// once.
	args = append(args, ";", "set-option", "-t", paneTarget(spec.ID), runOption, spec.ID)
	args = append(args, scrollKeys(spec)...)
	if spec.Typing {
		args = append(args, noteTyping(spec.ID)...)
	}
	if spec.Quits {
		args = append(args, setQuits(spec.ID)...)
	}
	start := s.tmux
	if !running && s.opts.Scope != nil {
		start = s.scoped
	}
	out, err := start(ctx, bin, args...)
	if err != nil {
		return Host{}, errors.Join(fmt.Errorf("start run %s in attn's tmux: %w", spec.ID, err), removeFile(file))
	}
	return hostOf(out)
}

// scoped runs a tmux command that starts the server under Options.Scope:
// the scope's own failure is procutil.ErrNoScope, with nothing started;
// tmux's is as tmux said it.
func (s *Server) scoped(ctx context.Context, bin string, command ...string) ([]byte, error) {
	out, err := s.opts.Scope.Run(ctx, s.opts.Run, procutil.Cmd{
		Path:      bin,
		Args:      s.args(command...),
		Env:       s.env,
		Dir:       s.dir,
		Timeout:   scopeTimeout,
		MaxStdout: maxStdout,
		MaxStderr: maxStderr,
	})
	if errors.Is(err, procutil.ErrNoScope) {
		return nil, fmt.Errorf("attn's tmux server %w", err)
	}
	return out, err
}

// hosting returns the server bin reaches and whether it hosts a session
// named exactly id. It lists sessions in the same command that identifies
// the server, so both answers come from one server. Listing is used
// because a command targeting a missing session fails with messages that
// vary (e.g. "no current target" on a server with no sessions).
func (s *Server) hosting(ctx context.Context, bin, id string) (Host, bool, error) {
	out, err := s.tmux(ctx, bin, "display-message", "-p", serverFormat, ";", "list-sessions", "-F", "#{session_name}")
	switch {
	case unreachable(err):
		return Host{}, false, noServer(ctx)
	case err != nil:
		return Host{}, false, fmt.Errorf("look for run %s in attn's tmux: %w", id, err)
	}
	server, sessions, _ := strings.Cut(strings.TrimSuffix(string(out), "\n"), "\n")
	host, err := hostOf([]byte(server))
	if err != nil {
		return Host{}, false, err
	}
	return host, slices.Contains(strings.Split(sessions, "\n"), id), nil
}

// creator returns the tmux for Create and whether a server already runs:
// the running server's client, or else the tmux installed now, recorded
// before it starts the server. It writes the configuration first.
func (s *Server) creator(ctx context.Context) (string, bool, error) {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return "", false, fmt.Errorf("create attn's tmux directory: %w", err)
	}
	if err := writeFile(s.ConfigFile(), []byte(config)); err != nil {
		return "", false, fmt.Errorf("write attn's tmux configuration: %w", err)
	}
	if s.alive(ctx) {
		c, err := s.client(ctx)
		return c.Path, true, err
	}
	b, err := s.Find(ctx)
	if err != nil {
		return "", false, err
	}
	if err := writeFile(s.recordFile(), []byte(b.Path+"\n")); err != nil {
		return "", false, fmt.Errorf("record the tmux that starts attn's server: %w", err)
	}
	s.pruneOwn(b.Path)
	return b.Path, false, nil
}

// pruneOwn removes the tmuxes of attn's own that neither the record, now
// recorded, nor a process names: an older attn's, or any once the system's
// will do.
func (s *Server) pruneOwn(recorded string) {
	if dir, err := filepath.EvalSymlinks(s.ownDir()); err == nil {
		own.Prune(dir, recorded, platform.RunFiles)
	}
}

// Session is a hosted run. PID is the pane's process, the agent; Attached
// means a terminal shows it.
type Session struct {
	ID       string
	PID      int
	Attached bool
}

// Host identifies a server by pid and start time; a later server never
// has both.
type Host struct {
	PID     int
	Started time.Time
}

// Listing is the server, its tmux version, the client binary, and its
// runs.
type Listing struct {
	Host
	Version  string
	Client   Client
	Sessions []Session
}

// List's formats: one line for the server, then one per session. Fields are
// space-separated, since tmux writes a tab as "_" to a client without a
// UTF-8 locale, as attn's are; no field of a run holds a space.
// list-sessions, unlike list-panes -a, prints nothing without error on a
// server with no sessions.
const (
	serverFormat  = "#{pid} #{start_time} #{version}"
	sessionFormat = "#{session_name} #{" + runOption + "} #{pane_pid} #{session_attached}"
)

// List returns the server and its runs. It returns ErrNoServer when none
// runs, but not once ctx has ended, since a slow server may still be there.
// It also sets exit-empty off, which tmux reads only at server start, so a
// server started by an older attn doesn't end with its last run and make
// an exited agent look lost with its server.
func (s *Server) List(ctx context.Context) (Listing, error) {
	l, _, err := s.list(ctx, false)
	return l, err
}

// ListWithClients returns the same Listing as List together with the attached
// clients (same as Clients) in a single tmux invocation.
func (s *Server) ListWithClients(ctx context.Context) (Listing, []Viewer, error) {
	return s.list(ctx, true)
}

func (s *Server) list(ctx context.Context, withClients bool) (Listing, []Viewer, error) {
	if !s.alive(ctx) {
		return Listing{}, nil, noServer(ctx)
	}
	c, err := s.client(ctx)
	if err != nil {
		return Listing{}, nil, err
	}
	args := []string{"set-option", "-s", "exit-empty", "off", ";",
		"display-message", "-p", serverFormat, ";", "list-sessions", "-F", sessionFormat}
	if withClients {
		args = append(args, ";", "display-message", "-p", clientsSep, ";", "list-clients", "-F", viewerFormat)
	}
	out, err := s.tmux(ctx, c.Path, args...)
	switch {
	case err != nil && !s.alive(ctx):
		return Listing{}, nil, noServer(ctx) // it ended while we asked
	case err != nil:
		return Listing{}, nil, fmt.Errorf("list attn's tmux: %w", err)
	}
	server, rest, _ := strings.Cut(strings.TrimSuffix(string(out), "\n"), "\n")
	l, err := listingOf(server)
	if err != nil {
		return Listing{}, nil, err
	}
	l.Client = c
	sessions, clientsOut := rest, ""
	if withClients {
		if before, after, ok := strings.Cut(rest, clientsSep+"\n"); ok {
			sessions, clientsOut = before, after
		} else if before, ok := strings.CutSuffix(rest, clientsSep); ok {
			sessions = before
		}
	}
	for line := range strings.SplitSeq(sessions, "\n") {
		f := strings.Split(line, " ")
		if len(f) != 4 || f[1] != f[0] {
			continue // not a run attn started
		}
		pid, err := strconv.Atoi(f[2])
		if err != nil {
			continue
		}
		l.Sessions = append(l.Sessions, Session{ID: f[0], PID: pid, Attached: f[3] != "0"})
	}
	var viewers []Viewer
	if withClients && clientsOut != "" {
		viewers = viewersIn([]byte(clientsOut))
	}
	return l, viewers, nil
}

// listingOf parses a line in serverFormat.
func listingOf(line string) (Listing, error) {
	f := strings.Split(line, " ")
	if len(f) != 3 {
		return Listing{}, fmt.Errorf("list attn's tmux: it said %q of itself", line)
	}
	pid, perr := strconv.Atoi(f[0])
	started, serr := strconv.ParseInt(f[1], 10, 64)
	if perr != nil || serr != nil || pid <= 0 {
		return Listing{}, fmt.Errorf("list attn's tmux: it said %q of itself", line)
	}
	return Listing{PID: pid, Started: time.Unix(started, 0), Version: f[2]}, nil
}

func hostOf(out []byte) (Host, error) {
	l, err := listingOf(strings.TrimSpace(string(out)))
	return l.Host, err
}

// EndIdle ends the server if it hosts no sessions at all and reports
// whether it did. The server never ends on its own (exit-empty off), so a
// missing server means it was stopped and its runs were lost, not exited.
// EndIdle holds Create's lock so a run starting meanwhile isn't ended.
func (s *Server) EndIdle(ctx context.Context) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.alive(ctx) {
		return false, nil
	}
	c, err := s.client(ctx)
	if err != nil {
		return false, err
	}
	out, err := s.tmux(ctx, c.Path, "list-sessions", "-F", "#{session_name}")
	switch {
	case err != nil && !s.alive(ctx):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("list attn's tmux: %w", err)
	case len(bytes.TrimSpace(out)) > 0:
		return false, nil
	}
	if _, err := s.tmux(ctx, c.Path, "kill-server"); err != nil && s.alive(ctx) {
		return false, fmt.Errorf("end attn's tmux server: %w", err)
	}
	return true, nil
}

// Kill ends run id's session; its process gets a hangup, as from a closing
// terminal. A run that isn't hosted is no error. It returns ErrNoServer
// when no server answers; a busy server may still host it, so the caller
// retries.
func (s *Server) Kill(ctx context.Context, id string) error {
	if !runIDPattern.MatchString(id) {
		return fmt.Errorf("run id %q: letters, digits and dashes only", id)
	}
	if !s.alive(ctx) {
		return noServer(ctx)
	}
	c, err := s.client(ctx)
	if err != nil {
		return err
	}
	_, err = s.tmux(ctx, c.Path, "kill-session", "-t", sessionTarget(id))
	if err == nil {
		return nil
	}
	switch _, has, herr := s.hosting(ctx, c.Path, id); {
	case herr == nil && !has:
		return nil // it ended meanwhile, or wasn't there
	case errors.Is(herr, ErrNoServer):
		return herr
	}
	return fmt.Errorf("end run %s in attn's tmux: %w", id, err)
}

// Has reports whether the server on the socket hosts run id, and which
// server that is: a run missing from its original server means the agent
// exited, but a newer server never had it. It returns ErrNoServer when no
// server answers, which says nothing about the run.
func (s *Server) Has(ctx context.Context, id string) (Host, bool, error) {
	if !s.alive(ctx) {
		return Host{}, false, noServer(ctx)
	}
	c, err := s.client(ctx)
	if err != nil {
		return Host{}, false, err
	}
	return s.hosting(ctx, c.Path, id)
}

// tmux's client exits 1 both when it reaches no server and when the server
// refuses a command; only these stderr prefixes tell the first apart. Any
// other wording is treated as an error, never as a run gone.
const (
	saysNoServer  = "no server running on "
	saysNoConnect = "error connecting to "
)

// unreachable reports whether err is tmux's client finding no server on
// the socket.
func unreachable(err error) bool {
	exit, ok := errors.AsType[*procutil.ExitError](err)
	return ok && (strings.HasPrefix(exit.Stderr, saysNoServer) || strings.HasPrefix(exit.Stderr, saysNoConnect))
}

// Viewer is a terminal showing a run: a tmux client, by its tty
// (/dev/ttys012) and process (the exec'd attn attach), and the run shown.
// The rest is what attn attach noted (SetViewer):
//   - ID is the terminal app's id for the tab.
//   - Beside is the tty of the board it was opened from; equal to TTY in a
//     board's own tab (InBoard).
//   - Tab is the app's window and tab (iTerm2's w0t2, model.ITermTab; a Rex
//     window id), which tells a split from another tab.
//   - Ref is the id attn attach was run with. It survives moves to other
//     runs because iTerm2's ⌘D reruns that command line in a split.
type Viewer struct {
	TTY    string
	PID    int
	Run    string
	ID     string
	Beside string
	Tab    string
	Ref    string
}

// InBoard reports whether v is a board's own tab (attn attach --board),
// where the board shows the run in place of itself.
func (v Viewer) InBoard() bool { return v.Beside != "" && v.Beside == v.TTY }

// SplitOf reports whether v is the split beside the board on tty board.
func (v Viewer) SplitOf(board string) bool { return board != "" && v.Beside == board && v.TTY != board }

// Place is where v is by its note: a board's own tab, a board's split, or
// any other terminal (a tab).
func (v Viewer) Place() model.Place {
	switch {
	case v.InBoard():
		return model.PlaceBoard
	case v.Beside != "":
		return model.PlaceSplit
	}
	return model.PlaceTab
}

// viewerOption is the session option holding the note of the last
// terminal attached (Viewer.note): space-separated, "-" for an empty field.
// A session keeps only one, so earlier clients go unnoted. The pid keeps a
// note from applying to a later client that reuses a closed tab's tty.
// Notes from older attns have four fields (no Tab or Ref) or five (no
// Ref); any other shape is ignored.
const viewerOption = "@attn_viewer"

// viewerFormat is list-clients' line per client. Session fields are those
// of the client's own session.
const viewerFormat = "#{client_tty} #{client_pid} #{session_name} #{" + runOption + "} #{" + viewerOption + "}"

// Viewers lists the terminals showing run id. It returns ErrNoServer when
// no server runs and ErrNoSession when the run isn't hosted.
func (s *Server) Viewers(ctx context.Context, id string) ([]Viewer, error) {
	if !s.alive(ctx) {
		return nil, noServer(ctx)
	}
	c, err := s.client(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.tmux(ctx, c.Path, "list-clients", "-t", sessionTarget(id), "-F", viewerFormat)
	if err != nil {
		if !s.alive(ctx) {
			return nil, noServer(ctx) // it ended while we asked
		}
		if _, has, herr := s.hosting(ctx, c.Path, id); herr == nil && !has {
			return nil, fmt.Errorf("%w: %s", ErrNoSession, id)
		}
		return nil, fmt.Errorf("list the terminals showing run %s: %w", id, err)
	}
	return viewersIn(out), nil
}

// Clients lists the terminals showing any run. Like List, it returns
// ErrNoServer when no server runs, but not once ctx has ended.
func (s *Server) Clients(ctx context.Context) ([]Viewer, error) {
	if !s.alive(ctx) {
		return nil, noServer(ctx)
	}
	c, err := s.client(ctx)
	if err != nil {
		return nil, err
	}
	return s.clients(ctx, c.Path)
}

// Title is the title run id gives its terminal, which every terminal showing
// it takes (config's set-titles-string), "" for a run it doesn't host. It
// returns ErrNoServer when no server runs.
func (s *Server) Title(ctx context.Context, id string) (string, error) {
	if !s.alive(ctx) {
		return "", noServer(ctx)
	}
	c, err := s.client(ctx)
	if err != nil {
		return "", err
	}
	// -u, or tmux prints what isn't ASCII as _.
	out, err := s.opts.Run(ctx, procutil.Cmd{
		Path: c.Path, Args: append([]string{"-u"}, s.args("display-message", "-p", "-t", paneTarget(id), "#{pane_title}")...),
		Env: s.env, Dir: s.dir, Timeout: commandTimeout, MaxStdout: maxStdout, MaxStderr: maxStderr,
	})
	if err != nil {
		return "", fmt.Errorf("read the title of run %s: %w", id, err)
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

func (s *Server) clients(ctx context.Context, bin string) ([]Viewer, error) {
	out, err := s.tmux(ctx, bin, "list-clients", "-F", viewerFormat)
	if err != nil {
		if !s.alive(ctx) {
			return nil, noServer(ctx)
		}
		return nil, fmt.Errorf("list the terminals showing attn's tmux: %w", err)
	}
	return viewersIn(out), nil
}

func viewersIn(out []byte) []Viewer {
	var viewers []Viewer
	for line := range strings.SplitSeq(strings.TrimSuffix(string(out), "\n"), "\n") {
		if v, ok := viewerIn(line); ok {
			viewers = append(viewers, v)
		}
	}
	return viewers
}

// viewerIn parses one viewerFormat line. The note applies only if it names
// this client's tty and pid. It returns false for a client without a tty
// or a session that isn't a run.
func viewerIn(line string) (Viewer, bool) {
	f := strings.Split(line, " ")
	if len(f) < 4 || !strings.HasPrefix(f[0], "/dev/") || f[2] == "" || f[3] != f[2] {
		return Viewer{}, false
	}
	pid, err := strconv.Atoi(f[1])
	if err != nil {
		return Viewer{}, false
	}
	v := Viewer{TTY: f[0], PID: pid, Run: f[2]}
	if n, ok := parseNote(f[4:]); ok && n.TTY == v.TTY && n.PID == v.PID {
		v.ID, v.Beside, v.Tab, v.Ref = n.ID, n.Beside, n.Tab, n.Ref
	}
	return v, true
}

// parseNote parses a viewerOption note's fields, accepting the older four-
// and five-field shapes; false for any other.
func parseNote(f []string) (Viewer, bool) {
	if len(f) < 4 || len(f) > 6 {
		return Viewer{}, false
	}
	pid, err := strconv.Atoi(f[1])
	if err != nil {
		return Viewer{}, false
	}
	v := Viewer{TTY: f[0], PID: pid, ID: noted(f[2], model.ValidTerminalID), Beside: noted(f[3], model.ValidTTY)}
	if len(f) > 4 {
		v.Tab = noted(f[4], model.ValidTab)
	}
	if len(f) > 5 {
		v.Ref = noted(f[5], runIDPattern.MatchString)
	}
	return v, true
}

// noted returns a note field, or "" for "-" or an invalid value.
func noted(field string, valid func(string) bool) string {
	if field == "-" || !valid(field) {
		return ""
	}
	return field
}

func (v Viewer) note() string {
	return v.TTY + " " + strconv.Itoa(v.PID) + " " + cmp.Or(v.ID, "-") + " " + cmp.Or(v.Beside, "-") + " " + cmp.Or(v.Tab, "-") + " " + cmp.Or(v.Ref, "-")
}

// check validates v as a note for run id; it must also say something about
// where the terminal is (ID, Beside or Tab).
func (v Viewer) check(id string) error {
	switch {
	case !runIDPattern.MatchString(id):
		return fmt.Errorf("%q isn't a run id", id)
	case !model.ValidTTY(v.TTY):
		return fmt.Errorf("%q isn't a terminal", v.TTY)
	case v.PID <= 0:
		return fmt.Errorf("%d isn't a process", v.PID)
	case v.ID != "" && !model.ValidTerminalID(v.ID):
		return fmt.Errorf("%q isn't a tab's id", v.ID)
	case v.Beside != "" && !model.ValidTTY(v.Beside):
		return fmt.Errorf("%q isn't a board's terminal", v.Beside)
	case v.Tab != "" && !model.ValidTab(v.Tab):
		return fmt.Errorf("%q isn't a tab", v.Tab)
	case v.Ref != "" && !runIDPattern.MatchString(v.Ref):
		return fmt.Errorf("%q isn't an agent's or a run's id", v.Ref)
	case v.ID == "" && v.Beside == "" && v.Tab == "":
		return errors.New("nothing to note of the terminal: no tab's id, no board and no tab")
	}
	return nil
}

// SetViewer records v as the note for the client attaching to run id,
// replacing any earlier note, so Viewers can later report its tab, its
// board and its Ref. The note is validated (check) and passed to tmux as
// one argument.
func (s *Server) SetViewer(ctx context.Context, id string, v Viewer) error {
	if err := v.check(id); err != nil {
		return err
	}
	if !s.alive(ctx) {
		return noServer(ctx)
	}
	c, err := s.client(ctx)
	if err != nil {
		return err
	}
	if _, err := s.tmux(ctx, c.Path, "set-option", "-t", paneTarget(id), viewerOption, v.note()); err != nil {
		return fmt.Errorf("note the terminal showing run %s: %w", id, err)
	}
	return nil
}

// Move switches terminal v (the board's split) from its run to run id,
// without a detach and attach. Other terminals showing run id let go of it
// first, so it is open in one place, and v's note and status line move
// with it. It is one command list, which tmux stops at the first failure;
// refresh-client goes first so a missing v fails before anything detaches.
// v must show another run, or Move would detach it too.
func (s *Server) Move(ctx context.Context, v Viewer, id string, setting model.StatusLine, view model.View) error {
	if err := v.check(id); err != nil {
		return err
	}
	if !s.alive(ctx) {
		return noServer(ctx)
	}
	c, err := s.client(ctx)
	if err != nil {
		return err
	}
	_, err = s.tmux(ctx, c.Path, slices.Concat(
		[]string{"refresh-client", "-t", v.TTY, ";", "detach-client", "-s", sessionTarget(id), ";"},
		statusLine(id, v.Place(), setting, view),
		[]string{";", "switch-client", "-c", v.TTY, "-t", paneTarget(id), ";", "set-option", "-t", paneTarget(id), viewerOption, v.note()},
	)...)
	if err == nil {
		return nil
	}
	if !s.alive(ctx) {
		return noServer(ctx)
	}
	if _, has, herr := s.hosting(ctx, c.Path, id); herr == nil && !has {
		return fmt.Errorf("%w: %s", ErrNoSession, id)
	}
	if attached, cerr := s.attached(ctx, c.Path, v); cerr == nil && !attached {
		return fmt.Errorf("%w: %s", ErrNoClient, v.TTY)
	}
	return fmt.Errorf("show run %s in the terminal on %s: %w", id, v.TTY, err)
}

// attached reports whether client v, by tty and pid, is attached.
func (s *Server) attached(ctx context.Context, bin string, v Viewer) (bool, error) {
	out, err := s.tmux(ctx, bin, "list-clients", "-F", "#{client_tty} #{client_pid}")
	if err != nil {
		return false, fmt.Errorf("list the terminals showing attn's tmux: %w", err)
	}
	return slices.Contains(strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"), v.TTY+" "+strconv.Itoa(v.PID)), nil
}

// noServer returns ErrNoServer, or ctx's error if it has ended, since a
// caller's own timeout says nothing about the server or its runs. A dial goes
// by ctx's deadline itself, and so can fail on it a moment before ctx says that
// it has ended.
func noServer(ctx context.Context) error {
	err := ctx.Err()
	if by, ok := ctx.Deadline(); err == nil && ok && !time.Now().Before(by) {
		err = context.DeadlineExceeded
	}
	if err != nil {
		return fmt.Errorf("ask attn's tmux: %w", err)
	}
	return ErrNoServer
}

// Command is a tmux client command for the caller to run in its own
// terminal: Client's binary with Args.
type Command struct {
	Client
	Args []string
}

// AttachCommand returns the command that shows run id in the caller's
// terminal until the detach key, with place's status line. A run is open
// in one place: other terminals showing it detach, and an attn attach
// there exits. From inside a pane of this server (tmuxEnv is its $TMUX),
// where attaching would nest tmux, it switches that pane's terminal to the
// run instead (switchCommand), or returns ErrNotShown if none shows it.
func (s *Server) AttachCommand(ctx context.Context, id, tmuxEnv string, place model.Place, setting model.StatusLine, view model.View) (Command, error) {
	c, err := s.hostingClient(ctx, id)
	if err != nil {
		return Command{}, err
	}
	if s.Owns(tmuxEnv) {
		switch shown, err := s.shown(ctx, c.Path, tmuxEnv); {
		case err != nil:
			return Command{}, err
		case len(shown) == 0:
			return Command{}, ErrNotShown
		case shown[0].Run == id:
			// This pane is the run: its terminal already shows it.
			return Command{Client: c, Args: s.args("switch-client", "-t", sessionTarget(id))}, nil
		default:
			return Command{Client: c, Args: s.args(switchCommand(id, shown, setting, view)...)}, nil
		}
	}
	return s.attach(c, id, statusLine(id, place, setting, view)), nil
}

// BoardCommand is AttachCommand for a board's own tab (attn attach
// --board), with that place's status line. When the terminal supports
// synchronized updates, heldBy is the pid that will exec into the tmux
// client, and its frames and detach key are held (see hold.go); 0
// otherwise.
func (s *Server) BoardCommand(ctx context.Context, id string, setting model.StatusLine, view model.View, heldBy int) (Command, error) {
	c, err := s.hostingClient(ctx, id)
	if err != nil {
		return Command{}, err
	}
	command := statusLine(id, model.PlaceBoard, setting, view)
	if heldBy == 0 {
		return s.attach(c, id, command), nil
	}
	cmd := s.attach(c, id, slices.Concat(held(id, heldBy), []string{";"}, command))
	cmd.Args = append([]string{"-T", syncFeature}, cmd.Args...)
	return cmd, nil
}

// hostingClient returns the client binary, provided the server hosts run
// id.
func (s *Server) hostingClient(ctx context.Context, id string) (Client, error) {
	if !s.alive(ctx) {
		return Client{}, ErrNoServer
	}
	c, err := s.client(ctx)
	if err != nil {
		return Client{}, err
	}
	switch _, has, err := s.hosting(ctx, c.Path, id); {
	case err != nil:
		return Client{}, err
	case !has:
		return Client{}, fmt.Errorf("%w: %s", ErrNoSession, id)
	}
	return c, nil
}

// attach returns the command that runs first, then attaches to run id. -u
// forces UTF-8, or tmux draws Claude's glyphs as underscores when LANG is
// unset; -d detaches every other terminal showing the run.
func (s *Server) attach(c Client, id string, first []string) Command {
	command := slices.Concat(first, []string{";", "attach-session", "-d", "-t", sessionTarget(id)})
	return Command{Client: c, Args: append([]string{"-u"}, s.args(command...)...)}
}

// switchCommand moves the terminal showing the caller's pane (one of
// shown) to run id, detaching others from it first. The terminal keeps its
// tty and pid, so its note moves with it and still matches. A stale note
// (for a terminal that moved on, or left by an un-noted attn attach) is
// ignored, and the terminal gets a tab's status line. Of two terminals
// showing the pane, tmux moves the last used; the noted one stands in.
func switchCommand(id string, shown []Viewer, setting model.StatusLine, view model.View) []string {
	noted := slices.IndexFunc(shown, func(v Viewer) bool { return v.check(id) == nil })
	place := model.PlaceTab
	if noted >= 0 {
		place = shown[noted].Place()
	}
	args := append([]string{"detach-client", "-s", sessionTarget(id), ";"}, statusLine(id, place, setting, view)...)
	args = append(args, ";", "switch-client", "-t", sessionTarget(id))
	if noted >= 0 {
		args = append(args, ";", "set-option", "-t", paneTarget(id), viewerOption, shown[noted].note())
	}
	return args
}

// shown lists the terminals showing the session of the pane whose $TMUX is
// tmuxEnv. It lists all clients because list-clients of a session that has
// gone fails.
func (s *Server) shown(ctx context.Context, bin, tmuxEnv string) ([]Viewer, error) {
	inSession := "$" + tmuxEnv[strings.LastIndex(tmuxEnv, ",")+1:] + " "
	out, err := s.tmux(ctx, bin, "list-clients", "-F", "#{session_id} "+viewerFormat)
	if err != nil {
		return nil, fmt.Errorf("find the terminal showing this pane of attn's tmux: %w", err)
	}
	var shown []Viewer
	for line := range strings.SplitSeq(strings.TrimSuffix(string(out), "\n"), "\n") {
		if rest, ok := strings.CutPrefix(line, inSession); ok {
			if v, ok := viewerIn(rest); ok {
				shown = append(shown, v)
			}
		}
	}
	return shown, nil
}

// Owns reports whether tmuxEnv, a $TMUX value ("socket,pid,session"), names
// this server.
func (s *Server) Owns(tmuxEnv string) bool {
	path, _, ok := strings.Cut(tmuxEnv, ",")
	return ok && samePath(path, s.Socket())
}

// samePath compares paths with links resolved: tmux keeps its socket path
// as given, and $TMPDIR is a symlink on macOS.
func samePath(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return ra == rb
}

// Client is the tmux binary for a running server's clients.
type Client struct {
	Path string
	// Gone is the recorded binary that started the server when attn can't
	// use it: it no longer exists (e.g. after brew cleanup), isn't a tmux,
	// or isn't an absolute path. Path is then the installed one, which the
	// server accepts or refuses by protocol version.
	Gone string
}

// client returns the binary recorded when the server started, if it is
// still on disk and is a tmux, else the one installed now.
func (s *Server) client(ctx context.Context) (Client, error) {
	b, err := os.ReadFile(s.recordFile())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		// A record attn can't read is a bad one, not a reason to fail:
		// the installed tmux can still drive the server if it matches.
		b = nil
	}
	recorded := strings.TrimSpace(string(b))
	if recorded != "" && s.opts.Verify(ctx, recorded) {
		return Client{Path: recorded}, nil
	}
	s.verifyMu.Lock()
	fb, at := s.fallbackPath, s.fallbackAt
	s.verifyMu.Unlock()
	if fb != "" && time.Since(at) < fallbackBinaryTTL {
		if _, err := os.Stat(fb); err == nil {
			return Client{Path: fb, Gone: recorded}, nil
		}
	}
	found, err := s.Find(ctx)
	if err != nil {
		return Client{}, err
	}
	s.verifyMu.Lock()
	s.fallbackPath, s.fallbackAt = found.Path, time.Now()
	s.verifyMu.Unlock()
	return Client{Path: found.Path, Gone: recorded}, nil
}

// verifyTmux reports whether path is a tmux on disk: absolute, and
// answering -V with a version. It refuses a relative path (which LookPath
// would find on PATH) and a file that only looks like one. The answer is
// kept for path, so a good record isn't checked on every command; a path
// that doesn't answer isn't kept, since it is a bad record to re-check.
func (s *Server) verifyTmux(ctx context.Context, path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	s.verifyMu.Lock()
	defer s.verifyMu.Unlock()
	if s.verified == path {
		if _, err := os.Stat(path); err == nil { //nolint:gosec // G703: path is the tmux attn recorded, checked absolute
			return true
		}
		s.verified = "" // it went away since the check
		return false
	}
	out, err := s.opts.Run(ctx, procutil.Cmd{
		Path: path, Args: []string{"-V"}, Env: s.env, Timeout: commandTimeout, MaxStdout: maxStdout, MaxStderr: maxStderr,
	})
	if err != nil {
		return false
	}
	if _, ok := parseVersion(string(out)); !ok {
		return false
	}
	s.verified = path
	return true
}

// alive reports whether a server answers on the socket; a killed server's
// leftover socket refuses the connection.
func (s *Server) alive(ctx context.Context) bool {
	d := net.Dialer{Timeout: dialTimeout}
	conn, err := d.DialContext(ctx, "unix", s.Socket())
	if err != nil {
		return false
	}
	// Connecting is the whole check; nothing was sent, so Close can't
	// report anything useful.
	_ = conn.Close()
	return true
}

// args prefixes command with this server's socket and configuration.
func (s *Server) args(command ...string) []string {
	return append([]string{"-S", s.Socket(), "-f", s.ConfigFile()}, command...)
}

func (s *Server) tmux(ctx context.Context, bin string, command ...string) ([]byte, error) {
	return s.opts.Run(ctx, procutil.Cmd{
		Path:      bin,
		Args:      s.args(command...),
		Env:       s.env,
		Dir:       s.dir,
		Timeout:   commandTimeout,
		MaxStdout: maxStdout,
		MaxStderr: maxStderr,
	})
}

// sessionTarget names run id's session exactly, never a session whose
// name only begins with it.
func sessionTarget(id string) string { return "=" + id }

// paneTarget names run id's pane, matching its session exactly.
func paneTarget(id string) string { return "=" + id + ":" }

// literal escapes s so tmux takes it unchanged: tmux ends a command at an
// argument's trailing ";" unless a backslash precedes it, which it drops.
func literal(s string) string {
	if strings.HasSuffix(s, ";") {
		return s[:len(s)-1] + `\;`
	}
	return s
}

// tmuxSets lists the variables tmux sets in each pane itself; a run's own
// values, from its outer terminal, would misdescribe the pane.
var tmuxSets = map[string]bool{
	"TERM": true, "TERM_PROGRAM": true, "TERM_PROGRAM_VERSION": true, "COLORTERM": true, "TMUX": true, "TMUX_PANE": true,
}

// namesTerminal reports whether variable name identifies the terminal (or
// its session or window) that asked for the run. Any terminal may attach
// later, so these would be wrong: Claude reads LC_TERMINAL for key hints
// and clipboard, and REX_SESSION/REX_BLOCK would make attn's hooks report
// the requesting Rex pane as the run's tab. REX_SERVER stays, so the rex
// CLI still works from the run.
func namesTerminal(name string) bool {
	switch name {
	case "LC_TERMINAL", "LC_TERMINAL_VERSION", "TERM_SESSION_ID", "COLORFGBG", "WINDOWID",
		"REX_SESSION", "REX_BLOCK", "REX_CLIENT", "REX_BIN_DIR":
		return true
	}
	for _, prefix := range []string{"ITERM_", "GHOSTTY_", "KITTY_", "WEZTERM_", "ALACRITTY_"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// paneEnv filters env with PaneKeeps.
func paneEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if name, _, _ := strings.Cut(kv, "="); PaneKeeps(name) {
			out = append(out, kv)
		}
	}
	return out
}

// PaneKeeps reports whether a run keeps variable name from the environment
// it is started in: not tmux's own pane variables, not the requesting
// terminal's, and not PWD, which ExecRun sets.
func PaneKeeps(name string) bool {
	return !tmuxSets[name] && !namesTerminal(name) && name != "PWD"
}

// tmuxEnv is tmux's own environment: the user's identity from env and a
// system PATH.
func tmuxEnv(env []string) []string {
	out := []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	for _, kv := range env {
		switch name, _, _ := strings.Cut(kv, "="); name {
		case "HOME", "USER", "LOGNAME":
			out = append(out, kv)
		}
	}
	return out
}

// writeFile atomically replaces path with data, mode 0600, so a server
// starting meanwhile never reads half of it.
func writeFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		return errors.Join(err, os.Remove(tmp.Name()))
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return errors.Join(err, os.Remove(tmp.Name()))
	}
	return nil
}

// scrollKeys installs a session-specific key table, including on a server
// started by an older attn. Forward mouse events to programs that requested
// them. Otherwise Codex understands page keys and agy uses tmux history.
func scrollKeys(spec Spec) []string {
	if spec.Harness != model.HarnessCodex && spec.Harness != model.HarnessAntigravity {
		return nil
	}
	target, table := paneTarget(spec.ID), "attn-"+spec.Harness
	args := []string{";", "set-option", "-t", target, "mouse", "on", ";", "set-option", "-t", target, "key-table", table}
	bind := func(key string, command ...string) {
		args = append(args, ";", "bind-key", "-T", table, key)
		args = append(args, command...)
	}
	bind("C-\\", "detach-client")
	up := "send-keys PageUp"
	if spec.Harness == model.HarnessAntigravity {
		up = "copy-mode -eu"
		bind("PageUp", "copy-mode", "-eu")
		args = append(args, ";", "bind-key", "-T", "copy-mode", "C-\\", "detach-client")
	}
	bind("WheelUpPane", "if-shell", "-F", "#{mouse_any_flag}", "send-keys -M", up)
	bind("WheelDownPane", "if-shell", "-F", "#{mouse_any_flag}", "send-keys -M", "send-keys PageDown")
	for _, button := range []string{"1", "2", "3"} {
		for _, event := range []string{"MouseDown", "MouseUp", "MouseDrag", "MouseDragEnd"} {
			bind(event+button+"Pane", "send-keys", "-M")
		}
	}
	return args
}
