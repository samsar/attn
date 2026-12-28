// Package transcripts is attn's keeper of transcripts. Claude Code deletes a
// conversation's transcript once it has gone unused for cleanupPeriodDays,
// after which the conversation can be neither read nor resumed. As that day
// nears, the keeper compresses the transcript into attn's home; it gives the
// copy to be read once Claude's is gone, and puts it back when a resume
// needs it. Its copies stay under a size, and go once Claude's transcript is
// in use again.
package transcripts

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
)

const (
	passEvery = time.Hour
	// maxLead is how long before the day Claude may delete a transcript attn
	// copies it, so a daemon that was down over a weekend is in time.
	maxLead = 3 * 24 * time.Hour
	// copyWait is the longest one copy may take before it is abandoned to the
	// next pass.
	copyWait = 5 * time.Minute
	// openFor is how long an expanded copy nobody reads stays.
	openFor = 15 * time.Minute
	// lookEvery is how often Run looks for what is due.
	lookEvery = time.Minute

	dirMode  = 0o700
	fileMode = 0o600
	suffix   = ".jsonl.gz"
	tempName = ".tmp-"
)

// limits bound the keeper's work and the disk it takes.
type limits struct {
	// pass is the most one pass reads, spare the space a copy leaves free on
	// its volume, and openBytes and openFiles the most the expanded copies
	// take.
	pass, spare, openBytes int64
	openFiles              int
}

var usual = limits{pass: 2 << 30, spare: 2 << 30, openBytes: 2 << 30, openFiles: 4}

// sessionIDShape is a Claude session id, the only name the keeper puts in a
// path.
var sessionIDShape = regexp.MustCompile(`^[0-9a-f-]{36}$`)

// ErrDamaged means a copy no longer holds what was copied.
var ErrDamaged = errors.New("attn's copy of its transcript is damaged")

// errLowSpace means the disk has too little free to write a transcript on.
var errLowSpace = errors.New("the disk has too little space free")

type Options struct {
	Store store.Store
	// Harness is the id of the harness whose transcripts these are, and Files
	// finds and puts back its files.
	Harness string
	Files   harness.Deletes
	// Dir holds the copies, and OpenDir those expanded to be read.
	Dir, OpenDir string
	// Conversations returns this machine's conversations, and Note takes what
	// cards say of their transcripts, by session id.
	Conversations func() ([]state.LocalConversation, error)
	Note          func(map[string]state.TranscriptNote)
	// Setting is config.yaml's transcripts:, and whether it was read: until it
	// is, nothing is copied, or deleted by it.
	Setting func() (s model.TranscriptsSetting, read bool)
	// Free returns the space free on the volume holding a folder.
	Free func(dir string) (int64, error)
	Now  func() time.Time
	Log  *slog.Logger
}

// Keeper keeps copies of transcripts. It is safe for concurrent use; one
// pass runs at a time (Run).
type Keeper struct {
	o      Options
	limits limits

	// mu guards the copies: a copy's file and its row change together under
	// it, never while a transcript is being read or written.
	mu sync.Mutex
	// restoring holds the sessions being put back, whose copies stay.
	restoring map[string]bool
	// opened holds the expanded copies by session.
	opened map[string]*expanded

	// restoreMu and expandMu let one restore and one expansion run at a time.
	restoreMu, expandMu sync.Mutex

	// statusMu guards what the clients are told.
	statusMu  sync.Mutex
	status    model.TranscriptsStatus
	retention harness.Retention
	// failures holds what last went wrong, by session, "" for a pass's own.
	failures map[string]failure

	// tried holds, by session, the transcripts that didn't fit under the cap,
	// so none is compressed again until it could. Only passes use it.
	tried map[string]tooBig
}

// failure is why a copy, a read of one or a restore failed, and whose.
type failure struct {
	agent, what, why string
	at               time.Time
	// copying says it was a copy that failed, which each pass tries again.
	copying bool
}

func New(o Options) *Keeper {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Free == nil {
		o.Free = platform.FreeBytes
	}
	return &Keeper{
		o: o, limits: usual, restoring: map[string]bool{}, opened: map[string]*expanded{},
		failures: map[string]failure{}, tried: map[string]tooBig{},
	}
}

// Run runs a pass now and every passEvery, and closes the copies nobody
// reads, until ctx ends. Passes go by the wall clock: a ticker stops while the
// Mac sleeps, and Claude's cleanup may run soon after it wakes.
func (k *Keeper) Run(ctx context.Context) {
	look := time.NewTicker(lookEvery)
	defer look.Stop()
	var last time.Time
	for {
		// Round strips the monotonic reading. A clock set back is due too.
		now := k.o.Now().Round(0)
		if since := now.Sub(last); since >= passEvery || since < 0 {
			last = now
			k.Pass(ctx)
		}
		select {
		case <-ctx.Done():
			k.closeUnread(0)
			return
		case <-look.C:
			k.closeUnread(openFor)
		}
	}
}

// Tidy readies the keeper's folder as the daemon starts: it forgets the
// copies whose files are gone, and removes the files no copy is recorded for
// and what an earlier daemon left unfinished or expanded. A copy it can't look
// at stays, file and record. No pass or read runs beside it.
func (k *Keeper) Tidy(ctx context.Context) error {
	if err := os.RemoveAll(k.o.OpenDir); err != nil {
		return pathless(err)
	}
	for _, dir := range []string{k.o.Dir, k.o.OpenDir} {
		if err := errors.Join(os.MkdirAll(dir, dirMode), os.Chmod(dir, dirMode)); err != nil {
			return pathless(err)
		}
	}
	recorded, err := k.recorded(ctx)
	if err != nil {
		return err
	}
	return k.clean(recorded)
}

// recorded returns the file names of the copies attn.db has a record of,
// forgetting those whose files are gone.
func (k *Keeper) recorded(ctx context.Context) (map[string]bool, error) {
	rows, err := k.o.Store.Kept(ctx)
	if err != nil {
		return nil, err
	}
	recorded := map[string]bool{}
	for _, row := range rows {
		info, err := os.Lstat(k.path(row.SessionID))
		gone := errors.Is(err, fs.ErrNotExist) || (err == nil && !info.Mode().IsRegular())
		if !gone {
			recorded[filepath.Base(k.path(row.SessionID))] = true
			if err != nil {
				k.o.Log.Warn("can't look at attn's copy of a transcript", "agent", row.AgentID, "err", pathless(err))
			}
			continue
		}
		if err := k.o.Files.DropLeftover(row.Dir, row.SessionID); err != nil {
			k.o.Log.Warn("can't remove what a restore of a transcript left", "agent", row.AgentID, "err", pathless(err))
		}
		if err := k.forget(ctx, row.SessionID); err != nil {
			return nil, err
		}
		k.o.Log.Warn("attn's copy of a transcript is gone from its home", "agent", row.AgentID)
		k.status.Lost++
	}
	return recorded, nil
}

// clean removes from the keeper's folder the unfinished copies and those not
// in recorded, by file name.
func (k *Keeper) clean(recorded map[string]bool) error {
	entries, err := os.ReadDir(k.o.Dir)
	if err != nil {
		return pathless(err)
	}
	var bytes int64
	for _, e := range entries {
		name := e.Name()
		session, copied := strings.CutSuffix(name, suffix)
		stray := copied && sessionIDShape.MatchString(session) && !recorded[name]
		if !stray && !strings.HasPrefix(name, tempName) {
			continue
		}
		info, err := e.Info()
		if err == nil {
			err = os.Remove(filepath.Join(k.o.Dir, name))
		}
		if err != nil {
			return pathless(err)
		}
		if stray {
			k.status.Unrecorded++
			bytes += info.Size()
		}
	}
	if n := k.status.Unrecorded; n > 0 {
		k.o.Log.Warn("removed copies of transcripts attn.db has no record of", "copies", n, "bytes", bytes)
	}
	return nil
}

// Status is how the keeping stands, as the last pass left it.
func (k *Keeper) Status() model.TranscriptsStatus {
	k.statusMu.Lock()
	defer k.statusMu.Unlock()
	st := k.status
	for _, f := range k.failures {
		if f.at.After(st.ErrorAt) {
			st.LastError, st.ErrorAgent, st.ErrorAt = f.what+": "+f.why, f.agent, f.at
		}
	}
	return st
}

// Transcript is how the transcript of c, an agent's current conversation,
// stands now; nil for one with nothing said in it yet, and when attn can't
// tell.
func (k *Keeper) Transcript(ctx context.Context, c state.LocalConversation) *model.AgentTranscript {
	if c.Harness != k.o.Harness || !sessionIDShape.MatchString(c.SessionID) {
		return nil
	}
	file, err := k.o.Files.TranscriptFile(c.Cwd, c.SessionID)
	if err != nil {
		k.o.Log.Debug("can't look for a transcript", "agent", c.AgentID, "err", pathless(err))
		return nil
	}
	row, err := k.keptOf(ctx, c.SessionID, file.Path == "")
	kept := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		k.o.Log.Debug("can't read the record of a copy", "agent", c.AgentID, "err", err)
		return nil
	}
	period := k.period()
	out := &model.AgentTranscript{PeriodDays: period.Days}
	switch {
	case file.Path != "":
		out.UnusedSince, out.DeletesAt = file.ModTime, file.ModTime.Add(days(period.Days))
		kept = kept && copyOf(row, file)
	case kept:
		out.DeletedAt = row.GoneAt
	case c.Begun:
		out.Gone = true
	default:
		return nil
	}
	if kept {
		out.KeptAt, out.KeptBytes = row.KeptAt, row.StoredBytes
	}
	return out
}

// period is how long Claude keeps an unused transcript, as the last pass read
// it, or before one, as Claude's own settings say.
func (k *Keeper) period() harness.Retention {
	k.statusMu.Lock()
	r := k.retention
	k.statusMu.Unlock()
	if r.Days == 0 {
		return k.o.Files.Retention(nil)
	}
	return r
}

// keptOf returns session's row, or store.ErrNotFound. gone says Claude no
// longer has the transcript, which the row then records the first time.
func (k *Keeper) keptOf(ctx context.Context, session string, gone bool) (store.KeptTranscript, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	row, err := k.o.Store.KeptOf(ctx, session)
	if err != nil || !gone || !row.GoneAt.IsZero() {
		return row, err
	}
	row.GoneAt = k.o.Now()
	return row, k.put(ctx, row)
}

// put and forget write and drop a copy's row. Callers hold mu, or run before
// anything else does.
func (k *Keeper) put(ctx context.Context, row store.KeptTranscript) error {
	return k.o.Store.Write(ctx, func(tx store.Tx) error { return tx.PutKeptTranscript(row) })
}

func (k *Keeper) forget(ctx context.Context, session string) error {
	return k.o.Store.Write(ctx, func(tx store.Tx) error { return tx.DropKeptTranscript(session) })
}

// path is where session's copy is.
func (k *Keeper) path(session string) string { return filepath.Join(k.o.Dir, session+suffix) }

// failed records and logs why a copy, read or restore of session's
// transcript, agent's, failed; the same again is logged once.
func (k *Keeper) failed(session, agent, what string, err error, copying bool) {
	const maxFailures = 256
	why := pathless(err).Error()
	k.statusMu.Lock()
	was, exists := k.failures[session]
	if !exists && len(k.failures) >= maxFailures {
		var oldestKey string
		var oldestAt time.Time
		first := true
		for s, f := range k.failures {
			if s == "" {
				continue
			}
			if first || f.at.Before(oldestAt) {
				oldestKey, oldestAt, first = s, f.at, false
			}
		}
		if !first {
			delete(k.failures, oldestKey)
		}
	}
	k.failures[session] = failure{agent: agent, what: what, why: why, at: k.o.Now(), copying: copying}
	k.statusMu.Unlock()
	if was.what == what && was.why == why {
		return
	}
	k.o.Log.Warn("keeping transcripts: "+what, "agent", agent, "err", why)
}

// mended forgets what went wrong with session's transcript.
func (k *Keeper) mended(session string) {
	k.statusMu.Lock()
	defer k.statusMu.Unlock()
	delete(k.failures, session)
}

// readWell forgets a failed read of session's copy, once one went well. It
// says nothing of whether the copy can be put back.
func (k *Keeper) readWell(session string) {
	k.statusMu.Lock()
	defer k.statusMu.Unlock()
	if k.failures[session].what == cantRead {
		delete(k.failures, session)
	}
}

// recovered forgets the failed copies that didn't fail in the pass now ending,
// which failed for the sessions in now.
func (k *Keeper) recovered(now map[string]bool) {
	k.statusMu.Lock()
	defer k.statusMu.Unlock()
	maps.DeleteFunc(k.failures, func(session string, f failure) bool { return f.copying && !now[session] })
}

// pathless returns err without the paths the os package puts in it: they name
// a session, and Claude's name the user and their projects, which no log or
// response may hold.
func pathless(err error) error {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		return fmt.Errorf("%s: %w", pe.Op, pe.Err)
	}
	if le, ok := errors.AsType[*os.LinkError](err); ok {
		return fmt.Errorf("%s: %w", le.Op, le.Err)
	}
	return err
}

func days(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }
