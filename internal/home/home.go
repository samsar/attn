// Package home lays out ATTN_HOME, the only directory attn writes to, and
// checks that it belongs to attn before anything writes there.
package home

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/samsar/attn/internal/platform"
)

var (
	// ErrForeignHome means the directory holds files but no attn marker.
	ErrForeignHome = errors.New("not an attn home")
	// ErrSocketPathTooLong means the socket path exceeds what the system can
	// bind.
	ErrSocketPathTooLong = errors.New("socket path too long")
)

const (
	markerName = ".attn-home"
	// markerTempPrefix names a marker being written, before it is linked into
	// place.
	markerTempPrefix = markerName + ".tmp-"
	markerFormat     = 1
	dirMode          = 0o700
	fileMode         = 0o600
	defaultFolder    = ".attn"
)

type Home struct {
	Path string
}

// Resolve returns ATTN_HOME made absolute, or the default home.
func Resolve() (Home, error) {
	if p := os.Getenv("ATTN_HOME"); p != "" {
		abs, err := filepath.Abs(p)
		if err != nil {
			return Home{}, fmt.Errorf("resolve ATTN_HOME: %w", err)
		}
		return Home{Path: abs}, nil
	}
	return Default()
}

// Default is ~/.attn, the home when ATTN_HOME is unset.
func Default() (Home, error) {
	dir, err := os.UserHomeDir()
	if err != nil {
		return Home{}, fmt.Errorf("find the home directory for ~/.attn: %w", err)
	}
	return Home{Path: filepath.Join(dir, defaultFolder)}, nil
}

func (h Home) Socket() string        { return filepath.Join(h.Path, "attn.sock") }
func (h Home) PIDFile() string       { return filepath.Join(h.Path, "daemon.pid") }
func (h Home) StartLockFile() string { return filepath.Join(h.Path, "daemon.start.lock") }
func (h Home) LogsDir() string       { return filepath.Join(h.Path, "logs") }
func (h Home) DaemonLog() string     { return filepath.Join(h.LogsDir(), "daemon.log") }
func (h Home) DB() string            { return filepath.Join(h.Path, "attn.db") }
func (h Home) SearchDB() string      { return filepath.Join(h.Path, "search.db") }
func (h Home) Config() string        { return filepath.Join(h.Path, "config.yaml") }
func (h Home) BackupsDir() string    { return filepath.Join(h.Path, "backups") }
func (h Home) Library() string       { return filepath.Join(h.Path, "library") }
func (h Home) SpoolDir() string      { return filepath.Join(h.Path, "spool") }
func (h Home) HookSpool() string     { return filepath.Join(h.SpoolDir(), "hooks.jsonl") }
func (h Home) QueuedReplies() string { return filepath.Join(h.Path, "replies.json") }
func (h Home) Hangups() string       { return filepath.Join(h.Path, "hangups.json") }
func (h Home) Setup() string         { return filepath.Join(h.Path, "setup.json") }
func (h Home) marker() string        { return filepath.Join(h.Path, markerName) }

// Tmux is the directory of attn's own tmux server: its socket, its
// configuration, and which tmux started it.
func (h Home) Tmux() string { return filepath.Join(h.Path, "tmux") }

// Chief is the folder the chief of staff's desk runs in. ChiefConfig holds
// its per-harness configuration outside it, where the desk's file tools
// can't reach.
func (h Home) Chief() string       { return filepath.Join(h.Path, "chief") }
func (h Home) ChiefConfig() string { return filepath.Join(h.Path, "chief-config") }

// ChiefTasks holds, for each task of the chief's, what its agent's own attn mcp
// starts by.
func (h Home) ChiefTasks() string { return filepath.Join(h.Path, "chief-tasks") }

// Agy is a home for Antigravity's CLI, agy, of attn's own: attn asks it for your
// usage there, so that the question writes nothing in yours.
func (h Home) Agy() string { return filepath.Join(h.Path, "agy") }

// OpenCode is where attn leaves a reply for its plugin in OpenCode's TUIs to
// send, which looks for the folder under this name.
func (h Home) OpenCode() string { return filepath.Join(h.Path, "opencode") }

// Stats is the folder of the attn.db copy that attn mcp's sql reads. The
// daemon removes it at startup.
func (h Home) Stats() string { return filepath.Join(h.Path, "stats") }

// Transcripts holds attn's compressed copies of the transcripts Claude Code
// deletes, and OpenTranscripts those expanded to be read.
func (h Home) Transcripts() string     { return filepath.Join(h.Path, "transcripts") }
func (h Home) OpenTranscripts() string { return filepath.Join(h.Transcripts(), "open") }

// Paths for attn node serve in a home no daemon serves: its socket, lock
// and pid, the lock that serializes starting it, its log, and its state
// directory (id, observation log, and on Linux the boot time), kept across
// restarts so its runs keep their keys.
func (h Home) NodeSocket() string        { return filepath.Join(h.Path, "node.sock") }
func (h Home) NodePIDFile() string       { return filepath.Join(h.Path, "node.pid") }
func (h Home) NodeStartLockFile() string { return filepath.Join(h.Path, "node.start.lock") }
func (h Home) NodeLog() string           { return filepath.Join(h.LogsDir(), "node.log") }
func (h Home) NodeDir() string           { return filepath.Join(h.Path, "node") }
func (h Home) NodeIDFile() string        { return filepath.Join(h.NodeDir(), "id") }
func (h Home) NodeLogDir() string        { return filepath.Join(h.NodeDir(), "log") }
func (h Home) NodeBootFile() string      { return filepath.Join(h.NodeDir(), "boot") }

// AttnIDFile holds this attn's id, which a host's node follows it by.
func (h Home) AttnIDFile() string { return filepath.Join(h.Path, "id") }

// SSHDir holds the control sockets of attn's ssh connections, and the
// locks that serialize changing each host and making each provider's
// machines.
func (h Home) SSHDir() string { return filepath.Join(h.Path, "ssh") }

// Made marks that attn made a machine with a provider, or set out to, and
// may have left one there: an empty file in MadeDir, its time the last
// create's.
func (h Home) Made(provider string) string { return filepath.Join(h.MadeDir(), provider) }
func (h Home) MadeDir() string             { return filepath.Join(h.Path, "made") }

// Paths of a home attn put on a host: each build it pushed, in a directory
// named by its hash (BuildsDir), Bin, a symlink to the current one, and
// what attn did there beyond the home (NodeInstallFile) with the lock one
// install holds at a time.
func (h Home) BuildsDir() string       { return filepath.Join(h.Path, "builds") }
func (h Home) Bin() string             { return filepath.Join(h.Path, "bin", "attn") }
func (h Home) NodeInstallFile() string { return filepath.Join(h.NodeDir(), "install.json") }
func (h Home) NodeInstallLock() string { return filepath.Join(h.NodeDir(), "install.lock") }

// ValidateSocketPath fails for a path the platform can't bind
// (platform.MaxSocketPath), naming the path and limit rather than a bare
// "invalid argument".
func ValidateSocketPath(path string) error {
	if len(path) > platform.MaxSocketPath {
		return fmt.Errorf("%w: %s is %d bytes, over the %d a socket's path may have here; set ATTN_HOME to a shorter path",
			ErrSocketPathTooLong, path, len(path), platform.MaxSocketPath)
	}
	return nil
}

type marker struct {
	Format int `json:"format"`
	// Asks marks a home made by an attn whose setup asks before attn changes or
	// asks anything outside it.
	Asks bool `json:"asks,omitempty"`
}

// Asks reports whether h was made by an attn that asks first (attn setup);
// one made before works as it did.
func (h Home) Asks() bool {
	m, err := h.readMarker()
	return err == nil && m.Asks
}

// Ensure makes h an attn home: it creates a missing directory (0700) with
// its marker, marks an existing empty one, and refuses one with files but
// no marker, or a marker of another format. A marked home open to others
// is tightened to 0700, with a WARN.
//
// Clients racing to start the first daemon call it at once on the same
// cold home with nothing to serialize them, so every step tolerates a
// racer: the marker appears whole or not at all, and a home is foreign
// only if no marker turned up while it was examined.
func (h Home) Ensure(log *slog.Logger) error {
	info, err := os.Stat(h.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.MkdirAll(h.Path, dirMode); err != nil {
			return fmt.Errorf("create attn home: %w", err)
		}
	case err != nil:
		return fmt.Errorf("attn home: %w", err)
	case !info.IsDir():
		return fmt.Errorf("%w: %s is not a directory (ATTN_HOME)", ErrForeignHome, h.Path)
	}

	m, err := h.readMarker()
	if errors.Is(err, fs.ErrNotExist) {
		if err := h.claim(log); err != nil {
			return err
		}
		m, err = h.readMarker()
	}
	if err != nil {
		return err
	}
	if err := h.checkFormat(m); err != nil {
		return err
	}
	if err := h.tighten(log); err != nil {
		return err
	}
	if err := os.MkdirAll(h.LogsDir(), dirMode); err != nil {
		return fmt.Errorf("create logs directory: %w", err)
	}
	return nil
}

// Check fails unless h is already an attn home of this format. Unlike
// Ensure it changes nothing, for acting on a home that must not be
// created, such as stopping its daemon.
func (h Home) Check() error {
	m, err := h.readMarker()
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %s has no %s marker", ErrForeignHome, h.Path, markerName)
	}
	if err != nil {
		return err
	}
	return h.checkFormat(m)
}

func (h Home) checkFormat(m marker) error {
	if m.Format != markerFormat {
		return fmt.Errorf("%s is an attn home of format %d; this attn uses format %d", h.Path, m.Format, markerFormat)
	}
	return nil
}

// readMarker reads the marker; a missing one is fs.ErrNotExist.
func (h Home) readMarker() (marker, error) {
	b, err := os.ReadFile(h.marker())
	if err != nil {
		return marker{}, fmt.Errorf("read attn home marker: %w", err)
	}
	var m marker
	if err := json.Unmarshal(b, &m); err != nil {
		return marker{}, fmt.Errorf("%w: %s's %s marker is unreadable: %w", ErrForeignHome, h.Path, markerName, err)
	}
	return m, nil
}

// claim marks the unmarked directory h as an attn home if it is empty. A
// racer may claim it first, leaving its marker for the caller to read; a
// racer's temporary marker doesn't count as content.
func (h Home) claim(log *slog.Logger) error {
	entries, err := os.ReadDir(h.Path)
	if err != nil {
		return fmt.Errorf("attn home: %w", err)
	}
	if slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() == markerName }) {
		return nil
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), markerTempPrefix) {
			return fmt.Errorf("%w: %s has files but no %s marker; set ATTN_HOME to an empty or new directory",
				ErrForeignHome, h.Path, markerName)
		}
	}
	if err := os.Chmod(h.Path, dirMode); err != nil {
		return fmt.Errorf("set attn home mode: %w", err)
	}
	return h.placeMarker(log)
}

// placeMarker writes the marker to a synced temporary file and links it
// into place, so no reader or crash sees a partial marker and the first
// claimer's stays. Racers write the same bytes, so whose wins doesn't
// matter.
func (h Home) placeMarker(log *slog.Logger) error {
	b, err := json.Marshal(marker{Format: markerFormat, Asks: true})
	if err != nil {
		return fmt.Errorf("encode attn home marker: %w", err)
	}
	f, err := os.CreateTemp(h.Path, markerTempPrefix+"*")
	if err != nil {
		return fmt.Errorf("write attn home marker: %w", err)
	}
	defer func() {
		if err := os.Remove(f.Name()); err != nil {
			log.Debug("leaving a temporary home marker behind", "err", err)
		}
	}()
	_, werr := f.Write(append(b, '\n'))
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		return fmt.Errorf("write attn home marker: %w", err)
	}
	if err := os.Link(f.Name(), h.marker()); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("place attn home marker: %w", err)
	}
	return nil
}

// tighten sets a home open to other users to 0700, with a WARN.
func (h Home) tighten(log *slog.Logger) error {
	info, err := os.Stat(h.Path)
	if err != nil {
		return fmt.Errorf("attn home: %w", err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		if err := os.Chmod(h.Path, dirMode); err != nil {
			return fmt.Errorf("tighten attn home mode: %w", err)
		}
		log.Warn("attn home was open to other users; tightened it to 0700", "home", h.Path, "was", perm.String())
	}
	return nil
}
