package nodelog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/samsar/attn/internal/node"
)

// The log's files in its directory.
const (
	metaFile   = "log.json"
	baseFile   = "base.json"
	segmentExt = ".jsonl"
	// format is the layout version in log.json; a log of another layout is
	// moved aside and a new epoch begun.
	format = 1
)

// errBroken means the log on disk is unreadable beyond a crash-truncated
// last line, so it is moved aside. A file that fails to read (disk error,
// permission, no descriptors) is not broken: the log is kept and the node
// doesn't serve until it reads again.
var errBroken = errors.New("the log can't be read")

// Meta is log.json, as a node writes it in its log's directory. Follows
// is empty until an attn acknowledges the log.
type Meta struct {
	Format  int       `json:"format"`
	Node    string    `json:"node"`
	Epoch   string    `json:"epoch"`
	Follows string    `json:"follows,omitempty"`
	Began   time.Time `json:"began"`
}

// base is base.json: the view through the records no longer kept, and Lost,
// the unacknowledged records folded into it when the log passed its cap,
// which a reader behind it can't have.
type base struct {
	View node.View `json:"view"`
	Lost *node.Gap `json:"lost,omitempty"`
}

// segment is a file of records named <first seq>.jsonl.
type segment struct {
	first, last uint64
	size        int64
}

func (s segment) name() string { return strconv.FormatUint(s.first, 10) + segmentExt }

// entry is a kept record and its line as written, which a page carries
// verbatim.
type entry struct {
	rec node.Record
	raw json.RawMessage
}

// stored is a log as read from its directory.
type stored struct {
	meta    Meta
	base    base
	segs    []segment
	entries []entry
}

// load reads node nodeID's log in dir: fs.ErrNotExist for none, errBroken
// for one it can't read. A crash-truncated last line (never served) is cut
// off, and an empty segment begun for a record that never landed is removed.
func load(dir, nodeID string) (stored, error) {
	var s stored
	if err := readJSON(filepath.Join(dir, metaFile), &s.meta); err != nil {
		return s, err
	}
	switch {
	case s.meta.Format != format:
		return s, fmt.Errorf("%w: it is of layout %d, and this attn writes %d", errBroken, s.meta.Format, format)
	case s.meta.Node != nodeID:
		return s, fmt.Errorf("%w: it is node %s's, and this home's node is %s", errBroken, s.meta.Node, nodeID)
	case !validEpoch(s.meta.Epoch):
		return s, fmt.Errorf("%w: its epoch %q isn't one attn mints", errBroken, s.meta.Epoch)
	}
	if err := readJSON(filepath.Join(dir, baseFile), &s.base); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return s, err
	}
	firsts, err := segmentsIn(dir)
	if err != nil {
		return s, err
	}
	next := s.base.View.Seq + 1
	for i, first := range firsts {
		if first < next {
			// Already folded into the base; the node stopped before
			// removing the segment.
			if err := os.Remove(filepath.Join(dir, segment{first: first}.name())); err != nil {
				return s, fmt.Errorf("remove a folded segment: %w", err)
			}
			continue
		}
		if first != next {
			return s, fmt.Errorf("%w: a segment begins at record %d, not %d", errBroken, first, next)
		}
		seg, entries, err := readSegment(dir, first, i == len(firsts)-1)
		if err != nil {
			return s, err
		}
		if len(entries) == 0 {
			if err := os.Remove(filepath.Join(dir, seg.name())); err != nil {
				return s, fmt.Errorf("remove an empty segment: %w", err)
			}
			continue
		}
		s.segs, s.entries, next = append(s.segs, seg), append(s.entries, entries...), seg.last+1
	}
	return s, nil
}

// segmentsIn returns the first seq of each segment in dir, sorted.
func segmentsIn(dir string) ([]uint64, error) {
	names, err := filepath.Glob(filepath.Join(dir, "*"+segmentExt))
	if err != nil {
		return nil, fmt.Errorf("list the log's segments: %w", err)
	}
	firsts := make([]uint64, 0, len(names))
	for _, name := range names {
		first, err := strconv.ParseUint(strings.TrimSuffix(filepath.Base(name), segmentExt), 10, 64)
		if err != nil || first == 0 {
			return nil, fmt.Errorf("%w: %s is no segment attn writes", errBroken, filepath.Base(name))
		}
		firsts = append(firsts, first)
	}
	slices.Sort(firsts)
	return firsts, nil
}

// readSegment reads a segment's records, which must have consecutive seqs.
// In the last segment, a final line without a newline was cut short by a
// crash (lines are written whole, then synced) and is truncated.
func readSegment(dir string, first uint64, last bool) (segment, []entry, error) {
	seg := segment{first: first}
	path := filepath.Join(dir, seg.name())
	b, err := os.ReadFile(path)
	if err != nil {
		return seg, nil, fmt.Errorf("read %s: %w", seg.name(), err)
	}
	var entries []entry
	for len(b) > 0 {
		want := first + uint64(len(entries))
		line, rest, whole := bytes.Cut(b, []byte("\n"))
		if !whole && last {
			if err := os.Truncate(path, seg.size); err != nil {
				return seg, nil, fmt.Errorf("cut off the last line of %s: %w", seg.name(), err)
			}
			break
		}
		var rec node.Record
		if !whole || json.Unmarshal(line, &rec) != nil || rec.Seq != want {
			return seg, nil, fmt.Errorf("%w: %s holds a line it can't read at record %d", errBroken, seg.name(), want)
		}
		entries = append(entries, entry{rec: rec, raw: bytes.Clone(line)})
		seg.size += int64(len(line)) + 1
		b = rest
	}
	if len(entries) > 0 {
		seg.last = entries[len(entries)-1].rec.Seq
	}
	return seg, entries, nil
}

// readJSON decodes the file at path into v: fs.ErrNotExist when absent,
// errBroken when it doesn't decode, and any other read error as itself.
func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return err
	case err != nil:
		return fmt.Errorf("read %s: %w", filepath.Base(path), err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%w: %s: %w", errBroken, filepath.Base(path), err)
	}
	return nil
}

// writeJSON writes and syncs v to a temp file, then renames it over path,
// so a node stopped mid-write leaves the old file intact.
func writeJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode %s: %w", filepath.Base(path), err)
	}
	temp := path + ".tmp"
	f, err := os.OpenFile(temp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	_, werr := f.Write(b)
	if werr == nil {
		werr = f.Sync()
	}
	if err := errors.Join(werr, f.Close()); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if err := os.Rename(temp, path); err != nil {
		return fmt.Errorf("put %s in place: %w", filepath.Base(path), err)
	}
	return syncDir(filepath.Dir(path))
}

// syncDir syncs dir so names created or removed in it are durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("sync %s: %w", filepath.Base(dir), err)
	}
	serr := d.Sync()
	if err := errors.Join(serr, d.Close()); err != nil {
		return fmt.Errorf("sync %s: %w", filepath.Base(dir), err)
	}
	return nil
}

// moveAside renames the log in dir to log.broken-<time> beside it and
// returns the new path.
func moveAside(dir string, now time.Time) (string, error) {
	aside := filepath.Join(filepath.Dir(dir), "log.broken-"+now.UTC().Format("20060102T150405.000Z"))
	if err := os.Rename(dir, aside); err != nil {
		return "", fmt.Errorf("move the log aside: %w", err)
	}
	return aside, nil
}

// write appends rec as a synced line to the last segment, starting a new
// one past SegmentSize, and returns the line. A failed write is truncated
// away so the segment ends with the last record that landed. Callers hold
// mu.
func (l *Log) write(rec node.Record) (json.RawMessage, error) {
	raw, err := json.Marshal(rec)
	if err != nil {
		return nil, fmt.Errorf("encode record %d: %w", rec.Seq, err)
	}
	line := append(slices.Clip(raw), '\n')
	if l.file == nil || l.segs[len(l.segs)-1].size+int64(len(line)) > l.opts.SegmentSize {
		if err := l.beginSegment(rec.Seq); err != nil {
			return nil, err
		}
	}
	seg := &l.segs[len(l.segs)-1]
	_, err = l.file.Write(line)
	if err == nil {
		err = l.file.Sync()
	}
	if err != nil {
		err = fmt.Errorf("write record %d: %w", rec.Seq, err)
		if terr := l.file.Truncate(seg.size); terr != nil {
			return nil, errors.Join(err, fmt.Errorf("cut it off again: %w", terr))
		}
		return nil, err
	}
	seg.last, seg.size = rec.Seq, seg.size+int64(len(line))
	return raw, nil
}

// beginSegment closes the last segment and opens a new one starting at
// record first, syncing the directory. If the last segment is empty (its
// first write failed) it is reused instead. Callers hold mu.
func (l *Log) beginSegment(first uint64) error {
	if l.file != nil && l.segs[len(l.segs)-1].size == 0 {
		return nil
	}
	if err := l.closeSegment(); err != nil {
		return fmt.Errorf("close a full segment: %w", err)
	}
	seg := segment{first: first}
	f, err := os.OpenFile(filepath.Join(l.opts.Dir, seg.name()), os.O_CREATE|os.O_WRONLY|os.O_APPEND|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("begin a segment: %w", err)
	}
	if err := syncDir(l.opts.Dir); err != nil {
		return errors.Join(err, f.Close(), os.Remove(f.Name()))
	}
	l.file, l.segs = f, append(l.segs, seg)
	return nil
}

// openSegment opens the last segment for appending when the log is opened.
// Callers hold mu.
func (l *Log) openSegment() error {
	if len(l.segs) == 0 {
		return nil
	}
	f, err := os.OpenFile(filepath.Join(l.opts.Dir, l.segs[len(l.segs)-1].name()), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open the last segment: %w", err)
	}
	l.file = f
	return nil
}

// closeSegment closes the last segment, if one is open. Callers hold mu.
func (l *Log) closeSegment() error {
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}
