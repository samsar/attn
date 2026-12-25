package antigravity

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/samsar/attn/internal/looks"
)

// Two agys can have been on one conversation though no look found both there: one that
// came and went between two looks, or before this attn was there. Its log says so, and
// stays when it has ended. So each look goes through agy's log folder, and reads on in
// those written to since the first of the agents there now came to its conversation.

// search is one look at agy's logs, in dir.
type search struct {
	dir string
	// was is what the ones before read, by name, nil for the first, look this one's
	// number, and last that of the last that saw which logs there are.
	was        map[string]logRead
	look, last int
	// holders are the logs that agys had open when last looked at.
	holders map[string]holder
	since   time.Time
	now     time.Time
	limit   time.Duration
}

// holder is the agy that has a log open: when it began, and whether it is there still.
type holder struct {
	began time.Time
	there bool
}

// run reads the logs. all says that each was read to its end; one that can't be read is
// as none, and what it said before stays known.
func (s search) run() (logs map[string]logRead, all bool, err error) {
	files, err := os.ReadDir(s.dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, false, err
	}
	logs, all = map[string]logRead{}, true
	began, reads := time.Now(), 0
	more := func() bool {
		reads++
		return reads == 1 || time.Since(began) < s.limit
	}
	for _, f := range slices.Backward(files) { // the newest first
		name := f.Name()
		if !logFile.MatchString(name) {
			continue
		}
		info, err := f.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue // it has gone since
		} else if err != nil {
			return nil, false, err
		}
		r, known := s.was[name]
		by, held := s.holders[name]
		same := known && info.Size() == r.size && info.ModTime().Equal(r.written)
		if !known {
			r = logRead{name: name}
			if s.was != nil {
				r.look = s.last
			}
		}
		if !held && (same || s.was == nil) && info.ModTime().Before(s.since) {
			logs[name] = logRead{name: name, size: info.Size(), skipped: info.Size(), written: info.ModTime(), look: s.look}
			continue
		}
		// Whose log it is can tell the times in it.
		again := r.zone == nil && len(r.named) > 0 && r.began.IsZero() && !by.began.IsZero()
		if !same || !r.whole || again {
			if again || info.Size() < r.offset { // it was cut short, and is written anew
				r = logRead{name: name}
			}
			next, err := r.on(filepath.Join(s.dir, name), by.began, more)
			if err == nil {
				if next.after = r.after; !same {
					next.after = r.look
				}
				if at := info.ModTime(); at.Before(r.written.Add(-openSlack)) && (next.back.IsZero() || at.Before(next.back)) {
					next.back = at
				}
				r = next
				all = all && r.whole
			}
			r.whole, r.lost = r.whole && err == nil, err != nil
			r.size, r.written, r.ended = info.Size(), info.ModTime(), s.now
		}
		if r.whole {
			r.look = s.look
		}
		if by.there {
			r.ended = time.Time{}
		} else if r.ended.IsZero() {
			r.ended = s.now
		}
		logs[name] = r
	}
	return logs, all, nil
}

// readLogs takes in what agy's logs say now. found is what the agys hold open by the
// looks that worked, and ended are those that have gone.
func (a *Adapter) readLogs(ctx context.Context, found map[*agy]files, ended []*agy) {
	now := a.cfg.Now()
	s := search{
		dir: filepath.Join(a.cfg.Home, stateDir, logDir), was: a.logs, look: a.look, last: a.listed,
		holders: map[string]holder{}, since: now, now: now, limit: a.cfg.searchLimit,
	}
	for _, p := range slices.Concat(slices.Collect(maps.Values(a.agys)), ended) {
		name := p.held.log.name
		if got, ok := found[p]; ok {
			name = got.log.name
		}
		if name != "" {
			s.holders[name] = holder{p.proc.Start, a.agys[p.key] == p && !p.gone}
		}
		id := p.conversation()
		if came := p.stay(id).after; p.session() && (id != "" || p.heldAt.IsZero()) && came.Before(s.since) {
			s.since = came
		}
	}
	type answer struct {
		logs map[string]logRead
		all  bool
	}
	got, err := looks.Do(ctx, a.searches, "agy's logs", func() (answer, error) {
		logs, all, err := s.run()
		return answer{logs, all}, err
	})
	a.folder.note(a.cfg.Log, "Antigravity's logs", err)
	a.company = false
	if err != nil {
		a.unsearched++
		return
	}
	for name, r := range got.logs {
		if was := a.logs[name]; r.shows != "" && r.streams && r.version != "" {
			a.words[r.version] = true
		} else if _, held := s.holders[name]; !held && a.logs != nil && r.size != was.size && (!r.whole || a.mute(r)) {
			a.company = true
		}
	}
	a.logs, a.listed = got.logs, a.look
	if a.unsearched++; got.all {
		a.unsearched, a.searched = 0, now
	}
}

// mute reports whether r doesn't tell which conversation its agy is on, or that it has
// none: attn can't read it, or it names none, and none of an agy of its version did that
// attn knows of, so it can say so in other words.
func (a *Adapter) mute(r logRead) bool {
	return r.lost || r.shows == "" && !a.words[r.version]
}
