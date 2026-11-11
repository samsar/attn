package claude

import (
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
)

// The parked fixtures (testdata/parked): pid 3105's session, parked on job
// 5f3e9a1c, which pid 2101 runs and whose state (testdata/jobs) waits for
// a prompt; an ordinary job, 6a7b8c9d, named by a record left by an
// earlier process of pid 3103; a spare; a session parked on a job Claude
// doesn't list; and one whose process is gone. Every pid is placed on a
// tty named for it, so the pane's (ttys105) is never the job's (ttys101).
const (
	parkedJob   = "bg:5f3e9a1c"
	ordinaryJob = "bg:6a7b8c9d"
	panePID     = 3105
	jobPID      = 2101
	paneSession = "00000000-0000-4000-8000-000000003105"
)

// parkedHarness returns a rig over the parked fixtures, with a key file
// beside the pane's record that nothing may open.
func parkedHarness(t *testing.T, cfg func(*Config)) *rig {
	t.Helper()
	h := newHarness(t, cfg)
	dir := h.sessionsDir()
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "parked", "sessions"))); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "3105.0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef.key")
	if err := os.WriteFile(key, []byte(`{"pid":3105,"kind":"interactive","parkedJobId":"6a7b8c9d"}`), 0o000); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join("testdata", "parked", "agents.json"))
	if err != nil {
		t.Fatal(err)
	}
	h.output = b
	h.writeJobState(jobStateFixture(t))
	return h
}

func (h *rig) sessionsDir() string { return filepath.Join(h.configDir, "sessions") }

func (h *rig) paneRecord() string {
	return filepath.Join(h.sessionsDir(), "3105.json")
}

// rewrite replaces the record at path with b, dated later, as Claude's
// in-place rewrite leaves it.
func (h *rig) rewrite(path string, b []byte) {
	h.t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		h.t.Fatal(err)
	}
	h.touch(path, info.ModTime().Add(time.Second))
}

func (h *rig) touch(path string, at time.Time) {
	h.t.Helper()
	if err := os.Chtimes(path, at, at); err != nil {
		h.t.Fatal(err)
	}
}

// debugLog makes the rig's adapter log at debug level into logs.
func debugLog(logs *strings.Builder) func(*Config) {
	return func(c *Config) {
		c.Log = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
}

func thePane() node.Pane {
	start, _ := fakeStart(panePID)
	return node.Pane{Key: pidKey(panePID), PID: panePID, StartedAt: start, SessionID: paneSession}
}

// A parked job carries the parking session as its pane, placed where the
// pane is; an ordinary job is on its own pty in no terminal app, whatever
// its ancestry; the spare and other records change nothing.
func TestObserveParkedJob(t *testing.T) {
	var logs strings.Builder
	h := parkedHarness(t, debugLog(&logs))
	obs := h.observe()
	job := findRun(t, obs, parkedJob)
	if job.Pane != thePane() {
		t.Errorf("the parked job's pane = %+v, want %+v", job.Pane, thePane())
	}
	if job.PID != jobPID || job.TTY != fakePlace(panePID).TTY || job.Terminal != model.TerminalITerm2 {
		t.Errorf("the parked job is pid %d at %s in %q; want pid %d shown at its pane's tty, in iTerm2", job.PID, job.TTY, job.Terminal, jobPID)
	}
	if job.Activity != model.ActivityNeedsYou || job.Because != model.BecauseTurnDone || job.Detail != "turn done" || job.Conversation.SessionID != "5f3e9a1c-0000-4000-8000-000000002101" {
		t.Errorf("the parked job is %s/%s (%s) in %s; want its own state, waiting for a prompt, and conversation", job.Activity, job.Because, job.Detail, job.Conversation.SessionID)
	}
	if other := findRun(t, obs, ordinaryJob); other.Pane != (node.Pane{}) || other.TTY != fakePlace(2102).TTY || other.Terminal != "" {
		t.Errorf("an ordinary job got pane %+v at %s in %q; want its own pty, in no terminal app", other.Pane, other.TTY, other.Terminal)
	}
	if len(obs.Runs) != 3 {
		t.Errorf("%d runs, want the 3 Claude lists", len(obs.Runs))
	}
	if slices.Contains(h.located, jobPID) || !slices.Contains(h.located, panePID) {
		t.Errorf("located %v; want the pane, not the job's own pty", h.located)
	}
	if out := logs.String(); strings.Contains(out, "unreadable") {
		t.Errorf("a file was unreadable, the key file opened:\n%s", out)
	}
}

// The pane goes when its process does: the record is deleted on exit, and
// a later process with its pid isn't it. A session Claude lists again was
// unparked, and one whose record no longer names the job left it. Each
// way, the job shows on its own pty, in no terminal app.
func TestObserveParkedJobLosesItsPane(t *testing.T) {
	tests := []struct {
		name   string
		change func(h *rig)
	}{
		{"its process ended", func(h *rig) {
			if err := os.Remove(h.paneRecord()); err != nil {
				h.t.Fatal(err)
			}
		}},
		{"its pid was reused", func(h *rig) { h.starts[panePID] = time.Unix(1_790_100_000, 0) }},
		{"its process is gone, its record left", func(h *rig) {
			h.procErrs[panePID] = platform.ErrNoProcess
		}},
		{"it was unparked", func(h *rig) {
			h.output = []byte(strings.Replace(string(h.output), `[`, `[{"pid": 3105, "cwd": "/Users/test/projects/alpha",
				"kind": "interactive", "sessionId": "`+paneSession+`", "status": "idle"},`, 1))
		}},
		{"its record no longer names the job", func(h *rig) {
			b, err := os.ReadFile(h.paneRecord())
			if err != nil {
				h.t.Fatal(err)
			}
			h.rewrite(h.paneRecord(), []byte(strings.Replace(string(b), `,"parkedJobId":"5f3e9a1c"`, "", 1)))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := parkedHarness(t, nil)
			if job := findRun(t, h.observe(), parkedJob); job.Pane.Key == "" {
				t.Fatal("no pane to lose")
			}
			tt.change(h)
			job := findRun(t, h.observe(), parkedJob)
			if job.Pane != (node.Pane{}) {
				t.Errorf("pane %+v", job.Pane)
			}
			if !slices.Contains(h.located, jobPID) || job.TTY != fakePlace(jobPID).TTY || job.Terminal != "" {
				t.Errorf("the job is at %s in %q, located %v; want its own tty, in no terminal app", job.TTY, job.Terminal, h.located)
			}
		})
	}
}

// Claude empties a record before rewriting it, so a poll can read the
// pane's record empty or half-written, fail to read it, or find the kernel
// can't say whether its process lives: the pane from the last whole read
// stands while the record is still that process's, and carries on once
// read whole again.
func TestObserveParkedJobKeepsItsPane(t *testing.T) {
	whole, err := os.ReadFile(filepath.Join("testdata", "parked", "sessions", "3105.json"))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		change  func(h *rig)
		restore func(h *rig)
	}{
		{"its record empty", func(h *rig) { h.rewrite(h.paneRecord(), nil) }, nil},
		{"its record half-written", func(h *rig) { h.rewrite(h.paneRecord(), whole[:len(whole)/2]) }, nil},
		{"its record unreadable", func(h *rig) {
			if err := os.Chmod(h.paneRecord(), 0o000); err != nil {
				h.t.Fatal(err)
			}
			h.touch(h.paneRecord(), time.Now().Add(time.Hour))
		}, func(h *rig) {
			if err := os.Chmod(h.paneRecord(), 0o600); err != nil {
				h.t.Fatal(err)
			}
		}},
		{"the kernel can't say", func(h *rig) { h.procErrs[panePID] = syscall.EAGAIN }, func(h *rig) {
			delete(h.procErrs, panePID)
		}},
		{"the registry can't be listed", func(h *rig) {
			if err := os.Chmod(h.sessionsDir(), 0o000); err != nil {
				h.t.Fatal(err)
			}
		}, func(h *rig) {
			if err := os.Chmod(h.sessionsDir(), 0o700); err != nil {
				h.t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := parkedHarness(t, nil)
			t.Cleanup(func() {
				if err := os.Chmod(h.sessionsDir(), 0o700); err != nil {
					t.Error(err)
				}
			})
			h.observe()
			tt.change(h)
			for range 2 {
				job := findRun(t, h.observe(), parkedJob)
				if job.Pane != thePane() || job.TTY != fakePlace(panePID).TTY || job.Terminal != model.TerminalITerm2 {
					t.Errorf("the job's pane %+v, at %s in %q; want the pane standing", job.Pane, job.TTY, job.Terminal)
				}
			}
			if slices.Contains(h.located, jobPID) {
				t.Errorf("located %v; the job was placed on its own pty", h.located)
			}
			if tt.restore != nil {
				tt.restore(h)
			}
			h.rewrite(h.paneRecord(), whole)
			if job := findRun(t, h.observe(), parkedJob); job.Pane != thePane() {
				t.Errorf("read whole again, the job's pane is %+v", job.Pane)
			}
		})
	}
}

// An unreadable record stands only for the process that wrote it: one left
// half-written by a later process with the pane's pid, or one the kernel
// can't vouch for before any whole read, makes no pane.
func TestObserveParkedJobKeepsOnlyItsOwnPane(t *testing.T) {
	t.Run("its pid reused", func(t *testing.T) {
		h := parkedHarness(t, nil)
		h.observe()
		h.starts[panePID] = time.Unix(1_790_100_000, 0)
		h.rewrite(h.paneRecord(), []byte(`{"pid":3105,"kind":"interac`))
		if job := findRun(t, h.observe(), parkedJob); job.Pane != (node.Pane{}) || job.TTY != fakePlace(jobPID).TTY {
			t.Errorf("the job's pane %+v at %s; want none", job.Pane, job.TTY)
		}
	})
	t.Run("the kernel can't say at first", func(t *testing.T) {
		h := parkedHarness(t, nil)
		h.procErrs[panePID] = syscall.EAGAIN
		if job := findRun(t, h.observe(), parkedJob); job.Pane != (node.Pane{}) {
			t.Errorf("the job's pane %+v; want none until the kernel says", job.Pane)
		}
		delete(h.procErrs, panePID)
		if job := findRun(t, h.observe(), parkedJob); job.Pane != thePane() {
			t.Errorf("the job's pane %+v once the kernel says", job.Pane)
		}
	})
}

// A record is reread only when its file changes: made unreadable without a
// change, it isn't opened at the next poll; dated later it is, and the
// pane stands though it can't be read.
func TestObserveRereadsOnlyChangedRecords(t *testing.T) {
	var logs strings.Builder
	h := parkedHarness(t, debugLog(&logs))
	h.observe()
	info, err := os.Stat(h.paneRecord())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(h.paneRecord(), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(h.paneRecord(), 0o600); err != nil {
			t.Error(err)
		}
	})
	const unreadable = `"msg":"session registry unreadable","pid":3105,"errno":"EACCES"`
	if job := findRun(t, h.observe(), parkedJob); job.Pane != thePane() || strings.Contains(logs.String(), unreadable) {
		t.Errorf("unchanged, the record was read again (pane %+v):\n%s", job.Pane, logs.String())
	}
	h.touch(h.paneRecord(), info.ModTime().Add(time.Second))
	if job := findRun(t, h.observe(), parkedJob); job.Pane != thePane() || !strings.Contains(logs.String(), unreadable) {
		t.Errorf("changed, the record wasn't read again, or its pane dropped (pane %+v):\n%s", job.Pane, logs.String())
	}
}

// Two sessions parked on one job would be Claude's mistake: the lower pid
// is the pane at every poll, so it doesn't flip; once its process ends,
// the other is.
func TestObserveTwoSessionsParkedOnOneJob(t *testing.T) {
	h := parkedHarness(t, nil)
	b, err := os.ReadFile(h.paneRecord())
	if err != nil {
		t.Fatal(err)
	}
	other := strings.ReplaceAll(string(b), "3105", "3107")
	if err := os.WriteFile(filepath.Join(h.sessionsDir(), "3107.json"), []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		if job := findRun(t, h.observe(), parkedJob); job.Pane != thePane() {
			t.Fatalf("the job's pane is %+v, want the lower pid's", job.Pane)
		}
	}
	if err := os.Remove(h.paneRecord()); err != nil {
		t.Fatal(err)
	}
	if job := findRun(t, h.observe(), parkedJob); job.Pane.PID != 3107 || job.TTY != fakePlace(3107).TTY {
		t.Errorf("with the lower pid's gone, the job's pane is %+v at %s", job.Pane, job.TTY)
	}
}

// The registry is read for parked sessions only while Claude lists a job.
func TestObserveReadsTheRegistryForJobsOnly(t *testing.T) {
	var logs strings.Builder
	h := newHarness(t, debugLog(&logs))
	dir := h.sessionsDir()
	if err := os.Mkdir(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Error(err)
		}
	})
	h.output = []byte(`[{"pid": 1201, "cwd": "/Users/test/projects/beta", "kind": "interactive", "sessionId": "s-b", "status": "idle"}]`)
	h.observe()
	if strings.Contains(logs.String(), `"msg":"session registry unreadable","errno"`) {
		t.Errorf("the registry was listed without a job:\n%s", logs.String())
	}
	h.output = []byte(`[{"pid": 2102, "id": "6a7b8c9d", "cwd": "/Users/test/projects/gamma", "kind": "background", "sessionId": "s-g", "state": "working"}]`)
	if job := findRun(t, h.observe(), ordinaryJob); job.Pane != (node.Pane{}) {
		t.Errorf("pane %+v", job.Pane)
	}
	if !strings.Contains(logs.String(), `"msg":"session registry unreadable","errno":"EACCES"`) {
		t.Errorf("the registry wasn't listed for a job, or its error not logged by errno:\n%s", logs.String())
	}
}

func TestRecordPID(t *testing.T) {
	for name, want := range map[string]int{
		"3105.json": 3105, "1.json": 1,
		"3105.0123abcd.key": 0, "3105.json.tmp": 0, "03105.json": 0, "+3105.json": 0,
		"-1.json": 0, "0.json": 0, ".json": 0, "notes.json": 0, "99999999999999999999.json": 0,
	} {
		got, ok := recordPID(name)
		if ok != (want != 0) || got != want {
			t.Errorf("recordPID(%q) = %d, %v; want %d", name, got, ok, want)
		}
	}
}

// A spare (an idle `claude bg-spare` worker) writes a background session's
// record but is never shown. A record left by an earlier process with the
// pid says nothing of the current worker, and a worker that took a session
// is that session.
func TestObserveNeverShowsASpare(t *testing.T) {
	const spareJob = "bg:7c8d9e0f"
	listed := `[{"pid": 2103, "id": "7c8d9e0f", "cwd": "/Users/test/projects/alpha", "kind": "background", "sessionId": "00000000-0000-4000-8000-000000002103", "status": "idle", "state": "working"}]`
	tests := []struct {
		name    string
		change  func(h *rig)
		shown   bool
		ignored int
	}{
		{"its record says spare", nil, false, 1},
		{"a record an earlier process of its pid left", func(h *rig) { h.starts[2103] = time.Unix(1_790_100_000, 0) }, true, 0},
		{"it took a session", func(h *rig) {
			path := filepath.Join(h.sessionsDir(), "2103.json")
			b, err := os.ReadFile(path)
			if err != nil {
				h.t.Fatal(err)
			}
			h.rewrite(path, []byte(strings.NewReplacer(`"spare":true,`, "", `"status":"idle"`, `"status":"busy"`).Replace(string(b))))
			h.output = []byte(strings.Replace(listed, `"status": "idle"`, `"status": "busy"`, 1))
		}, true, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := parkedHarness(t, nil)
			h.output = []byte(listed)
			if tt.change != nil {
				tt.change(h)
			}
			obs := h.observe()
			shown := slices.ContainsFunc(obs.Runs, func(r node.Run) bool { return r.Key == spareJob })
			if shown != tt.shown || obs.Ignored != tt.ignored {
				t.Errorf("shown %v, ignored %d; want %v, %d (runs %v)", shown, obs.Ignored, tt.shown, tt.ignored, mappedRuns(obs.Runs))
			}
		})
	}

	// A skipped spare stays skipped poll after poll, its record read empty
	// mid-rewrite or unreadable, until its worker takes a session, which the
	// next poll shows.
	h := parkedHarness(t, nil)
	h.output = []byte(listed)
	path := filepath.Join(h.sessionsDir(), "2103.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, between := range []func(){
		func() {},
		func() { h.rewrite(path, nil) },
		func() { h.rewrite(path, b[:len(b)/2]) },
		func() {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		},
		func() { h.writeAnew(path, b) },
	} {
		between()
		if obs := h.observe(); len(obs.Runs) != 0 || obs.Ignored != 1 {
			t.Fatalf("runs %v, ignored %d; want the spare passed over", mappedRuns(obs.Runs), obs.Ignored)
		}
	}
	h.rewrite(path, []byte(strings.NewReplacer(`"spare":true,`, "", `"status":"idle"`, `"status":"busy"`).Replace(string(b))))
	h.output = []byte(strings.Replace(listed, `"status": "idle"`, `"status": "busy"`, 1))
	if job := findRun(t, h.observe(), spareJob); job.Activity != model.ActivityRunning {
		t.Errorf("the worker that took a session is %s, want running", job.Activity)
	}
}

// writeAnew writes b at path, where the record may be gone.
func (h *rig) writeAnew(path string, b []byte) {
	h.t.Helper()
	if err := os.WriteFile(path, b, 0o600); err != nil {
		h.t.Fatal(err)
	}
}

// A background session is on its own pty, which no terminal tab shows:
// with no pane it is in no terminal app, though its ancestry leads to one
// (the tests place every pid in iTerm2), and on its own tty; with a pane,
// it is where the pane is.
func TestObservePlacesBackgroundSessions(t *testing.T) {
	h := parkedHarness(t, nil)
	obs := h.observe()
	for _, tt := range []struct {
		key      string
		tty      string
		terminal model.Terminal
	}{
		{parkedJob, fakePlace(panePID).TTY, model.TerminalITerm2},
		{ordinaryJob, fakePlace(2102).TTY, ""},
		{pidKey(1201), fakePlace(1201).TTY, model.TerminalITerm2},
	} {
		if r := findRun(t, obs, tt.key); r.TTY != tt.tty || r.Terminal != tt.terminal {
			t.Errorf("%s at %s in %q, want %s in %q", tt.key, r.TTY, r.Terminal, tt.tty, tt.terminal)
		}
	}
}

// A parked job has no transcript of its own until its first turn, so the
// agent's view reads the parking session's meanwhile; once that session is
// no longer parked on it, there is none to read.
func TestReadParkedJobsConversation(t *testing.T) {
	h := parkedHarness(t, nil)
	h.observe()
	alpha := "/Users/test/projects/alpha"
	writeFile(t, filepath.Join(h.configDir, "projects", encodeProjectDir(alpha), paneSession+".jsonl"), conversation(t)...)
	q := node.TranscriptQuery{SessionID: "5f3e9a1c-0000-4000-8000-000000002101", Cwd: alpha}
	tr, err := h.adapter.Read(t.Context(), q)
	if err != nil || tr.Missing || !reflect.DeepEqual(briefs(tr.Records), conversationRecords) {
		t.Errorf("the parked job's transcript: %v, missing %v, records\n%s", err, tr.Missing, strings.Join(briefs(tr.Records), "\n"))
	}
	if fa, err := h.adapter.Facts(t.Context(), node.FactsQuery{SessionID: q.SessionID, Cwd: alpha}); err != nil || fa.Missing || fa.Words == nil {
		t.Errorf("the parked job's facts: %v, missing %v, words %+v", err, fa.Missing, fa.Words)
	}
	if err := os.Remove(h.paneRecord()); err != nil {
		t.Fatal(err)
	}
	h.observe()
	if tr, err := h.adapter.Read(t.Context(), q); err != nil || !tr.Missing {
		t.Errorf("its pane gone, the job's transcript: %v, missing %v; want none", err, tr.Missing)
	}
}
