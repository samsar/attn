package claude

import (
	"errors"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/textutil"
)

// Sessions Claude parks as background jobs. As of Claude Code 2.1.292, ←
// at an interactive session's prompt forks its conversation into a
// background job (a new session id whose first eight hex digits are the
// job id), writes the job id into the session's registry record
// (parkedJobId), and turns the session's process into the agents view in
// the same pane, where Esc shows the job. From then on Claude lists the job
// as a background session and stops listing the parking session, though
// its process lives until the user leaves that view or closes the pane.

// unlistedRecord caches the registry record of a session Claude didn't
// list, the file's stamp, and the pane it made last poll. Claude rewrites
// records in place, so a read can see one empty or half-written; the last
// whole read stands until the next.
type unlistedRecord struct {
	// stamp is the file as rec was read from it; zero makes the next poll
	// reread it.
	stamp fileStamp
	rec   registryRecord
	pane  node.Pane
}

// fileStamp is a file's size and modification time, which a rewrite moves.
type fileStamp struct{ size, mod int64 }

func stampOf(info fs.FileInfo) fileStamp {
	return fileStamp{size: info.Size(), mod: info.ModTime().UnixNano()}
}

// parkers returns, by job id, the panes of interactive sessions parked on
// background jobs. Only records of pids the poll didn't list are read
// (Claude never lists a parking session), each only when its file changed,
// and a record counts only for the process that wrote it.
func (a *Adapter) parkers(listed map[int]bool) map[string]node.Pane {
	files := a.unlistedFiles(listed)
	next := make(map[int]unlistedRecord, len(files))
	out := map[string]node.Pane{}
	for pid, d := range files {
		u, ok := a.reread(pid, d, a.unlisted[pid])
		if !ok {
			continue
		}
		u.pane = a.paneOf(pid, u)
		next[pid] = u
		if u.pane.Key == "" {
			continue
		}
		// Two sessions parked on one job would be Claude's mistake; the lower pid
		// wins, so the pane doesn't flip between polls.
		job := u.rec.ParkedJobID
		if p, dup := out[job]; !dup || pid < p.PID {
			out[job] = u.pane
		}
	}
	a.unlisted = next
	return out
}

// unlistedFiles returns the registry records of pids the poll didn't list,
// by pid. If the directory can't be listed, it returns the records last
// read with nil entries, so their panes stand while their processes do.
func (a *Adapter) unlistedFiles(listed map[int]bool) map[int]fs.DirEntry {
	out := map[int]fs.DirEntry{}
	entries, err := os.ReadDir(a.registry.dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return out
	case err != nil:
		a.cfg.Log.Debug("session registry unreadable", ErrAttr(err))
		for pid := range a.unlisted {
			if !listed[pid] {
				out[pid] = nil
			}
		}
		return out
	}
	for _, d := range entries {
		if pid, ok := recordPID(d.Name()); ok && !listed[pid] {
			out[pid] = d
		}
	}
	return out
}

// reread brings u, pid's record as last read, up to date from its directory
// entry d, rereading it if the file changed. ok is false once the record is
// gone, as Claude deletes it when the session exits. Any other failure, or
// a nil d, leaves u standing for the next poll.
func (a *Adapter) reread(pid int, d fs.DirEntry, u unlistedRecord) (unlistedRecord, bool) {
	if d == nil {
		return u, true
	}
	info, err := d.Info()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return unlistedRecord{}, false
	case err != nil:
		a.cfg.Log.Debug("session registry unreadable", "pid", pid, ErrAttr(err))
		return u, true
	case stampOf(info) == u.stamp:
		return u, true
	}
	rec, err := a.registry.Read(pid)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return unlistedRecord{}, false
	case err != nil:
		a.cfg.Log.Debug("session registry unreadable", "pid", pid, ErrAttr(err))
		u.stamp = fileStamp{}
		return u, true
	}
	pane := u.pane
	if rec.ParkedJobID != u.rec.ParkedJobID {
		pane = node.Pane{}
	}
	return unlistedRecord{stamp: stampOf(info), rec: rec, pane: pane}, true
}

// paneOf returns the pane u's record makes for pid: the parked session's,
// while the live process is the one that wrote the record. When the kernel
// can't say, the last poll's pane stands as long as the record is still
// that process's.
func (a *Adapter) paneOf(pid int, u unlistedRecord) node.Pane {
	rec := u.rec
	if rec.Kind != model.KindInteractive || !jobID.MatchString(rec.ParkedJobID) {
		return node.Pane{}
	}
	proc, err := a.cfg.ProcInfo(pid)
	switch {
	case errors.Is(err, platform.ErrNoProcess):
		return node.Pane{}
	case err != nil:
		a.cfg.Log.Debug("can't tell whether a parked session lives", "pid", pid, ErrAttr(err))
		if u.pane.Key != "" && rec.of(pid, u.pane.StartedAt) {
			return u.pane
		}
		return node.Pane{}
	case !rec.of(pid, proc.Start):
		return node.Pane{}
	}
	return node.Pane{
		Key: node.ProcessKey(pid, proc.Start), PID: pid, StartedAt: proc.Start,
		SessionID: textutil.Clean(rec.SessionID, maxIDRunes),
	}
}

// recordPID parses a registry file name, <pid>.json as Claude names it;
// nothing else in the directory is a record.
func recordPID(name string) (int, bool) {
	digits, ok := strings.CutSuffix(name, ".json")
	if !ok {
		return 0, false
	}
	pid, err := strconv.Atoi(digits)
	if err != nil || pid <= 0 || strconv.Itoa(pid) != digits {
		return 0, false
	}
	return pid, true
}
