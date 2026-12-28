package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// The session registry, <config>/sessions/<pid>.json, is Claude's internal
// record of each live session. attn optionally reads it for: when a session
// entered its status; whether it is a print or SDK session; whether its own
// turn is over while a background shell command runs on (status shell,
// which `claude agents --json` reports as busy); which background job an
// unlisted session is parked on (parkedJobId); whether it is an idle worker
// kept ready for the next background session (spare); and its Claude Code
// version. Nothing else in that directory is opened; in particular the
// <pid>.<hash>.key files beside each record never are.

const (
	maxRegistryBytes = 64 << 10
	// procStartLayout is how Claude records the kernel's start time: UTC, to
	// the second, with a space-padded day.
	procStartLayout = "Mon Jan _2 15:04:05 2006"
	// procStartSlack is how far the registry's procStart may be from the
	// kernel's start time for the record to count as this process's.
	procStartSlack = 2 * time.Second
	// statusShell is the registry status of a session idle except for a
	// background shell command.
	statusShell = "shell"
)

var (
	errRegistryTooLarge = errors.New("session registry record too large")
	errNotRegular       = errors.New("not a regular file")
)

type registryRecord struct {
	PID             int    `json:"pid"`
	SessionID       string `json:"sessionId"`
	ProcStart       string `json:"procStart"`
	Status          string `json:"status"`
	StatusUpdatedAt int64  `json:"statusUpdatedAt"`
	Entrypoint      string `json:"entrypoint"`
	Kind            string `json:"kind"`
	// ParkedJobID is the background job an interactive session is parked on
	// (parked.go); empty otherwise.
	ParkedJobID string `json:"parkedJobId"`
	// Spare marks an idle worker Claude's background host keeps ready
	// (`claude bg-spare`) for the next background session; Claude clears it as
	// the worker's first turn begins. A spare is not a user session.
	Spare bool `json:"spare"`
	// Version is the session's Claude Code version; a process runs one version
	// for life.
	Version string `json:"version"`
}

type registry struct {
	dir string // <config>/sessions
}

// Read reads pid's record. A missing, unreadable, oversized or malformed
// record is an error, which callers treat as "no hint". A mistyped field
// is left zero rather than failing the whole record. Errors are only
// logged, so those made here name no path.
func (r registry) Read(pid int) (registryRecord, error) {
	f, err := openRegular(filepath.Join(r.dir, strconv.Itoa(pid)+".json"))
	if err != nil {
		return registryRecord{}, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxRegistryBytes+1))
	if err != nil {
		return registryRecord{}, fmt.Errorf("read session registry: %w", err)
	}
	if len(b) > maxRegistryBytes {
		return registryRecord{}, errRegistryTooLarge
	}
	var rec registryRecord
	err = json.Unmarshal(b, &rec)
	if _, mistyped := errors.AsType[*json.UnmarshalTypeError](err); err != nil && !mistyped {
		return registryRecord{}, fmt.Errorf("decode session registry: %w", err)
	}
	return rec, nil
}

// sinceHint returns when rec says the session entered its status, or zero
// unless rec is provably this process's record for the status just polled:
// same pid, procStart matching the kernel's start time, same status, and a
// timestamp not in the future.
func sinceHint(rec registryRecord, pid int, kernelStart time.Time, polledStatus string, now time.Time) time.Time {
	if polledStatus == "" || normalizeStatus(rec.Status) != polledStatus || !rec.of(pid, kernelStart) {
		return time.Time{}
	}
	if rec.StatusUpdatedAt <= 0 || rec.StatusUpdatedAt > now.UnixMilli() {
		return time.Time{}
	}
	return time.UnixMilli(rec.StatusUpdatedAt)
}

// of reports whether rec belongs to process pid, which the kernel says
// started at kernelStart: the same pid and a procStart within
// procStartSlack, so a record left by an earlier process with that pid
// never counts.
func (rec registryRecord) of(pid int, kernelStart time.Time) bool {
	if rec.PID != pid {
		return false
	}
	procStart, err := time.ParseInLocation(procStartLayout, rec.ProcStart, time.UTC)
	return err == nil && procStart.Sub(kernelStart).Abs() <= procStartSlack
}

// normalizeStatus maps a registry status as Claude's own JSON builder
// does: idle and waiting as they are, anything else (busy, shell) to busy.
func normalizeStatus(s string) string {
	switch s {
	case statusIdle, statusWaiting:
		return s
	}
	return statusBusy
}

// spare reports whether rec, read for e's process begun at start, marks it
// an idle worker (`claude bg-spare`): its record looks like a background
// session's, but Claude doesn't list it and attn never shows it. A record
// left by an earlier process with the pid says nothing.
func spare(rec registryRecord, e Entry, start time.Time) bool {
	return rec.Spare && rec.of(e.PID, start)
}

// NonInteractive reports whether entrypoint marks a print or SDK session,
// which attn doesn't show. It reads both the registry's entrypoint and the
// CLAUDE_CODE_ENTRYPOINT Claude sets in its environment, and so its hooks'.
func NonInteractive(entrypoint string) bool {
	switch entrypoint {
	case "sdk-cli", "sdk-ts", "sdk-py":
		return true
	}
	return false
}

// openRegular opens path read-only, refusing anything but a regular file
// with errNotRegular. O_NONBLOCK keeps the open from blocking on a FIFO
// planted in its place; it changes nothing for a regular file.
func openRegular(path string) (*os.File, error) {
	f, _, err := openRegularInfo(path)
	return f, err
}

// openRegularInfo is openRegular, returning the FileInfo from the fstat it
// already performs so callers don't fstat a second time.
func openRegularInfo(path string) (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, nil, errNotRegular
	}
	return f, info, nil
}

// ErrAttr returns err as a log attribute. The os package puts paths in its
// errors, and paths under the Claude config directory name the user and
// their projects, so an errno-wrapping error logs only the errno's name
// (ENOENT, EACCES); other errors this package logs carry no path.
func ErrAttr(err error) slog.Attr {
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return slog.String("errno", unix.ErrnoName(errno))
	}
	return slog.String("err", err.Error())
}
