package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/textutil"
)

// GET /v1/doctor runs attn doctor --json as the daemon's child, so its
// findings are the CLI's by construction, made in the daemon's environment,
// and a check that hangs or panics takes only the child with it. Its reads
// of the daemon come back through this socket, so the handler holds no lock
// while it waits.

// Bounds on a run of attn doctor.
const (
	doctorTimeout = 12 * time.Second
	// doctorFresh is how long a run's answer serves the requests after it.
	doctorFresh       = 10 * time.Second
	maxDoctorStdout   = 64 << 10
	maxDoctorStderr   = 4 << 10
	maxDoctorFindings = 32
	maxDoctorTopic    = 32
	// maxDoctorFix bounds the command that fixes a finding.
	maxDoctorFix = 300
)

// doctorTopic is a finding's topic as the daemon reads one, maxDoctorTopic
// long at most: a topic a newer attn adds is taken, so long as it is one.
var doctorTopic = regexp.MustCompile(`^[a-z]+(-[a-z]+)*$`)

// Doctor is how the daemon runs attn doctor --json: its own executable
// (Path), in Env and Dir, through Run (procutil.Run). A Run of nil runs
// nothing, and the answer says so.
type Doctor struct {
	Path string
	Env  []string
	Dir  string
	Run  func(context.Context, procutil.Cmd) ([]byte, error)
}

// doctorRuns is attn doctor run one at a time, and the last run's answer.
type doctorRuns struct {
	group singleflight.Group
	mu    sync.Mutex
	last  model.Diagnosis
	ended time.Time
}

// fresh is the last run's answer while it ended within doctorFresh of now.
func (d *doctorRuns) fresh(now time.Time) (model.Diagnosis, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.last, !d.ended.IsZero() && now.Sub(d.ended) < doctorFresh
}

// keep keeps a run's answer, as of its end at now.
func (d *doctorRuns) keep(diag model.Diagnosis, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.last, d.ended = diag, now
}

// Why a run gave no findings, as the log says it.
const (
	doctorTimedOut = "timeout"
	doctorExited   = "exit"
	doctorAnswered = "answer"
	doctorPanicked = "panic"
)

// doctor is GET /v1/doctor: the last run's findings while under
// doctorFresh old, else a run's, joining the one under way.
func (s *Server) doctor(w http.ResponseWriter, r *http.Request) {
	d, err := s.diagnosis(r.Context())
	if err != nil {
		return // the client left
	}
	s.writeJSON(w, r, d)
}

// diagnosis is the last run's answer while it is fresh, else that of a run
// it starts or joins. A run outlives a request that leaves, for those
// waiting on it.
func (s *Server) diagnosis(ctx context.Context) (model.Diagnosis, error) {
	runs := &s.doctorRuns
	answer := runs.group.DoChan("doctor", func() (any, error) {
		if d, ok := runs.fresh(s.opts.Now()); ok {
			return d, nil
		}
		d := s.runDoctor(context.WithoutCancel(ctx))
		runs.keep(d, s.opts.Now())
		return d, nil
	})
	select {
	case res := <-answer:
		d, _ := res.Val.(model.Diagnosis)
		return d, nil
	case <-ctx.Done():
		return model.Diagnosis{}, ctx.Err()
	}
}

// runDoctor runs attn doctor --json once, within doctorTimeout or until the
// daemon stops, and reads its answer.
func (s *Server) runDoctor(ctx context.Context) model.Diagnosis {
	ctx, cancel := context.WithTimeout(ctx, doctorTimeout)
	defer cancel()
	stop := context.AfterFunc(s.stopping, cancel)
	defer stop()
	ranAt, began := s.opts.Now(), time.Now()
	findings, failed := s.doctorFindingsSafely(ctx)
	took := time.Since(began)
	if failed != "" {
		s.log.Warn("attn doctor gave the daemon no findings", "kind", failed, "took_ms", took.Milliseconds())
	} else {
		s.log.Debug("attn doctor ran", "took_ms", took.Milliseconds(), "pass", verdicts(findings, model.VerdictPass),
			"warn", verdicts(findings, model.VerdictWarn), "fail", verdicts(findings, model.VerdictFail))
	}
	return model.Diagnosis{Findings: findings, RanAt: ranAt, TookMS: took.Milliseconds()}
}

// doctorFindingsSafely is doctorFindings, a panic in it a finding of its
// own: it runs in singleflight's goroutine, where a panic would end the
// daemon.
func (s *Server) doctorFindingsSafely(ctx context.Context) (findings []model.Finding, failed string) {
	defer func() {
		if v := recover(); v != nil {
			s.log.Error("running attn doctor panicked", "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			findings, failed = []model.Finding{doctorWarns("the daemon failed reading attn doctor, a bug of attn's: attn doctor in a terminal says what it finds")}, doctorPanicked
		}
	}()
	return s.doctorFindings(ctx)
}

// doctorFindings is what a run of attn doctor found, or a finding saying
// why it found nothing, and which kind of failure that was.
func (s *Server) doctorFindings(ctx context.Context) ([]model.Finding, string) {
	d := s.opts.Doctor
	if d.Run == nil {
		return []model.Finding{doctorWarns("this daemon doesn't run attn doctor: attn doctor in a terminal checks attn")}, doctorExited
	}
	out, err := d.Run(ctx, procutil.Cmd{
		Path: d.Path, Args: []string{"doctor", "--json"}, Env: d.Env, Dir: d.Dir,
		Timeout: doctorTimeout, MaxStdout: maxDoctorStdout, MaxStderr: maxDoctorStderr,
	})
	if err != nil {
		f, kind := doctorFailed(err)
		return []model.Finding{f}, kind
	}
	findings, unread, err := readFindings(out)
	if err != nil {
		return []model.Finding{doctorWarns("attn doctor's answer isn't one the daemon reads (" + err.Error() + "): attn doctor in a terminal says what it found")}, doctorAnswered
	}
	if n := len(unread); n > 0 {
		s.log.Warn("attn doctor's findings left out: the daemon can't read their topics", "topics", unread)
		// In the place of one left out, so never past maxDoctorFindings.
		findings = append(findings, doctorWarns(fmt.Sprintf("the daemon can't read %d of attn doctor's %d findings, left out here: attn doctor in a terminal says them all", n, len(findings)+n)))
	}
	return findings, ""
}

// doctorFailed is a run that failed, in words, and its kind.
func doctorFailed(err error) (model.Finding, string) {
	exit, exited := errors.AsType[*procutil.ExitError](err)
	switch {
	case errors.Is(err, procutil.ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		return doctorWarns(fmt.Sprintf("attn doctor didn't answer within %s, so the daemon stopped it: attn doctor in a terminal says what it waits on", doctorTimeout)), doctorTimedOut
	case errors.Is(err, procutil.ErrOutputTooLarge):
		return doctorWarns(fmt.Sprintf("attn doctor answered more than %d KiB, which the daemon doesn't read: attn doctor in a terminal says what it found", maxDoctorStdout>>10)), doctorAnswered
	case exited:
		return doctorWarns(fmt.Sprintf("attn doctor exited with status %d without answering: attn doctor in a terminal says why", exit.Code)), doctorExited
	case errors.Is(err, context.Canceled):
		return doctorWarns("the daemon stopped attn doctor as it stopped itself"), doctorExited
	}
	return doctorWarns("the daemon couldn't run attn doctor: " + textutil.Clean(err.Error(), model.MaxFindingRunes)), doctorExited
}

// doctorWarns is a run's failure as a finding.
func doctorWarns(text string) model.Finding {
	return model.Finding{Verdict: model.VerdictWarn, Topic: "doctor", Text: text}
}

// readFindings reads attn doctor --json's answer strictly: one JSON object
// of findings alone, 32 at most, each a known verdict, a topic, and words,
// which it cleans and cuts. A finding whose topic isn't one is left out, its
// topic in unread, cleaned, unless that leaves none.
func readFindings(out []byte) (findings []model.Finding, unread []string, err error) {
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.DisallowUnknownFields()
	var d struct {
		Findings []model.Finding `json:"findings"`
	}
	if err := dec.Decode(&d); err != nil {
		return nil, nil, fmt.Errorf("not its JSON: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, nil, errors.New("more than its JSON")
	}
	switch {
	case d.Findings == nil:
		return nil, nil, errors.New("no findings")
	case len(d.Findings) > maxDoctorFindings:
		return nil, nil, fmt.Errorf("%d findings, past %d", len(d.Findings), maxDoctorFindings)
	}
	findings = make([]model.Finding, 0, len(d.Findings))
	for _, f := range d.Findings {
		if !slices.Contains([]string{model.VerdictPass, model.VerdictWarn, model.VerdictFail}, f.Verdict) {
			return nil, nil, fmt.Errorf("a verdict %q", textutil.Clean(f.Verdict, 16))
		}
		if len(f.Topic) > maxDoctorTopic || !doctorTopic.MatchString(f.Topic) {
			unread = append(unread, textutil.Clean(f.Topic, maxDoctorTopic))
			continue
		}
		if f.Text = textutil.Clean(f.Text, model.MaxFindingRunes); f.Text == "" {
			return nil, nil, fmt.Errorf("nothing said of %s", f.Topic)
		}
		if f.Fix != nil {
			if f.Fix.By != model.FixAnyone && f.Fix.By != model.FixPerson {
				return nil, nil, fmt.Errorf("a fix by %q", textutil.Clean(f.Fix.By, 16))
			}
			f.Fix.Command = textutil.Clean(f.Fix.Command, maxDoctorFix)
		}
		findings = append(findings, f)
	}
	if len(findings) == 0 && len(unread) > 0 {
		return nil, nil, fmt.Errorf("a topic %q", unread[0])
	}
	return findings, unread, nil
}

// verdicts counts findings of verdict v.
func verdicts(findings []model.Finding, v string) int {
	n := 0
	for _, f := range findings {
		if f.Verdict == v {
			n++
		}
	}
	return n
}
