package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/textutil"
)

// Titles and context usage come from the transcript,
// <config>/projects/<enc(cwd)>/<session>.jsonl, where Claude appends an
// ai-title record about once a turn and an assistant record with token
// usage for every response. Transcripts reach tens of megabytes, with
// single lines over a megabyte, so they are read from the tail, then
// incrementally, within fixed bounds.

const (
	// tailBytes is how much of a transcript the first read takes. The latest
	// ai-title has been within about 30 KB of the end in every transcript seen.
	tailBytes = 2 << 20
	// stepBytes caps one later read; a bigger burst jumps to its tail.
	stepBytes = 256 << 10
	// maxLineBytes is the longest line decoded. ai-title lines are about 100
	// bytes and assistant records a few kilobytes; longer lines (attachments,
	// tool output, a rare long response whose usage the next one replaces) are
	// skipped unread.
	maxLineBytes = 64 << 10
	// locateRetry is how often a transcript that doesn't exist yet (none
	// exists before the first message) is looked for again.
	locateRetry = 10 * time.Second
	// maxEncodedDir is where Claude starts shortening a project directory
	// name, appending a hash of the cwd that can't be reproduced here.
	maxEncodedDir = 200
)

// sessionIDShape is a Claude session id, a UUID. Nothing else is ever put
// in a path.
var sessionIDShape = regexp.MustCompile(`^[0-9a-f-]{36}$`)

// markers are what a line may mention if it is a record attn reads: an
// ai-title, a response's usage, or a compaction. Other lines are skipped
// undecoded.
var markers = [][]byte{[]byte("ai-title"), []byte(`"usage"`), []byte("compact_boundary")}

// transcript is what attn keeps about one run's current conversation.
type transcript struct {
	sessionID  string
	path       string      // empty until found
	info       os.FileInfo // the file the offset belongs to
	offset     int64       // end of the last complete line read
	skipping   bool        // inside a line too long to decode
	title      string
	used       usage
	lastLocate time.Time
}

type transcripts struct {
	projectsDir string
	reader      *TranscriptReader
	now         func() time.Time
	log         *slog.Logger
	byRun       map[string]*transcript
}

func newTranscripts(configDir string, now func() time.Time, log *slog.Logger) *transcripts {
	return &transcripts{
		projectsDir: filepath.Join(configDir, "projects"),
		now:         now,
		log:         log,
		byRun:       map[string]*transcript{},
	}
}

// Read returns what sessionID's transcript, hosted by run key, says so far:
// its latest AI title ("" if none), and its last response's context use,
// zero before the first response and after a compaction. rawCwd, as Claude
// reported it, names the transcript's directory.
func (t *transcripts) Read(key, rawCwd, sessionID string) (string, usage) {
	tr := t.byRun[key]
	if tr == nil || tr.sessionID != sessionID {
		// A new run, or /clear started a new conversation in this one.
		tr = &transcript{sessionID: sessionID}
		t.byRun[key] = tr
	}
	if !sessionIDShape.MatchString(sessionID) {
		return "", usage{}
	}
	if tr.path == "" {
		now := t.now()
		if !tr.lastLocate.IsZero() && now.Sub(tr.lastLocate) < locateRetry {
			return tr.title, tr.used
		}
		tr.lastLocate = now
		if tr.path = t.locate(key, rawCwd, sessionID); tr.path == "" {
			return tr.title, tr.used
		}
	}
	if err := tr.follow(); err != nil {
		// The file went away or became unreadable: look for it again, and keep
		// what it gave, which is still this conversation's.
		t.log.Debug("transcript unreadable", "run", key, ErrAttr(err))
		tr.path, tr.info = "", nil
	}
	return tr.title, tr.used
}

// Forget drops state for runs that are no longer live.
func (t *transcripts) Forget(live map[string]bool) {
	for key := range t.byRun {
		if !live[key] {
			delete(t.byRun, key)
		}
	}
}

func (t *transcripts) locate(key, rawCwd, sessionID string) string {
	var (
		path string
		err  error
	)
	if t.reader != nil {
		path, err = t.reader.find(rawCwd, sessionID)
	} else {
		path, err = findTranscript(t.projectsDir, rawCwd, sessionID)
	}
	if err != nil {
		t.log.Debug("list transcript directories", "run", key, ErrAttr(err))
	}
	return path
}

// directTranscriptPath returns the direct expected transcript path for rawCwd
// when its encoded project directory fits within maxEncodedDir, else "".
func directTranscriptPath(projectsDir, rawCwd, sessionID string) string {
	enc := encodeProjectDir(rawCwd)
	if len(enc) > maxEncodedDir {
		return ""
	}
	return filepath.Join(projectsDir, enc, sessionID+".jsonl")
}

// findTranscript returns sessionID's transcript under projectsDir, or ""
// when it has none yet. It tries the directory Claude names after rawCwd,
// then every project directory (for a name too long to reproduce, or a
// session that changed directory). The error is a failed listing.
func findTranscript(projectsDir, rawCwd, sessionID string) (string, error) {
	if p := directTranscriptPath(projectsDir, rawCwd, sessionID); p != "" && isRegular(p) {
		return p, nil
	}
	return scanTranscript(projectsDir, rawCwd, sessionID)
}

// scanTranscript scans every project directory under projectsDir for
// sessionID's transcript.
func scanTranscript(projectsDir, rawCwd, sessionID string) (string, error) {
	file := sessionID + ".jsonl"
	enc := encodeProjectDir(rawCwd)
	dirs, err := os.ReadDir(projectsDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	if len(enc) > maxEncodedDir {
		prefix := enc[:maxEncodedDir] + "-"
		for _, d := range dirs {
			if p := filepath.Join(projectsDir, d.Name(), file); d.IsDir() && strings.HasPrefix(d.Name(), prefix) && isRegular(p) {
				return p, nil
			}
		}
	}
	for _, d := range dirs {
		if p := filepath.Join(projectsDir, d.Name(), file); d.IsDir() && isRegular(p) {
			return p, nil
		}
	}
	return "", nil
}

// encodeProjectDir names a cwd's project directory as Claude does:
// cwd.replace(/[^a-zA-Z0-9]/g, "-"). JavaScript matches per UTF-16 code
// unit, so a character outside the Basic Multilingual Plane (a surrogate
// pair) becomes two dashes, and every other non-alphanumeric one.
func encodeProjectDir(cwd string) string {
	var b strings.Builder
	b.Grow(len(cwd))
	for _, r := range cwd {
		switch {
		case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', '0' <= r && r <= '9':
			b.WriteRune(r)
		case r > 0xffff:
			b.WriteString("--")
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

func isRegular(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// follow reads what was appended since the last read, or the tail when the
// file is new to attn, truncated or replaced.
func (tr *transcript) follow() error {
	if tr.info != nil {
		if info, err := os.Stat(tr.path); err == nil && info.Mode() == tr.info.Mode() &&
			os.SameFile(tr.info, info) && info.Size() == tr.offset && info.ModTime().Equal(tr.info.ModTime()) {
			return nil
		}
	}
	f, info, err := openRegularInfo(tr.path)
	if err != nil {
		return err
	}
	defer f.Close()
	size := info.Size()
	if tr.info == nil || !os.SameFile(tr.info, info) || size < tr.offset {
		// A file new to attn: its tail says what its last response used.
		tr.info, tr.offset, tr.skipping, tr.used = info, 0, false, usage{}
		return tr.read(f, max(0, size-tailBytes), size)
	}
	tr.info = info
	switch {
	case size == tr.offset:
		return nil
	case size-tr.offset > stepBytes:
		return tr.read(f, size-stepBytes, size)
	}
	return tr.readFrom(f, tr.offset, size, tr.skipping)
}

// read reads [start, end), dropping the partial line it starts in unless
// start is the file's start. Inside a skip it starts one byte early: if
// that byte ends the previous line, the skip ends there and no line is
// lost.
func (tr *transcript) read(f *os.File, start, end int64) error {
	if start == 0 {
		return tr.readFrom(f, 0, end, false)
	}
	return tr.readFrom(f, start-1, end, true)
}

// readFrom reads complete lines in [start, end), keeping the last ai-title
// and response usage. skipping says start is inside a skipped line. An
// unterminated final line waits for the next read, unless it is already
// too long to decode, in which case it is skipped as it grows.
func (tr *transcript) readFrom(f *os.File, start, end int64, skipping bool) error {
	r := bufio.NewReaderSize(io.NewSectionReader(f, start, end-start), maxLineBytes)
	consumed := int64(0)
	for {
		line, err := r.ReadSlice('\n')
		switch {
		case err == nil:
			if !skipping {
				tr.consider(line)
			}
			skipping = false
			consumed += int64(len(line))
			continue
		case errors.Is(err, bufio.ErrBufferFull):
			skipping = true
			consumed += int64(len(line))
			continue
		case errors.Is(err, io.EOF):
			if skipping {
				consumed += int64(len(line))
			}
		default:
			return err
		}
		break
	}
	tr.offset, tr.skipping = start+consumed, skipping
	return nil
}

type record struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	AITitle string `json:"aiTitle"`
	// IsSidechain marks a subagent's record, which Claude now keeps in the
	// subagent's own transcript.
	IsSidechain bool `json:"isSidechain"`
	// IsUnmetered marks a response Claude leaves out of the context it counts.
	IsUnmetered bool `json:"isUnmetered"`
	Message     struct {
		Model string    `json:"model"`
		Usage *apiUsage `json:"usage"`
	} `json:"message"`
}

// consider takes in what line says: a new title, a response's usage and
// model, or a compaction, which empties the context until the next
// response, as Claude counts it. Only lines that mention a marker are
// decoded.
func (tr *transcript) consider(line []byte) {
	if !slices.ContainsFunc(markers, func(m []byte) bool { return bytes.Contains(line, m) }) {
		return
	}
	// A field of an unexpected type is left zero rather than losing the rest
	// of the record.
	var rec record
	err := json.Unmarshal(line, &rec)
	if _, mistyped := errors.AsType[*json.UnmarshalTypeError](err); err != nil && !mistyped {
		return
	}
	switch rec.Type {
	case "ai-title":
		if title := textutil.Clean(rec.AITitle, maxTitleRunes); title != "" {
			tr.title = title
		}
	case "assistant":
		if u, ok := usageOf(rec); ok {
			tr.used = u
		}
	case "system":
		// A compaction empties the context until the next response, keeping the
		// conversation's model.
		if rec.Subtype == "compact_boundary" {
			tr.used.tokens = 0
		}
	}
}
