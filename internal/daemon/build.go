package daemon

import (
	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store/sqlite"
	"github.com/samsar/attn/internal/version"
)

// Build is an attn as a client compares it with the daemon's: its version,
// the file it runs, and the attn.db schema it migrates to.
type Build struct {
	Version string
	Exe     model.Executable
	Schema  int64
	// Temporary reports that the file is in a temporary place, such as
	// go run's, and may be gone by the next command.
	Temporary bool
	// temporary reports whether a path is temporary; nil means
	// executable.TemporaryDir.
	temporary func(path string) bool
}

func (b Build) inTemporary(path string) bool {
	if b.temporary != nil {
		return b.temporary(path)
	}
	return executable.TemporaryDir(path) != ""
}

// buildOf returns this attn, running from exe. A client that can't
// identify its file stays unknown, which never replaces a daemon (see
// judge) and still works with one, so that isn't an error.
func buildOf(exe string) (Build, error) {
	schema, err := sqlite.Schema()
	if err != nil {
		return Build{}, err
	}
	self, err := executable.At(exe)
	if err != nil {
		self = model.Executable{}
	}
	return Build{Version: version.Version, Exe: self, Schema: schema, Temporary: executable.TemporaryDir(exe) != ""}, nil
}

// verdict is what a starting client makes of the daemon that answers.
type verdict int

const (
	keep        verdict = iota // this build, or one indistinguishable from it
	replace                    // an older build of this attn
	other                      // another build, not this client's to replace
	newerSchema                // this attn's file, but attn.db is newer than this attn
)

// judge decides what b does about the daemon d.
//
// A client replaces a daemon only when the daemon's path now holds a
// different file than the daemon runs, and that file is the client's: an
// upgrade put this attn where the daemon came from. The daemon only moves
// to the file now at its path, so two builds can't take turns. A board
// open since before the upgrade, a go run build or another checkout runs a
// file not at the daemon's path, and leaves it alone.
//
// Older daemons report no file. One whose version differs from b's is
// replaced, and its successor reports its file, so this happens once.
// Only a client in a lasting place does it: a temporary build's daemon
// would name a file soon gone, and later builds would leave it alone as
// foreign. A daemon or client that can't identify its file isn't
// replaced, since its successor might fail the same way.
//
// Likewise, a client in a lasting place replaces a daemon running a
// temporary build (started by go run), whatever its path holds now, since
// nothing else ever would. This can't flip-flop: the new daemon runs from
// a lasting place, which a temporary build never replaces, as it never
// holds that place's file.
func (b Build) judge(d model.Health) verdict {
	switch {
	case !b.Exe.Known() || (d.Executable != nil && !d.Executable.Known()):
		if d.Version == b.Version {
			return keep
		}
		return other
	case d.Executable == nil:
		switch {
		case d.Version == b.Version:
			return keep
		case b.Temporary:
			return other
		}
		return replace
	case d.Executable.SameFile(b.Exe):
		return keep
	}
	now, err := executable.At(d.Executable.Path)
	upgraded := err == nil && now.SameFile(b.Exe)
	switch {
	case !upgraded && (b.Temporary || !b.inTemporary(d.Executable.Path)):
		return other
	case d.Schema > b.Schema:
		return newerSchema
	}
	return replace
}

// Outdated reports whether the daemon, running d, runs a newer build of
// the attn at self's path than the one self started from. Only quitting
// and reopening runs that build, so an open board says so.
func Outdated(self model.Executable, d *model.Executable) bool {
	if !self.Known() || d == nil || !d.Known() || d.SameFile(self) {
		return false
	}
	now, err := executable.At(self.Path)
	return err == nil && now.SameFile(*d)
}
