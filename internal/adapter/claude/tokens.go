package claude

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/platform"
)

// The tokens each response used, as Claude records them. As of Claude Code
// 2.1.305 a conversation's responses are in its transcript and its
// subagents' and workflow agents' own (<session>/subagents/agent-*.jsonl
// and <session>/subagents/workflows/<id>/agent-*.jsonl; a workflow's
// journal.jsonl holds none). Claude writes an assistant record per content
// block, each carrying the response's usage under the same message.id,
// consecutively, with output_tokens rising as it streams. So a response
// counts once: input, cache writes and cache reads from its first record,
// output the highest any record says. Claude also writes its own running
// totals in cost-state records (untimed, per process by startTime; a
// resumed process carries its totals on, never decreasing). They count
// requests no record shows, so the newest per process is kept alongside.

const (
	// tokenLineBytes is the longest line read; a longer one is skipped to its
	// end and counted, never held whole.
	tokenLineBytes = 16 << 20
)

// tokenMarkers mark the only lines decoded: a response's usage, and
// Claude's totals.
var tokenMarkers = [][]byte{[]byte(`"usage"`), []byte(`"cost-state"`)}

var _ harness.Tokens = (*Adapter)(nil)

// TokenFiles returns sessionID's transcript, where the reader finds it,
// then its subagents' and workflow agents' transcripts beside it, each a
// regular file as it is now; none when no transcript is found.
func (a *Adapter) TokenFiles(sessionID, cwd string) ([]harness.TokenFile, error) {
	if !sessionIDShape.MatchString(sessionID) {
		return nil, nil
	}
	path, err := a.reader.find(cwd, sessionID)
	if err != nil || path == "" {
		return nil, pathless(err)
	}
	main, ok, err := tokenFile(path, false)
	if err != nil || !ok {
		return nil, pathless(err)
	}
	files := []harness.TokenFile{main}
	dirs, err := subagentDirs(path)
	if err != nil {
		return nil, pathless(err)
	}
	for _, dir := range dirs {
		found, err := agentFiles(dir)
		if err != nil {
			return nil, err
		}
		files = append(files, found...)
	}
	return files, nil
}

// agentFiles returns the agent transcripts in dir (agent-*.jsonl), sorted
// by name; none when dir is missing.
func agentFiles(dir string) ([]harness.TokenFile, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, pathless(err)
	}
	var out []harness.TokenFile
	for _, e := range entries {
		if name := e.Name(); !strings.HasPrefix(name, "agent-") || filepath.Ext(name) != ".jsonl" {
			continue
		}
		f, ok, err := tokenFile(filepath.Join(dir, e.Name()), true)
		if err != nil {
			return nil, pathless(err)
		}
		if ok {
			out = append(out, f)
		}
	}
	return out, nil
}

// tokenFile describes the file at path as it is now if it is a regular
// file, never a link to one; ok is false for anything else or nothing.
func tokenFile(path string, subagents bool) (harness.TokenFile, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return harness.TokenFile{}, false, nil
	}
	if err != nil {
		return harness.TokenFile{}, false, err
	}
	if !info.Mode().IsRegular() {
		return harness.TokenFile{}, false, nil
	}
	dev, ino, _ := platform.FileID(info)
	return harness.TokenFile{Path: path, Subagents: subagents, Device: dev, Inode: ino, Size: info.Size()}, true, nil
}

// tokenLine is what a line holding a response's usage, or Claude's totals,
// says of them.
type tokenLine struct {
	Type        string `json:"type"`
	Timestamp   string `json:"timestamp"`
	IsUnmetered bool   `json:"isUnmetered"`
	Message     struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage *struct {
			InputTokens              int64 `json:"input_tokens"`
			OutputTokens             int64 `json:"output_tokens"`
			CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
			CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
	// A cost-state record: Claude's totals for one process of the
	// conversation.
	SessionID         string                `json:"sessionId"`
	StartTime         int64                 `json:"startTime"`
	TotalCostUSD      float64               `json:"totalCostUSD"`
	TotalAPIDuration  int64                 `json:"totalAPIDuration"`
	TotalDuration     int64                 `json:"totalDuration"`
	TotalLinesAdded   int64                 `json:"totalLinesAdded"`
	TotalLinesRemoved int64                 `json:"totalLinesRemoved"`
	ModelUsage        map[string]modelUsage `json:"modelUsage"`
}

type modelUsage struct {
	InputTokens              int64 `json:"inputTokens"`
	OutputTokens             int64 `json:"outputTokens"`
	CacheReadInputTokens     int64 `json:"cacheReadInputTokens"`
	CacheCreationInputTokens int64 `json:"cacheCreationInputTokens"`
}

// tokenLineScanPool reuses lineScan buffers across ReadTokens calls. Lines
// larger than maxPooledTokenLine are not retained in the pool.
const maxPooledTokenLine = 4 << 20

var tokenLineScanPool = sync.Pool{New: func() any { return newLineScan() }}

// ReadTokens reads f, a file of conversation sessionID's, on from place:
// its complete lines, as far as maxBytes and the end of the line there, so
// a line longer than maxBytes is still read past. An unterminated last line
// is left for a later read and reported (Unfinished). A place from another
// file, or past f's end, is refused (harness.ErrPlaceNotOfFile).
func (*Adapter) ReadTokens(sessionID string, f harness.TokenFile, from harness.TokenPlace, loc *time.Location, maxBytes int64) (harness.TokenRead, error) {
	file, info, err := openRegularInfo(f.Path)
	if err != nil {
		return harness.TokenRead{}, pathless(err)
	}
	defer file.Close()
	dev, ino, _ := platform.FileID(info)
	fresh := from == harness.TokenPlace{}
	if !fresh && (from.Device != dev || from.Inode != ino || info.Size() < from.Offset) {
		return harness.TokenRead{}, harness.ErrPlaceNotOfFile
	}
	end, err := lineStop(file, from.Offset+max(maxBytes, 0), info.Size())
	if err != nil {
		return harness.TokenRead{}, pathless(err)
	}
	r := tokenReading{session: sessionID, subagents: f.Subagents, loc: loc, place: from, days: map[dayModel]*harness.TokenDay{}, totals: map[int64]harness.TokenTotal{}}
	r.place.Device, r.place.Inode = dev, ino
	scan := tokenLineScanPool.Get().(*lineScan)
	stopped, err := scan.each(file, from.Offset, end, tokenLineBytes, r.take)
	if cap(scan.line) > maxPooledTokenLine {
		scan.line = make([]byte, 0, workLineBytes)
	} else {
		scan.line = scan.line[:0]
	}
	tokenLineScanPool.Put(scan)
	if err != nil {
		return harness.TokenRead{}, pathless(err)
	}
	r.place.Offset = stopped
	read := r.read()
	read.Unfinished = end == info.Size() && stopped < end
	return read, nil
}

// lineStop returns at if a line starts there, otherwise where the line
// containing at ends, past its newline; size if none ends before.
func lineStop(f io.ReaderAt, at, size int64) (int64, error) {
	if at >= size {
		return size, nil
	}
	if at == 0 {
		return 0, nil
	}
	var prev [1]byte
	if _, err := f.ReadAt(prev[:], at-1); err != nil {
		return 0, err
	}
	if prev[0] == '\n' {
		return at, nil
	}
	buf := make([]byte, blockBytes)
	for pos := at; pos < size; {
		n, err := f.ReadAt(buf[:min(int64(len(buf)), size-pos)], pos)
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		if i := bytes.IndexByte(buf[:n], '\n'); i >= 0 {
			return pos + int64(i) + 1, nil
		}
		if n == 0 {
			break
		}
		pos += int64(n)
	}
	return size, nil
}

type dayModel struct{ day, model string }

// tokenReading is a file read under way: its conversation, whether it is a
// subagent file, the zone days are in, the position, and the counts.
type tokenReading struct {
	session   string
	subagents bool
	loc       *time.Location
	place     harness.TokenPlace
	days      map[dayModel]*harness.TokenDay
	totals    map[int64]harness.TokenTotal
}

// take takes in one line of size bytes, line being its first bytes: a line
// past tokenLineBytes is skipped and counted, one without a marker is
// skipped undecoded.
func (r *tokenReading) take(line []byte, _, size int64) {
	if int64(len(line)) < size {
		r.place.Skipped++
		return
	}
	if rest, ok := bytes.CutPrefix(line, []byte(`{"type":"`)); ok {
		if !bytes.HasPrefix(rest, []byte(`assistant"`)) && !bytes.HasPrefix(rest, []byte(`cost-state"`)) {
			return
		}
	}
	if !slices.ContainsFunc(tokenMarkers, func(m []byte) bool { return bytes.Contains(line, m) }) {
		return
	}
	if !bytes.Contains(line, []byte(`"assistant"`)) && !bytes.Contains(line, []byte(`"cost-state"`)) {
		return
	}
	// A field of an unexpected type is left zero rather than losing the rest
	// of the record.
	var l tokenLine
	err := json.Unmarshal(line, &l)
	if _, mistyped := errors.AsType[*json.UnmarshalTypeError](err); err != nil && !mistyped {
		return
	}
	switch l.Type {
	case "assistant":
		r.response(l)
	case "cost-state":
		r.total(l)
	}
}

// response counts a response's record: the first of a response whole, and
// a further one of the last counted response for the output it adds only.
// Claude's own (<synthetic>), unmetered and untimed records don't count.
func (r *tokenReading) response(l tokenLine) {
	m := l.Message
	if m.Usage == nil || m.ID == "" || m.Model == syntheticModel || l.IsUnmetered {
		return
	}
	at, err := time.Parse(time.RFC3339Nano, l.Timestamp)
	if err != nil {
		return
	}
	k := dayModel{day: at.In(r.loc).Format(time.DateOnly), model: m.Model}
	d := r.days[k]
	if d == nil {
		d = &harness.TokenDay{Day: k.day, Model: k.model}
		r.days[k] = d
	}
	out := m.Usage.OutputTokens
	if m.ID == r.place.LastResponse {
		if out > r.place.LastOutput {
			d.Output += out - r.place.LastOutput
			r.place.LastOutput = out
		}
		return
	}
	d.Responses++
	d.Input += m.Usage.InputTokens
	d.CacheWrite += m.Usage.CacheCreationInputTokens
	d.CacheRead += m.Usage.CacheReadInputTokens
	d.Output += out
	r.place.LastResponse, r.place.LastOutput = m.ID, out
}

// total keeps Claude's totals for a process of the conversation from its
// newest record, if it is in the conversation's own transcript and has its
// id (a fork begins with its source's).
func (r *tokenReading) total(l tokenLine) {
	if r.subagents || l.SessionID != r.session || l.StartTime <= 0 {
		return
	}
	t := harness.TokenTotal{
		Process: l.StartTime, CostUSD: l.TotalCostUSD, LinesAdded: l.TotalLinesAdded, LinesRemoved: l.TotalLinesRemoved,
		APIMS: l.TotalAPIDuration, DurationMS: l.TotalDuration,
	}
	for _, u := range l.ModelUsage {
		t.Input += u.InputTokens
		t.Output += u.OutputTokens
		t.CacheRead += u.CacheReadInputTokens
		t.CacheWrite += u.CacheCreationInputTokens
	}
	r.totals[l.StartTime] = t
}

// read returns what the reading found, in a stable order.
func (r *tokenReading) read() harness.TokenRead {
	out := harness.TokenRead{Place: r.place}
	for _, d := range r.days {
		if d.Responses > 0 || d.Output > 0 {
			out.Days = append(out.Days, *d)
		}
	}
	slices.SortFunc(out.Days, func(a, b harness.TokenDay) int {
		return cmp.Or(cmp.Compare(a.Day, b.Day), cmp.Compare(a.Model, b.Model))
	})
	for _, t := range r.totals {
		out.Totals = append(out.Totals, t)
	}
	slices.SortFunc(out.Totals, func(a, b harness.TokenTotal) int { return cmp.Compare(a.Process, b.Process) })
	return out
}
