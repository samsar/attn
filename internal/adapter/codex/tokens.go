package codex

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"slices"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/textutil"
)

// Codex writes each response's tokens once, as it ends, in the rollout of the
// thread that asked for it (token_usage_record), a compaction's among them. So
// what a fork's rollout, or a subagent's, holds of its own thread is all it
// used, and nothing of the thread it began from.

// listedFor is how long a listing of the rollouts serves the conversations
// whose files are asked for one after another.
const listedFor = 5 * time.Second

// TokenFiles returns every rollout of thread sessionID's, those it left at a
// revert too, then those of its subagents and reviewers, each as it is now. It
// fails, rather than leave one out, when any rollout that may be one can't be
// read, or has moved: what is left out is counted again once it is back.
func (a *Adapter) TokenFiles(sessionID, _ string) ([]harness.TokenFile, error) {
	if !threadID.MatchString(sessionID) {
		return nil, nil
	}
	all, err := a.read.listing(false)
	if err != nil {
		return nil, err
	}
	files, gone, err := a.read.tokenFiles(all, sessionID)
	if gone && err == nil || errors.Is(err, fs.ErrNotExist) {
		// Moved, compressed or deleted since they were listed: one that a new
		// listing has, and that still isn't there, is no file.
		if all, err = a.read.listing(true); err == nil {
			files, _, err = a.read.tokenFiles(all, sessionID)
		}
	}
	return files, err
}

// listing is the home's rollouts, as of listedFor ago at most unless fresh.
func (r *Reader) listing(fresh bool) (rollouts, error) {
	r.listedMu.Lock()
	defer r.listedMu.Unlock()
	if !fresh && !r.listedAt.IsZero() && time.Since(r.listedAt) < listedFor {
		return r.listed, nil
	}
	all, err := r.rollouts()
	if err == nil && all.unread > 0 {
		err = fmt.Errorf("%d of the folders Codex keeps its sessions in can't be read", all.unread)
	}
	if err != nil {
		return rollouts{}, err
	}
	r.listed, r.listedAt = all, time.Now()
	return all, nil
}

// tokenFiles are session's files among all, and whether any rollout that may be
// another has gone since they were listed.
func (r *Reader) tokenFiles(all rollouts, session string) (files []harness.TokenFile, gone bool, err error) {
	family, gone, err := r.family(context.Background(), all, session)
	if err != nil {
		return nil, gone, err
	}
	add := func(f rolloutFile, subagents bool) error {
		info, err := f.stat()
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			dev, ino, _ := platform.FileID(info)
			files = append(files, harness.TokenFile{Path: r.homePath(f), Subagents: subagents, Device: dev, Inode: ino, Size: info.Size()})
		}
		return nil
	}
	for _, f := range all.of(session) {
		if err := add(f, false); err != nil {
			return nil, gone, err
		}
	}
	for _, f := range family {
		if err := add(f.rolloutFile, true); err != nil {
			return nil, gone, err
		}
	}
	return files, gone, nil
}

// homePath is the path f was made at, which names it for good: Codex archives,
// compresses and expands a rollout, all under the same name.
func (r *Reader) homePath(f rolloutFile) string {
	name := filepath.Base(f.path) // rollout-2026-01-02T…
	return filepath.Join(r.home, sessionsDir, name[8:12], name[13:15], name[16:18], name)
}

// ReadTokens reads f on from place, as harness.Tokens says. A compressed
// rollout is read whole, and then has no more to say until it is expanded,
// which makes another file of it.
func (a *Adapter) ReadTokens(_ string, f harness.TokenFile, from harness.TokenPlace, loc *time.Location, maxBytes int64) (_ harness.TokenRead, err error) {
	of, ok := rolloutAt(f.Path)
	if !ok {
		return harness.TokenRead{}, errors.New("not a Codex rollout")
	}
	all, err := a.read.listing(false)
	if err != nil {
		return harness.TokenRead{}, err
	}
	if at, ok := all.byID[of.id]; ok {
		of = at
	}
	s, err := openStream(of.path)
	if errors.Is(err, fs.ErrNotExist) {
		return harness.TokenRead{}, harness.ErrPlaceNotOfFile // moved since it was listed
	}
	if err != nil {
		return harness.TokenRead{}, pathless(err)
	}
	defer func() { err = errors.Join(err, pathless(s.close())) }()
	dev, ino, _ := platform.FileID(s.info)
	if from != (harness.TokenPlace{}) && (from.Device != dev || from.Inode != ino || s.info.Size() < from.Offset) {
		return harness.TokenRead{}, harness.ErrPlaceNotOfFile
	}
	r := tokenReading{thread: of.thread, loc: loc, place: from, days: map[dayModel]*harness.TokenDay{}}
	r.place.Device, r.place.Inode = dev, ino
	if s.packed {
		if from.Offset > 0 {
			return r.read(false), nil
		}
		maxBytes = maxUnpacked
	} else if _, err := s.file.Seek(from.Offset, io.SeekStart); err != nil {
		return harness.TokenRead{}, pathless(err)
	}
	unfinished, err := r.lines(bufio.NewReaderSize(s, blockBytes), maxBytes)
	if err != nil {
		return harness.TokenRead{}, pathless(err)
	}
	if s.packed {
		r.place.Offset, unfinished = s.info.Size(), false
	}
	return r.read(unfinished), nil
}

// maxUnpacked is past the end of any compressed rollout.
const maxUnpacked = 1 << 62

type dayModel struct{ day, model string }

// tokenReading is a rollout's read under way: its thread, the zone days are
// in, where it is, and what it counted.
type tokenReading struct {
	thread string
	loc    *time.Location
	place  harness.TokenPlace
	days   map[dayModel]*harness.TokenDay
}

// lines takes in's lines, until those taken come to maxBytes or more or none
// is left, reporting whether the last has no end yet, which is left where it is.
func (r *tokenReading) lines(in *bufio.Reader, maxBytes int64) (unfinished bool, err error) {
	for begun := r.place.Offset; r.place.Offset-begun < maxBytes; {
		l, size, err := nextLine(in)
		if errors.Is(err, io.EOF) {
			return size > 0, nil
		}
		if err != nil {
			return false, err
		}
		r.take(l, size)
		r.place.Offset += size
	}
	return false, nil
}

// nextLine reads in's next line, size bytes with its newline: whole, or its
// beginning alone for one past maxLine. It is io.EOF for one with no newline.
// The line is valid until the next read.
func nextLine(in *bufio.Reader) (l []byte, size int64, err error) {
	var long []byte
	for {
		part, err := in.ReadSlice('\n')
		size += int64(len(part))
		switch {
		case err == nil && long == nil:
			return part, size, nil
		case len(long) < maxLine:
			long = append(long, part...)
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return long, size, err
		}
	}
}

// take takes in a line of size bytes, l being all of it or its beginning: one
// too long is passed over, and counted unless its beginning says that it is
// none of these.
func (r *tokenReading) take(l []byte, size int64) {
	m := lineStart.FindSubmatch(l[:min(len(l), startBytes)])
	if m != nil && string(m[3]) != typeUsage {
		return
	}
	if size > int64(len(l)) {
		r.place.Skipped++
		return
	}
	read, _ := parseLine(l)
	u := read.usage(r.thread)
	if u == nil || read.at.IsZero() {
		return
	}
	// One Codex wrote again, unsure that it had, is one.
	id := textutil.Clean(u.Response, nameRunes)
	if id != "" && id == r.place.LastResponse {
		return
	}
	r.place.LastResponse = id
	k := dayModel{day: read.at.In(r.loc).Format(time.DateOnly), model: textutil.Clean(read.payload.Model, nameRunes)}
	d := r.days[k]
	if d == nil {
		d = &harness.TokenDay{Day: k.day, Model: k.model}
		r.days[k] = d
	}
	d.Responses++
	d.Input += u.Used.fresh()
	d.CacheWrite += u.Used.CacheWrite
	d.CacheRead += u.Used.CacheRead
	d.Output += u.Used.Output // reasoning's among them
}

// read is what the reading found, in a stable order.
func (r *tokenReading) read(unfinished bool) harness.TokenRead {
	out := harness.TokenRead{Place: r.place, Unfinished: unfinished}
	for _, d := range r.days {
		out.Days = append(out.Days, *d)
	}
	slices.SortFunc(out.Days, func(a, b harness.TokenDay) int {
		return cmp.Or(cmp.Compare(a.Day, b.Day), cmp.Compare(a.Model, b.Model))
	})
	return out
}
