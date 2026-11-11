package claude

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	testSession = "00000000-0000-4000-8000-0000000000aa"
	testCwd     = "/Users/test/projects/alpha"
	testRun     = "pid:1001:1790000000001001"
)

// titleFixture is a transcripts over a temporary config dir, with a clock
// the test moves.
type titleFixture struct {
	t           *testing.T
	transcripts *transcripts
	now         time.Time
	config      string
}

func newTitleFixture(t *testing.T) *titleFixture {
	t.Helper()
	f := &titleFixture{t: t, now: testNow, config: t.TempDir()}
	f.transcripts = newTranscripts(f.config, func() time.Time { return f.now }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return f
}

// path returns where Claude keeps the transcript of session in cwd.
func (f *titleFixture) path(cwd, session string) string {
	return filepath.Join(f.config, "projects", encodeProjectDir(cwd), session+".jsonl")
}

func (f *titleFixture) title() string {
	title, _ := f.transcripts.Read(testRun, testCwd, testSession)
	return title
}

func (f *titleFixture) used() usage {
	_, used := f.transcripts.Read(testRun, testCwd, testSession)
	return used
}

func aiTitle(t *testing.T, title string) string {
	return jsonLine(t, map[string]string{"type": "ai-title", "aiTitle": title, "sessionId": testSession})
}

func jsonLine(t *testing.T, v map[string]string) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

// filler returns a non-title transcript line of about n bytes.
func filler(n int) string {
	return `{"type":"user","message":"` + strings.Repeat("x", max(n-30, 0)) + `"}` + "\n"
}

func writeFile(t *testing.T, path string, parts ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(parts, "")), 0o600); err != nil {
		t.Fatal(err)
	}
}

func appendFile(t *testing.T, path string, parts ...string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Join(parts, "")); err != nil {
		t.Fatal(err)
	}
}

// fillerBytes returns about n bytes of filler lines.
func fillerBytes(n int) string {
	line := filler(1000)
	return strings.Repeat(line, n/len(line)+1)
}

func TestTitleLatestWins(t *testing.T) {
	f := newTitleFixture(t)
	writeFile(t, f.path(testCwd, testSession), filler(200), aiTitle(t, "first"), filler(300), aiTitle(t, "second"), filler(100))
	if got := f.title(); got != "second" {
		t.Errorf("title = %q, want the latest", got)
	}
}

func TestTitleOnlyInTheTail(t *testing.T) {
	f := newTitleFixture(t)
	// Older than the 2 MiB tail: never seen.
	writeFile(t, f.path(testCwd, testSession), aiTitle(t, "too early"), fillerBytes(3<<20), aiTitle(t, "in the tail"), fillerBytes(512<<10))
	if got := f.title(); got != "in the tail" {
		t.Errorf("title = %q", got)
	}

	f = newTitleFixture(t)
	writeFile(t, f.path(testCwd, testSession), aiTitle(t, "too early"), fillerBytes(3<<20))
	if got := f.title(); got != "" {
		t.Errorf("title = %q, from before the tail", got)
	}
}

func TestTitleFollowsAppends(t *testing.T) {
	f := newTitleFixture(t)
	path := f.path(testCwd, testSession)
	writeFile(t, path, filler(100), aiTitle(t, "first"))
	if got := f.title(); got != "first" {
		t.Fatalf("title = %q", got)
	}
	appendFile(t, path, filler(500), aiTitle(t, "renamed"), filler(50))
	if got := f.title(); got != "renamed" {
		t.Errorf("title = %q after an append", got)
	}
	if got := f.title(); got != "renamed" {
		t.Errorf("title = %q with nothing appended", got)
	}
}

// More than 256 KiB appended at once: only the burst's tail is read.
func TestTitleBurstJumpsToTail(t *testing.T) {
	f := newTitleFixture(t)
	path := f.path(testCwd, testSession)
	writeFile(t, path, aiTitle(t, "first"))
	f.title()

	appendFile(t, path, aiTitle(t, "skipped by the jump"), fillerBytes(300<<10))
	if got := f.title(); got != "first" {
		t.Errorf("title = %q: the head of a burst was read", got)
	}
	appendFile(t, path, fillerBytes(300<<10), aiTitle(t, "end of a burst"), filler(80))
	if got := f.title(); got != "end of a burst" {
		t.Errorf("title = %q", got)
	}
}

func TestTitleTruncatedOrReplacedFile(t *testing.T) {
	f := newTitleFixture(t)
	path := f.path(testCwd, testSession)
	writeFile(t, path, filler(4000), aiTitle(t, "before"))
	f.title()

	// Truncated and rewritten shorter: read from the start again.
	writeFile(t, path, aiTitle(t, "after truncation"))
	if got := f.title(); got != "after truncation" {
		t.Errorf("title = %q", got)
	}

	// Replaced by a new file, longer than the old offset.
	tmp := path + ".new"
	writeFile(t, tmp, filler(9000), aiTitle(t, "replaced"))
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	if got := f.title(); got != "replaced" {
		t.Errorf("title = %q after the file was replaced", got)
	}
}

// A line too long to decode is skipped, even an ai-title record, and even
// while still being written.
func TestTitleSkipsLongLines(t *testing.T) {
	f := newTitleFixture(t)
	path := f.path(testCwd, testSession)
	huge := jsonLine(t, map[string]string{"type": "ai-title", "aiTitle": "huge", "pad": strings.Repeat("p", 1<<20)})
	writeFile(t, path, aiTitle(t, "ok"), huge, filler(100))
	if got := f.title(); got != "ok" {
		t.Errorf("title = %q", got)
	}

	// A long line still being written, finished in a later poll.
	half := len(huge) / 2
	appendFile(t, path, huge[:half])
	if got := f.title(); got != "ok" {
		t.Errorf("title = %q mid-line", got)
	}
	appendFile(t, path, huge[half:], aiTitle(t, "after the long line"))
	if got := f.title(); got != "after the long line" {
		t.Errorf("title = %q", got)
	}
}

func TestTitlePartialLine(t *testing.T) {
	f := newTitleFixture(t)
	path := f.path(testCwd, testSession)
	line := aiTitle(t, "partial")
	writeFile(t, path, filler(100), line[:20])
	if got := f.title(); got != "" {
		t.Errorf("title = %q from half a line", got)
	}
	appendFile(t, path, line[20:])
	if got := f.title(); got != "partial" {
		t.Errorf("title = %q once the line completed", got)
	}
}

// No transcript before the first message: no title, and it is looked for
// again at most every 10s.
func TestTitleMissingThenCreated(t *testing.T) {
	f := newTitleFixture(t)
	if got := f.title(); got != "" {
		t.Errorf("title = %q without a transcript", got)
	}
	writeFile(t, f.path(testCwd, testSession), aiTitle(t, "found later"))
	f.now = f.now.Add(9 * time.Second)
	if got := f.title(); got != "" {
		t.Errorf("title = %q: looked again within 10s", got)
	}
	f.now = f.now.Add(time.Second)
	if got := f.title(); got != "found later" {
		t.Errorf("title = %q after 10s", got)
	}
}

func TestTitleRefusesBadSessionID(t *testing.T) {
	f := newTitleFixture(t)
	// What ../x would reach if it were joined into the path.
	writeFile(t, filepath.Join(f.config, "projects", "x.jsonl"), aiTitle(t, "escaped"))
	writeFile(t, filepath.Join(f.config, "projects", encodeProjectDir(testCwd), "x.jsonl"), aiTitle(t, "escaped"))
	if got, _ := f.transcripts.Read(testRun, testCwd, "../x"); got != "" {
		t.Errorf("title = %q for session id ../x", got)
	}
}

func TestTitleLongCwd(t *testing.T) {
	f := newTitleFixture(t)
	cwd := "/Users/test/" + strings.Repeat("deep/", 50)
	enc := encodeProjectDir(cwd)
	if len(enc) <= maxEncodedDir {
		t.Fatalf("encoding is %d chars; the test needs more than %d", len(enc), maxEncodedDir)
	}
	// Claude appends a hash attn can't reproduce.
	dir := filepath.Join(f.config, "projects", enc[:maxEncodedDir]+"-1x2y3z")
	writeFile(t, filepath.Join(dir, testSession+".jsonl"), aiTitle(t, "long cwd"))
	if got, _ := f.transcripts.Read(testRun, cwd, testSession); got != "long cwd" {
		t.Errorf("title = %q", got)
	}
}

// A session that changed directory is found in whichever project
// directory holds it.
func TestTitleInAnotherProjectDir(t *testing.T) {
	f := newTitleFixture(t)
	writeFile(t, f.path("/Users/test/projects/started-here", testSession), aiTitle(t, "moved"))
	if got := f.title(); got != "moved" {
		t.Errorf("title = %q", got)
	}
}

func TestTitleCleaned(t *testing.T) {
	f := newTitleFixture(t)
	writeFile(t, f.path(testCwd, testSession), aiTitle(t, "\x1b]52;c;aGk=\x07fix\nthe \x1b[2Jrace\u009b"))
	if got := f.title(); got != "]52;c;aGk=fix the [2Jrace" {
		t.Errorf("title = %q", got)
	}
}

func TestTitleForget(t *testing.T) {
	f := newTitleFixture(t)
	writeFile(t, f.path(testCwd, testSession), aiTitle(t, "kept"))
	f.title()
	f.transcripts.Forget(map[string]bool{testRun: true})
	if len(f.transcripts.byRun) != 1 {
		t.Fatalf("a live run was forgotten")
	}
	f.transcripts.Forget(map[string]bool{})
	if len(f.transcripts.byRun) != 0 {
		t.Errorf("%d entries kept after their run disappeared", len(f.transcripts.byRun))
	}
}

// /clear starts a new conversation in the same run: the old one's title
// and position are dropped.
func TestTitleNewConversation(t *testing.T) {
	f := newTitleFixture(t)
	writeFile(t, f.path(testCwd, testSession), aiTitle(t, "old conversation"))
	f.title()
	next := "00000000-0000-4000-8000-0000000000bb"
	if got, _ := f.transcripts.Read(testRun, testCwd, next); got != "" {
		t.Errorf("title = %q for a conversation with no transcript yet", got)
	}
}

func TestEncodeProjectDir(t *testing.T) {
	tests := map[string]string{
		"/Users/test/projects/attn": "-Users-test-projects-attn",
		"/Users/test/my.project_x":  "-Users-test-my-project-x",
		// One dash per UTF-16 code unit, as JavaScript counts them.
		"/Users/test/é😀 x": "-Users-test-----x",
	}
	for in, want := range tests {
		if got := encodeProjectDir(in); got != want {
			t.Errorf("encodeProjectDir(%q) = %q, want %q", in, got, want)
		}
	}
}
