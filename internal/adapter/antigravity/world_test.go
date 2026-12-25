package antigravity

import (
	"bytes"
	"cmp"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/terminal/locate"
)

const testUID = 501

// The conversations of the tests, by the shape of agy's ids.
const (
	convA = "0000000a-0000-4000-8000-00000000000a"
	convB = "0000000b-0000-4000-8000-00000000000b"
	convC = "0000000c-0000-4000-8000-00000000000c"
	convD = "0000000d-0000-4000-8000-00000000000d"
)

// world is a home of agy's, with the locks, databases and logs a test puts
// there, and a made-up process table. Everything runs in a synctest bubble, so
// that a call that hangs costs no time and none that doesn't can seem to.
type world struct {
	t     *testing.T
	home  string
	now   time.Time
	procs map[int]*proc
	dbs   map[string]*sql.DB
	log   bytes.Buffer
	logs  []string // each agy's own
	a     *Adapter
	// cfg is what the adapter was made with, for a new one as the daemon
	// restarts.
	cfg Config
	// listErr, infoErr and statErr fail those calls; statHang, while not nil,
	// keeps a look at agy's folders from answering.
	listErr, infoErr, statErr error
	statHang                  chan struct{}
	statements                map[string]bool
	onRead                    func() // once, as the next look begins to read
	onListed                  func() // once, as the next look has listed the processes
	back                      time.Duration
	disk                      time.Duration // how far its disk's clock is ahead
	onStat                    func(path string) error
	installed                 string // the file /opt/agy is, "" for none
	// changed is locked for a moment by a test that has changed the world, and
	// by a look on a node's own goroutine before it reads it: a bubble puts the
	// two in order, but tells the race detector nothing of it.
	changed sync.Mutex
}

// proc is a process of a world's.
type proc struct {
	platform.Proc
	w        *world
	argv     []string
	exe, dir string
	open     []platform.OpenFile
	// openErr, exeErr, argsErr and placeErr fail the looks at it, and hang, while
	// not nil, keeps them from answering; asked counts those at its open files.
	openErr, exeErr, argsErr, placeErr error
	hang                               chan struct{}
	asked                              atomic.Int64
	// log is the path of its log, "" for one elsewhere, last written to at wrote.
	log      string
	wrote    time.Time
	reworded bool
	// other says which of its log's lines alone are in other words: the one that names
	// each conversation, that of a redraw, and that of one with no conversation open.
	other struct{ names, redraws, idles bool }
	// news is when its log last changed, by the real clock.
	news time.Time
	// unwritten is what it has to write in the log at path to, which isn't there yet.
	to, unwritten string
}

// begins is when it is in a new world.
var begins = time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)

func inWorld(t *testing.T, test func(t *testing.T, w *world)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) { test(t, newWorld(t)) })
}

func newWorld(t *testing.T) *world {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, home: home, now: begins, procs: map[int]*proc{}, dbs: map[string]*sql.DB{}, statements: map[string]bool{}}
	for _, dir := range []string{locksDir, stepsDir, logDir} {
		if err := os.MkdirAll(filepath.Join(home, stateDir, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	w.makeDB(summaries, "summaries-1.6.4.sql")
	w.cfg = Config{
		Bin: "/opt/agy", Home: home, UID: testUID, OS: "darwin", UsageHome: filepath.Join(t.TempDir(), "attn", "agy"),
		Processes: w.processes, ProcInfo: w.info, ProcArgs: w.args, ProcExe: w.exeOf, ProcDir: w.dirOf, OpenFiles: w.openFiles, Stat: w.stat,
		Locate: w.locate,
		Now:    func() time.Time { return w.now },
		Log:    slog.New(slog.NewTextHandler(&w.log, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Statements: func(q string) {
			w.statements[q] = true
			if do := w.onRead; do != nil {
				w.onRead = nil
				do()
			}
		},
	}
	w.a = New(w.cfg)
	return w
}

// clear empties the world for another test, but for its databases, which stay open:
// making one anew writes more than most tests do.
func (w *world) clear() {
	w.t.Helper()
	for _, dir := range []string{locksDir, logDir} {
		if err := os.RemoveAll(w.path(dir)); err != nil {
			w.t.Fatal(err)
		}
		if err := os.Mkdir(w.path(dir), 0o700); err != nil {
			w.t.Fatal(err)
		}
	}
	for name := range w.dbs {
		table := "steps"
		if name == summaries {
			table = "conversation_summaries"
		}
		w.exec(name, "DELETE FROM "+table)
	}
	clear(w.procs)
	w.log.Reset()
	w.now, w.back, w.logs = begins, 0, nil
	w.listErr, w.infoErr, w.statErr, w.onRead, w.onListed = nil, nil, nil, nil, nil
	w.restart()
}

// restart is a new daemon over the same world.
func (w *world) restart() { w.a = New(w.cfg) }

func (w *world) processes() ([]platform.Proc, error) {
	w.settle()
	if w.listErr != nil {
		return nil, w.listErr
	}
	var out []platform.Proc
	for _, p := range w.procs {
		listed := p.Proc
		listed.TTY = ""
		out = append(out, listed)
	}
	if do := w.onListed; do != nil {
		w.onListed = nil
		do()
	}
	return out, nil
}

// settle puts what was done before it in order with what comes after.
func (w *world) settle() {
	w.changed.Lock()
	defer w.changed.Unlock()
}

func (w *world) of(pid int) (*proc, error) {
	p, ok := w.procs[pid]
	if !ok {
		return nil, platform.ErrNoProcess
	}
	return p, nil
}

func (w *world) info(pid int) (platform.Proc, error) {
	if w.infoErr != nil {
		return platform.Proc{}, w.infoErr
	}
	p, err := w.of(pid)
	if err != nil {
		return platform.Proc{}, err
	}
	return p.Proc, nil
}

func (w *world) args(pid int) ([]string, error) {
	p, err := w.of(pid)
	if err != nil {
		return nil, err
	}
	return p.argv, p.argsErr
}

func (w *world) locate(pid int) (locate.Place, error) {
	p, err := w.of(pid)
	if err != nil {
		return locate.Place{}, err
	}
	if p.placeErr != nil {
		return locate.Place{}, p.placeErr
	}
	return locate.Place{TTY: p.TTY, App: model.TerminalGhostty}, nil
}

func (w *world) dirOf(pid int) (string, error) {
	p, err := w.of(pid)
	if err != nil {
		return "", err
	}
	return p.dir, nil
}

func (w *world) exeOf(pid int) (string, error) {
	p, err := w.of(pid)
	if err != nil {
		return "", err
	}
	if p.hang != nil {
		<-p.hang
	}
	return p.exe, p.exeErr
}

func (w *world) openFiles(pid int) ([]platform.OpenFile, error) {
	p, err := w.of(pid)
	if err != nil {
		return nil, err
	}
	p.asked.Add(1)
	open, err := slices.Clone(p.open), p.openErr
	if p.hang != nil {
		<-p.hang
	}
	return open, err
}

func (w *world) stat(path string) (fs.FileInfo, error) {
	if w.statHang != nil {
		<-w.statHang
	}
	if w.statErr != nil {
		return nil, w.statErr
	}
	if w.onStat != nil {
		if err := w.onStat(path); err != nil {
			return nil, err
		}
	}
	if path == "/opt/agy" && w.installed != "" {
		path = w.installed
	}
	return os.Stat(path)
}

// path is where agy keeps name in its home.
func (w *world) path(name ...string) string {
	return filepath.Join(append([]string{w.home, stateDir}, name...)...)
}

// logLine is a line agy writes in its log at t: from is where in agy.
func logLine(t time.Time, from, text string) string {
	return "I" + t.Format("0102 15:04:05.000000") + "     282 " + from + "] " + text + "\n"
}

// logText is what an agy of version writes in its log as it starts at t.
func logText(t time.Time, version string) string {
	return logLine(t, "main.go:10", "Starting language server process with pid 7") + logLine(t, "main.go:11", "Language server version: "+version)
}

// noLogs has agy's log folder not be readable until the returned func is called.
func (w *world) noLogs() (back func()) {
	dir := w.path(logDir)
	if err := os.Chmod(dir, 0); err != nil {
		w.t.Fatal(err)
	}
	return func() {
		if err := os.Chmod(dir, 0o700); err != nil {
			w.t.Fatal(err)
		}
	}
}

// logs has p write text in its log now, by its own clock, from a file of agy's.
func (p *proc) logs(from, text string) *proc {
	line := logLine(p.w.now.Local(), from, text)
	switch p.wrote, p.news = p.w.now, p.w.real(); {
	case p.log != "":
		p.w.write(p.log, line)
	case p.to != "":
		p.unwritten += line
	}
	return p
}

// saysNothing has p's log not tell attn where it is: it is elsewhere, or that of a
// version that says it in other words.
func (p *proc) saysNothing(elsewhere bool) {
	p.reworded = true
	if !elsewhere {
		p.w.newLog(p.log, "1.7.0")
		return
	}
	p.hasNoLog()
}

func (p *proc) hasNoLog() {
	p.w.t.Helper()
	if err := os.Remove(p.log); err != nil {
		p.w.t.Fatal(err)
	}
	p.closes("/" + logDir + "/")
	p.log = ""
}

// logsLate has p, which has only just begun, keep what it logs until logComes.
func (p *proc) logsLate() {
	p.to, p.unwritten = p.log, logText(p.w.now.Local(), "1.6.4")
	p.hasNoLog()
}

func (p *proc) logComes() {
	p.log, p.to, p.news = p.to, "", p.w.real()
	p.w.write(p.log, p.unwritten)
	p.open = append(p.open, platform.OpenFile{Path: p.log, Write: true})
}

// ends has p say in its log that it ends in order.
func (p *proc) ends() *proc { return p.says("server.go:6959", "Language server shutting down") }

func (p *proc) says(from, text string) *proc {
	if p.reworded {
		text = "in other words"
	}
	return p.logs(from, text)
}

// newLog writes the log at path anew, as an agy of version starts.
func (w *world) newLog(path, version string) {
	w.t.Helper()
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		w.t.Fatal(err)
	}
	w.write(path, logText(w.now.Local(), version))
}

// agy starts an agy with args in a terminal, at the shell in /work.
func (w *world) agy(pid int, args ...string) *proc {
	w.t.Helper()
	p := &proc{
		PID: pid, PPID: 1, UID: testUID, Comm: "agy", TTY: fmt.Sprintf("/dev/ttys%03d", pid), Start: w.now,
		w: w, argv: append([]string{"agy"}, args...), exe: "/opt/agy", dir: "/work",
		log: w.path(logDir, fmt.Sprintf("cli-20261224_%06d.log", len(w.logs))),
	}
	w.logs = append(w.logs, p.log)
	w.newLog(p.log, "1.6.4")
	p.open = []platform.OpenFile{{Path: "/dev/null"}, {Path: p.log, Write: true}}
	w.procs[pid] = p
	return p
}

// write adds text to the file at path, now.
func (w *world) write(path, text string) {
	w.t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := f.WriteString(text); err != nil {
		w.t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		w.t.Fatal(err)
	}
	if err := os.Chtimes(path, w.now, w.now); err != nil {
		w.t.Fatal(err)
	}
}

// shows has p say in its log that it shows conversation id.
func (p *proc) shows(id string) *proc {
	if p.other.names {
		return p.logs("x.go:1", "in other words")
	}
	return p.says("conversation_manager.go:2297", "Streaming conversation "+id)
}

// redraws has p say in its log that it drew conversation id anew, "" for none, as agy does
// where it opens one that was there before, and at its start screen.
func (p *proc) redraws(id string) *proc {
	if p.other.idles && id == "" || p.other.redraws && id != "" {
		return p.logs("x.go:1", "in other words")
	}
	return p.says("manager.go:1634", "Full redraw completed (RerenderAll) for conversation "+id+" (epoch 0, items 1) in 0s")
}

// rewords has p be of a version whose log says some of it in other words.
func (p *proc) rewords(names, redraws, idles bool) {
	p.other.names, p.other.redraws, p.other.idles = names, redraws, idles
	p.w.newLog(p.log, fmt.Sprintf("1.8.%d", len(p.w.logs)))
}

// holds has p hold the locks of ids open, their databases, and its log.
func (p *proc) holds(ids ...string) *proc {
	p.reopens(ids...)
	for _, id := range ids {
		p.shows(id)
	}
	return p
}

// reopens is holds with no word of it in p's log: a look didn't see them.
func (p *proc) reopens(ids ...string) {
	p.open = slices.DeleteFunc(slices.Clone(p.open), func(f platform.OpenFile) bool { return f.Path != "/dev/null" && f.Path != p.log })
	for _, id := range ids {
		lock := p.w.path(locksDir, id+lockEnd)
		p.w.write(lock, "")
		p.open = append(p.open, platform.OpenFile{Path: lock, Write: true})
		p.opens(id)
	}
}

// opens has p open the databases of ids, without their locks.
func (p *proc) opens(ids ...string) *proc {
	for _, id := range ids {
		p.open = append(p.open, platform.OpenFile{Path: p.w.path(stepsDir, id+stepsEnd), Write: true})
	}
	return p
}

// closes has p close whatever it has open with name in its path.
func (p *proc) closes(name string) *proc {
	p.open = slices.DeleteFunc(slices.Clone(p.open), func(f platform.OpenFile) bool { return strings.Contains(f.Path, name) })
	return p
}

func (w *world) end(pid int) { delete(w.procs, pid) }

func (w *world) pass(d time.Duration) { w.now = w.now.Add(d) }

// setBack sets the clock back by d, and real is what it would say if it had never been.
func (w *world) setBack(d time.Duration) { w.now, w.back = w.now.Add(-d), w.back+d }
func (w *world) real() time.Time         { return w.now.Add(w.back) }

// made is a database as agy makes it of each schema, before anything is in it: every
// world has a copy, as making one writes far more than it holds.
var made sync.Map

// makeDB makes the database called name in agy's folder from schema, and
// keeps it open as agy does, so that its WAL stays, and with agy's own wait for
// a lock. Its pages are small, as a change writes each that it touches whole.
func (w *world) makeDB(name, schema string) *sql.DB {
	w.t.Helper()
	blank, ok := made.Load(schema)
	if !ok {
		b, err := os.ReadFile(filepath.Join("testdata", schema))
		if err != nil {
			w.t.Fatal(err)
		}
		path := filepath.Join(w.t.TempDir(), schema)
		db := w.openDB(path)
		if _, err := db.Exec("BEGIN; " + string(b) + "; COMMIT"); err != nil {
			w.t.Fatal(err)
		}
		if err := db.Close(); err != nil { // which writes it all to the one file
			w.t.Fatal(err)
		}
		if blank, err = os.ReadFile(path); err != nil {
			w.t.Fatal(err)
		}
		made.Store(schema, blank)
	}
	if err := os.WriteFile(w.path(name), blank.([]byte), 0o600); err != nil {
		w.t.Fatal(err)
	}
	w.dates(w.path(name))
	db := w.openDB(w.path(name))
	w.t.Cleanup(func() { _ = db.Close() })
	w.dbs[name] = db
	w.exec(name, "PRAGMA user_version") // SQLite makes the WAL as it first reads
	return db
}

func (w *world) openDB(path string) *sql.DB {
	w.t.Helper()
	db, err := sql.Open("sqlite", path+"?_pragma=page_size(512)&_pragma=journal_mode(wal)&_pragma=synchronous(off)&_pragma=busy_timeout(5000)")
	if err != nil {
		w.t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	return db
}

func (w *world) exec(name, query string, args ...any) {
	w.t.Helper()
	w.writing(name, func() {
		if _, err := w.dbs[name].Exec(query, args...); err != nil {
			w.t.Fatal(err)
		}
	})
}

func stepsName(id string) string { return filepath.Join(stepsDir, id+stepsEnd) }

// steps writes ss, and nothing else, as conversation id's steps, all at once.
func (w *world) steps(id string, ss ...written) {
	w.t.Helper()
	name := stepsName(id)
	if w.dbs[name] == nil {
		w.makeDB(name, "conversation-1.6.4.sql")
	}
	query, args := "BEGIN; DELETE FROM steps; ", make([]any, 0, 4*len(ss))
	if len(ss) > 0 {
		query += "INSERT INTO steps (idx, step_type, status, step_payload) VALUES (?, ?, ?, ?)" + strings.Repeat(", (?, ?, ?, ?)", len(ss)-1) + "; "
	}
	for _, s := range ss {
		args = append(args, s.idx, s.kind, s.status, s.payload())
	}
	w.exec(name, query+"COMMIT", args...)
}

// row is what a test says of a conversation's row in the summaries.
type row struct {
	parent, title, status, folders string
	busy                           bool
}

func (w *world) summary(id string, r row) {
	w.t.Helper()
	w.exec(summaries, `INSERT OR REPLACE INTO conversation_summaries
		(conversation_id, parent_conversation_id, title, status, not_fully_idle, workspace_uris, last_modified_time, last_user_input_time, preview)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'PLANTED-preview')`,
		id, r.parent, r.title, cmp.Or(r.status, summaryIdle), r.busy, cmp.Or(r.folders, "[]"), w.now.Format("2006-01-02 15:04:05.999999-07:00"), "0001-01-01 00:00:00+00:00")
}

// look is one observation that must work, a moment after what came before.
func (w *world) look() harness.Observation {
	w.t.Helper()
	w.pass(time.Millisecond)
	obs, err := w.a.Observe(w.t.Context())
	// What hangs has read all it will of the world, which a test may now change.
	synctest.Wait()
	if err != nil {
		w.t.Fatal(err)
	}
	return obs
}

// says is what the one run of the next look says.
func (w *world) says() string {
	w.t.Helper()
	runs := w.look().Runs
	if len(runs) != 1 {
		w.t.Fatalf("%d runs, want 1", len(runs))
	}
	return said(runs[0])
}

// saying is what each run of the next look says, by pid.
func (w *world) saying() map[int]string {
	w.t.Helper()
	out := map[int]string{}
	for _, r := range w.look().Runs {
		out[r.PID] = said(r)
	}
	return out
}

func said(r node.Run) string {
	words := []string{string(r.Activity)}
	if r.Because != "" {
		words = append(words, string(r.Because))
	}
	return strings.Join(append(words, r.Detail), " | ")
}

// What a run says in most tests.
const (
	saysBusy     = "running | busy"
	saysDone     = "needs_you | turn_done | turn done"
	saysApproval = "needs_you | approval | approve run_command"
	saysQuestion = "needs_you | question | question"
	saysFailed   = "needs_you | error | error"
	saysShared   = "unknown | " + unknownShared
)

// written is a step as a test writes it: its columns, and a payload whose
// history is hist, the last entry at at.
type written struct {
	idx, kind, status int
	tool              string
	hist              []int
	at                time.Time
	final             bool
	raw               []byte
	// waited is when it began to wait for you before that, zero for never.
	waited time.Time
}

// at is a step that got its status at t: hist, or one entry of that status.
func at(t time.Time, idx, kind, status int, hist ...int) written {
	if len(hist) == 0 {
		hist = []int{status}
	}
	return written{idx: idx, kind: kind, status: status, hist: hist, at: t}
}

// calls is a tool's step, called by name.
func (s written) calls(tool string) written {
	s.tool = tool
	return s
}

func (s written) payload() []byte {
	if s.raw != nil {
		return s.raw
	}
	meta := stampField(metaMade, s.at)
	if s.tool != "" {
		meta = append(meta, message(metaCall, message(1, []byte("call_1")), message(callTool, []byte(s.tool)), message(3, []byte(`{"CommandLine":"PLANTED-arguments"}`)))...)
	}
	var hist []byte
	if !s.waited.IsZero() {
		hist = message(historyItem, number(itemStatus, statusWaiting), stampField(itemAt, s.waited))
	}
	for _, st := range s.hist {
		hist = append(hist, message(historyItem, number(itemStatus, st), stampField(itemAt, s.at))...)
	}
	if len(hist) > 0 {
		meta = append(meta, message(metaHistory, hist)...)
	}
	b := slices.Concat(number(fieldKind, s.kind), number(4, s.status), message(fieldMetadata, meta))
	if s.kind == stepError {
		final := 0
		if s.final {
			final = 1
		}
		b = append(b, message(fieldError, message(1, []byte("PLANTED-error")), number(errorFinal, final))...)
	}
	return b
}

func number(field, v int) []byte {
	return binary.AppendUvarint(binary.AppendUvarint(nil, uint64(field)<<3), uint64(v))
}

func message(field int, parts ...[]byte) []byte {
	body := slices.Concat(parts...)
	b := binary.AppendUvarint(nil, uint64(field)<<3|2)
	return append(binary.AppendUvarint(b, uint64(len(body))), body...)
}

func stampField(field int, t time.Time) []byte {
	return message(field, number(stampSeconds, int(t.Unix())), number(stampNanos, t.Nanosecond()))
}

func describe(r node.Run) string { return fmt.Sprintf("%+v", r) }

// closeDB closes conversation id's database as agy does, which takes its WAL
// away.
func (w *world) closeDB(id string) {
	w.t.Helper()
	name := stepsName(id)
	w.writing(name, func() {
		if err := w.dbs[name].Close(); err != nil {
			w.t.Fatal(err)
		}
	})
	delete(w.dbs, name)
	if !closed(w.path(name)) {
		w.t.Fatal("a closed database kept its WAL")
	}
}

// dropDB deletes a database: a conversation's, or the summaries.
func (w *world) dropDB(name string) {
	w.t.Helper()
	if name != summaries {
		name = stepsName(name)
	}
	if err := w.dbs[name].Close(); err != nil {
		w.t.Fatal(err)
	}
	delete(w.dbs, name)
	if err := os.Remove(w.path(name)); err != nil {
		w.t.Fatal(err)
	}
}

// lockDB has agy hold a database so that no other may read it: in exclusive
// locking mode a connection keeps its lock once it has written.
func (w *world) lockDB(name string) {
	w.t.Helper()
	table := "conversation_summaries"
	if name != summaries {
		name, table = stepsName(name), "steps"
	}
	w.exec(name, "PRAGMA locking_mode = exclusive")
	w.exec(name, "UPDATE "+table+" SET status = status")
}
