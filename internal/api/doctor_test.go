package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
)

// fakeDoctor stands in for attn doctor run as the daemon's child: it
// answers out or fails with err, after release where that is set, or
// panics, and records each command it was given.
type fakeDoctor struct {
	mu      sync.Mutex
	out     string
	err     error
	panics  bool
	release chan struct{}
	ran     []procutil.Cmd
	// deadline is how long the run had, as its context said.
	deadline time.Duration
}

func (d *fakeDoctor) run(ctx context.Context, c procutil.Cmd) ([]byte, error) {
	d.mu.Lock()
	d.ran = append(d.ran, c)
	if at, ok := ctx.Deadline(); ok {
		d.deadline = time.Until(at)
	}
	out, err, release, panics := d.out, d.err, d.release, d.panics
	d.mu.Unlock()
	if panics {
		panic("a bug")
	}
	if release != nil {
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return []byte(out), err
}

func (d *fakeDoctor) runs() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.ran)
}

// clock is a test's clock, which it moves.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) pass(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// doctorFixture is the API with fake as attn doctor, its clock at testNow
// and its log at debug.
func doctorFixture(t *testing.T, fake *fakeDoctor) (*fixture, *clock, *bytes.Buffer) {
	t.Helper()
	clk := &clock{now: testNow}
	var log bytes.Buffer
	f := newFixture(t, func(o *Options) {
		o.Now = clk.Now
		o.Log = slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
		o.Doctor = Doctor{Path: "/opt/attn/bin/attn", Env: []string{"ATTN_HOME=/tmp/attn", "PATH=/usr/bin"}, Dir: "/tmp/attn", Run: fake.run}
	})
	return f, clk, &log
}

func (f *fixture) diagnosis(t *testing.T) model.Diagnosis {
	t.Helper()
	return decode[model.Diagnosis](t, f.do(t, http.MethodGet, "/v1/doctor", nil), "application/json")
}

const twoFindings = `{"findings":[{"verdict":"pass","topic":"hooks","text":"installed in /Users/test/.claude/settings.json (11 events)"},` +
	`{"verdict":"warn","topic":"config","text":"\u001b[31mchief: rotate:\u001b[0m does nothing: it can go"}]}` + "\n"

// The daemon runs its own attn as attn doctor --json, in its environment
// and home, within 12 s, and answers its findings, each cleaned, with when
// it ran; the request's log line names no finding, and the run's counts
// them.
func TestDoctor(t *testing.T) {
	fake := &fakeDoctor{out: twoFindings}
	f, _, log := doctorFixture(t, fake)
	d := f.diagnosis(t)
	if len(d.Findings) != 2 || d.Findings[0].Topic != "hooks" || d.Findings[1].Text != "[31mchief: rotate:[0m does nothing: it can go" || !d.RanAt.Equal(testNow) {
		t.Errorf("the diagnosis %+v", d)
	}
	c := fake.ran[0]
	if c.Path != "/opt/attn/bin/attn" || strings.Join(c.Args, " ") != "doctor --json" || c.Dir != "/tmp/attn" || strings.Join(c.Env, " ") != "ATTN_HOME=/tmp/attn PATH=/usr/bin" ||
		c.Timeout != doctorTimeout || c.MaxStdout != maxDoctorStdout || c.MaxStderr != maxDoctorStderr || fake.deadline > doctorTimeout {
		t.Errorf("the run %+v, its deadline %s", c, fake.deadline)
	}
	logs := log.String()
	if !strings.Contains(logs, `"route":"/v1/doctor"`) || !strings.Contains(logs, `"msg":"attn doctor ran"`) || !strings.Contains(logs, `"pass":1,"warn":1,"fail":0`) {
		t.Errorf("the log:\n%s", logs)
	}
	for _, never := range []string{"settings.json", "rotate:"} {
		if strings.Contains(logs, never) {
			t.Errorf("the log names a finding's %q:\n%s", never, logs)
		}
	}
}

// One run at a time: two requests while it runs both get its answer; a
// request within 10 s of its end takes it too, and one after runs again.
func TestDoctorRunsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := &fakeDoctor{out: twoFindings, release: make(chan struct{})}
		f, clk, _ := doctorFixture(t, fake)
		answers := make(chan model.Diagnosis, 2)
		for range 2 {
			go func() { answers <- f.diagnosis(t) }()
		}
		synctest.Wait()
		if n := fake.runs(); n != 1 {
			t.Fatalf("%d runs for two requests at once", n)
		}
		close(fake.release)
		for range 2 {
			if d := <-answers; len(d.Findings) != 2 {
				t.Errorf("an answer %+v", d)
			}
		}
		clk.pass(doctorFresh - time.Second)
		f.diagnosis(t)
		if n := fake.runs(); n != 1 {
			t.Errorf("%d runs within 10 s, want the first's answer", n)
		}
		clk.pass(2 * time.Second)
		if d := f.diagnosis(t); fake.runs() != 2 || !d.RanAt.Equal(testNow.Add(doctorFresh+time.Second)) {
			t.Errorf("%d runs after 10 s, ran at %s", fake.runs(), d.RanAt)
		}
	})
}

// A run that fails, runs out of time, answers what the daemon doesn't read
// or panics is one doctor finding, a warning saying which, never a server
// error nor the daemon's end; a topic a newer attn adds is kept.
func TestDoctorFails(t *testing.T) {
	finding := func(verdict, topic, text string) string {
		return fmt.Sprintf(`{"verdict":%q,"topic":%q,"text":%q}`, verdict, topic, text)
	}
	many := make([]string, maxDoctorFindings+1)
	for i := range many {
		many[i] = finding("pass", "hooks", "fine")
	}
	for _, tt := range []struct {
		name   string
		out    string
		err    error
		panics bool
		want   string
		kind   string
	}{
		{name: "past 12 s", err: fmt.Errorf("attn doctor: %w", procutil.ErrTimeout), want: "didn't answer within 12s, so the daemon stopped it", kind: "timeout"},
		{name: "an exit", err: &procutil.ExitError{Code: 2, Stderr: "unknown flag: --json"}, want: "exited with status 2 without answering", kind: "exit"},
		{name: "over 64 KiB", err: procutil.ErrOutputTooLarge, want: "answered more than 64 KiB", kind: "answer"},
		{name: "not JSON", out: "✓ hooks installed\n", want: "isn't one the daemon reads (not its JSON", kind: "answer"},
		{name: "JSON and more", out: `{"findings":[]} and more`, want: "more than its JSON", kind: "answer"},
		{name: "33 findings", out: `{"findings":[` + strings.Join(many, ",") + `]}`, want: "33 findings, past 32", kind: "answer"},
		{name: "a bad verdict", out: `{"findings":[` + finding("great", "hooks", "fine") + `]}`, want: `a verdict \"great\"`, kind: "answer"},
		{name: "a bad topic", out: `{"findings":[` + finding("pass", "Hooks!", "fine") + `]}`, want: `a topic \"Hooks!\"`, kind: "answer"},
		{name: "an empty text", out: `{"findings":[` + finding("pass", "hooks", " \t ") + `]}`, want: "nothing said of hooks", kind: "answer"},
		{name: "no findings", out: `{}`, want: "no findings", kind: "answer"},
		{name: "a field it doesn't know", out: `{"findings":[],"extra":1}`, want: "not its JSON", kind: "answer"},
		{name: "a panic", panics: true, want: "a bug of attn's", kind: "panic"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeDoctor{out: tt.out, err: tt.err, panics: tt.panics}
			f, _, log := doctorFixture(t, fake)
			rec := f.do(t, http.MethodGet, "/v1/doctor", nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			var d model.Diagnosis
			if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
				t.Fatal(err)
			}
			if len(d.Findings) != 1 || d.Findings[0].Verdict != model.VerdictWarn || d.Findings[0].Topic != "doctor" || !strings.Contains(rec.Body.String(), tt.want) {
				t.Errorf("the diagnosis %s, want a doctor warning saying %q", rec.Body, tt.want)
			}
			if !strings.Contains(log.String(), `"kind":"`+tt.kind+`"`) || strings.Contains(log.String(), "unknown flag") {
				t.Errorf("the log, want the kind %s alone:\n%s", tt.kind, log)
			}
		})
	}

	fake := &fakeDoctor{out: `{"findings":[` + finding("pass", "providers", strings.Repeat("y", 700)) + `]}`}
	f, _, _ := doctorFixture(t, fake)
	if d := f.diagnosis(t); len(d.Findings) != 1 || d.Findings[0].Topic != "providers" || len([]rune(d.Findings[0].Text)) != model.MaxFindingRunes {
		t.Errorf("a newer attn's topic, its words cut: %+v", d)
	}
}

// A topic is lower-case words joined by single hyphens, 32 characters at most,
// to the daemon as in api/openapi.yaml; anything else isn't one.
func TestDoctorTopics(t *testing.T) {
	schema := strictSpec(t).Components.Schemas["Finding"].Value
	fake := &fakeDoctor{}
	f, clk, _ := doctorFixture(t, fake)
	for topic, ok := range map[string]bool{
		"hooks": true, "codex-hooks": true, "antigravity-hooks": true, "a-b-c": true, strings.Repeat("a", 32): true,
		"": false, "Codex-hooks": false, "codex hooks": false, "codex_hooks": false, "-hooks": false, "hooks-": false, "codex--hooks": false, "hooks\n": false,
		strings.Repeat("a", 33): false, strings.Repeat("ab-", 11) + "ab": false,
	} {
		body, err := json.Marshal(model.Finding{Verdict: model.VerdictPass, Topic: topic, Text: "fine"})
		if err != nil {
			t.Fatal(err)
		}
		fake.out = `{"findings":[` + string(body) + `]}`
		clk.pass(doctorFresh + time.Second)
		d := f.diagnosis(t)
		if len(d.Findings) != 1 || (d.Findings[0].Topic == topic) != ok {
			t.Errorf("%q: %+v, want it taken: %v", topic, d.Findings, ok)
		}
		if err := visit(schema, string(body)); (err == nil) != ok {
			t.Errorf("%q in the spec: %v, want it taken: %v", topic, err, ok)
		}
	}
}

// A finding whose topic isn't one costs no other: it alone is left out, a last
// finding says how many were, a failure among them or not, and one line of the
// log names their topics; neither says anything of what they said. The answer
// stays within 32 findings.
func TestDoctorLeavesOutAFinding(t *testing.T) {
	fake := &fakeDoctor{out: `{"findings":[{"verdict":"pass","topic":"hooks","text":"fine"},{"verdict":"fail","topic":"Codex\u001b hooks","text":"PLANTED one"},` +
		`{"verdict":"warn","topic":"daemon","text":"slow"},{"verdict":"pass","topic":"keys_","text":"PLANTED two"}]}`}
	f, clk, log := doctorFixture(t, fake)
	leftOut := func(n, of int) model.Finding {
		return model.Finding{Verdict: "warn", Topic: "doctor", Text: fmt.Sprintf("the daemon can't read %d of attn doctor's %d findings, left out here: attn doctor in a terminal says them all", n, of)}
	}
	want := []model.Finding{{Verdict: "pass", Topic: "hooks", Text: "fine"}, {Verdict: "warn", Topic: "daemon", Text: "slow"}, leftOut(2, 4)}
	if d := f.diagnosis(t); !slices.Equal(d.Findings, want) {
		t.Errorf("the findings %+v, want %+v", d.Findings, want)
	}
	if logs := log.String(); strings.Count(logs, "left out") != 1 || !strings.Contains(logs, `"topics":["Codex hooks","keys_"]`) || strings.Contains(logs, "PLANTED") {
		t.Errorf("the log, want one line naming the two topics alone:\n%s", logs)
	}

	fake.out = `{"findings":[` + strings.Repeat(`{"verdict":"pass","topic":"hooks","text":"fine"},`, maxDoctorFindings-1) + `{"verdict":"fail","topic":"Codex hooks","text":"PLANTED"}]}`
	clk.pass(doctorFresh + time.Second)
	if d := f.diagnosis(t); len(d.Findings) != maxDoctorFindings || d.Findings[maxDoctorFindings-1] != leftOut(1, maxDoctorFindings) {
		t.Errorf("a failure left out of 32: %d findings, %+v; want 32, the last saying so", len(d.Findings), d.Findings)
	}
}

// A run past 12 s is stopped by the deadline the daemon gives it, and the
// daemon stopping stops one too: each a doctor warning saying so.
func TestDoctorStopsARunThatHangs(t *testing.T) {
	for _, tt := range []struct {
		name string
		stop func(*fixture)
		want string
	}{
		{"past 12 s", func(*fixture) { time.Sleep(doctorTimeout + time.Second) }, "didn't answer within 12s"},
		{"the daemon stopping", func(f *fixture) {
			if err := f.srv.Shutdown(context.Background()); err != nil {
				t.Error(err)
			}
		}, "the daemon stopped attn doctor as it stopped itself"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fake := &fakeDoctor{release: make(chan struct{})}
				f, _, _ := doctorFixture(t, fake)
				answered := make(chan model.Diagnosis, 1)
				go func() { answered <- f.diagnosis(t) }()
				synctest.Wait()
				tt.stop(f)
				d := <-answered
				if len(d.Findings) != 1 || d.Findings[0].Topic != "doctor" || !strings.Contains(d.Findings[0].Text, tt.want) {
					t.Errorf("a run stopped: %+v, want %q", d, tt.want)
				}
			})
		})
	}
}

// A daemon that runs no attn doctor says so, as a warning.
func TestDoctorNotRun(t *testing.T) {
	f := newFixture(t, nil)
	if d := f.diagnosis(t); len(d.Findings) != 1 || !strings.Contains(d.Findings[0].Text, "this daemon doesn't run attn doctor") {
		t.Errorf("the diagnosis %+v", d)
	}
}
