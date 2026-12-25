package codex

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
)

const (
	// askTimeout bounds one question to codex app-server, which takes about
	// a third of a second to answer.
	askTimeout = 15 * time.Second
	// maxAnswer is the longest message read from it, which a thread's queue,
	// whole messages of yours, can make long.
	maxAnswer = 16 << 20
)

// errForm means attn can't read an answer. It quotes nothing of it, which may
// hold the account's own.
var errForm = errors.New("codex app-server's answer isn't of a form attn knows")

// errNoAnswer means a request was sent and nothing says what became of it.
var errNoAnswer = errors.New("codex app-server gave no answer")

// errNoHello means it answered nothing at all, so no request was sent.
var errNoHello = errors.New("codex app-server didn't start")

// helloID and askID are the ids of hello and of the request after it.
const (
	helloID = 1
	askID   = 2
)

// invalidRequest is the JSON-RPC code Codex refuses a request with that it
// can't answer as things are, and needsAccount what it says with it when that
// is for want of a ChatGPT account. The code alone could mean that it no longer
// knows the request.
const (
	invalidRequest = -32600
	needsAccount   = "authentication required"
)

// hello and question are what attn says to codex app-server, a JSON-RPC message
// a line: who asks, then, once that is answered, a request with its parameters.
// Codex refuses a request it calls experimental, as those for a thread's queue
// are, unless hello says so.
const (
	hello = `{"id":1,"method":"initialize","params":{"clientInfo":{"name":"attn","title":"attn","version":"1"}%s}}
`
	question = `{"method":"initialized"}
{"id":2,"method":%q,"params":%s}
`
)

const experimental = `,"capabilities":{"experimentalApi":true}`

// request is one to codex app-server: its method, its parameters in JSON, and
// what hello says beside who asks (experimental, or nothing).
type request struct{ method, params, hello string }

// refused is codex app-server's refusal of a request, by its JSON-RPC code, and
// whether it was for want of an account.
type refused struct {
	code      int
	noAccount bool
}

func (e *refused) Error() string { return fmt.Sprintf("codex app-server refused (code %d)", e.code) }

// AskUsage asks OpenAI, through the Codex at path run in env, for the limits
// of the account the Reader's home is signed in to: none, UsageNoAccount, when
// it is signed in to no ChatGPT plan, which they come with. FetchedAt is when
// it answered, either way. The answer holds more of the account than its
// limits, so nothing else of it is decoded.
func (r *Reader) AskUsage(ctx context.Context, path string, env []string) (harness.Usage, error) {
	var raw json.RawMessage
	// Those Codex may reset early aren't asked for.
	err := r.ask(ctx, path, env, request{method: "account/rateLimits/read", params: `{"excludeResetCreditDetails":true}`}, &raw)
	now := r.now().Round(0) // a time to show and compare with those Codex wrote down
	if no, ok := errors.AsType[*refused](err); ok && no.noAccount {
		return harness.Usage{State: model.UsageNoAccount, FetchedAt: now}, nil
	}
	if err != nil {
		return harness.Usage{}, fmt.Errorf("read the limits: %w", err)
	}
	limits, ok := parseLimits(raw, now)
	if !ok {
		return harness.Usage{}, fmt.Errorf("read the limits: %w", errForm)
	}
	return harness.Usage{State: model.UsageCached, FetchedAt: now, Limits: limits}, nil
}

// ask has the Codex at path, run in env, answer asked for the Reader's home, as
// askServer does.
func (r *Reader) ask(ctx context.Context, path string, env []string, asked request, v any) error {
	// In the home, no project's settings apply.
	return askServer(ctx, harness.Asking{Path: path, Env: append(slices.Clone(env), homeEnv+"="+r.home), Dir: r.home}, asked, v)
}

// askServer has the Codex at q answer asked, and decodes from the answer what v
// names. It is a `codex app-server` of its own, over its stdin and stdout, which
// starts no daemon, touches none that runs, and ends with the answer. No error
// quotes asked or the answer; one that wraps errNoAnswer or errForm leaves open
// what became of asked.
func askServer(ctx context.Context, q harness.Asking, asked request, v any) error {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, q.Path, "app-server") //nolint:gosec // G204: the Codex attn found, run without a shell
	cmd.Env, cmd.Dir = q.Env, q.Dir
	s, err := serve(ctx, cmd)
	if err != nil {
		return err
	}
	a, sent, askErr := exchange(s.in, s.out, fmt.Sprintf(hello, asked.hello), fmt.Sprintf(question, asked.method, asked.params))
	s.stop()
	exitErr := s.cmd.Wait()
	silent := &unanswered{what: errNoAnswer}
	if !sent {
		silent.what = errNoHello
	}
	switch {
	case a != nil && a.Error != nil:
		return &refused{code: a.Error.Code, noAccount: a.Error.Code == invalidRequest && strings.Contains(a.Error.Message, needsAccount)}
	case a != nil:
		// How it ended once it answered changes nothing.
		if !decode(a.Result, v) {
			return errForm
		}
		return nil
	case ctx.Err() != nil:
		silent.why = ctx.Err()
	case askErr != nil && !errors.Is(askErr, syscall.EPIPE):
		silent.why = askErr
	default:
		// It ended before it was asked, or answered. How it did says why, and that
		// attn could write to it no more says nothing.
		silent.why = exitErr
	}
	return silent
}

// unanswered is a codex app-server that gave no answer: what of, errNoAnswer,
// errNoHello or errEnded, and why, nil for one that ended well. Its words are one line, to
// show.
type unanswered struct{ what, why error }

func (e *unanswered) Error() string {
	switch {
	case e.why == nil:
		return e.what.Error()
	case errors.Is(e.why, context.DeadlineExceeded):
		return e.what.Error() + " in time"
	}
	return e.what.Error() + ": " + e.why.Error()
}

func (e *unanswered) Unwrap() []error {
	if e.why == nil {
		return []error{e.what}
	}
	return []error{e.what, e.why}
}

// server is a `codex app-server` of attn's own, which ends as its input does.
// stop has the end of its context leave in and out open.
type server struct {
	cmd  *exec.Cmd
	in   io.WriteCloser
	out  io.ReadCloser
	stop func() bool
}

// serve starts cmd, a `codex app-server`, in a process group of its own, which is
// killed as cmd's context ends. What is said to it and read of it ends as ctx does.
func serve(ctx context.Context, cmd *exec.Cmd) (*server, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("run codex app-server: %w", err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("run codex app-server: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("run codex app-server: %w", pathless(err))
	}
	// Killing it ends neither a read nor a write: a process it left behind may
	// hold its output, or its input, open.
	stop := context.AfterFunc(ctx, func() { _, _ = out.Close(), in.Close() })
	return &server{cmd: cmd, in: in, out: out, stop: stop}, nil
}

// exchange says greeting, then sends asked once that is answered, and returns
// its answer, or greeting's when that was refused; nil when out ends without one.
// sent is whether asked was, in whole or in part. in stays open until the answer
// comes, since the app-server drops what it was asked as its input ends, and its
// closing then ends the app-server.
func exchange(in io.WriteCloser, out io.Reader, greeting, asked string) (a *answer, sent bool, err error) {
	_, err = io.WriteString(in, greeting)
	lines := bufio.NewScanner(out)
	lines.Buffer(nil, maxAnswer)
	for lines.Scan() {
		var a answer
		switch {
		case !decode(lines.Bytes(), &a) || a.Method != "":
			// a notification, or a request of its own
		case a.ID == helloID && a.Error == nil && !sent:
			_, askErr := io.WriteString(in, asked)
			sent, err = true, cmp.Or(err, askErr)
		case a.ID == helloID && !sent, a.ID == askID && sent:
			return &a, sent, errors.Join(err, in.Close())
		}
	}
	return nil, sent, cmp.Or(lines.Err(), err)
}

// answer is a message from codex app-server.
type answer struct {
	ID     int    `json:"id"`
	Method string `json:"method"`
	Error  *struct {
		Code int `json:"code"`
		// Message can hold the account's own, so nothing repeats it.
		Message string `json:"message"`
	} `json:"error"`
	Result json.RawMessage `json:"result"`
}

// limitsAnswer is what attn reads of the account's limits: All is every limit
// by its id, and Main the one an older Codex gives alone.
type limitsAnswer struct {
	All  map[string]accountLimit `json:"rateLimitsByLimitId"`
	Main *accountLimit           `json:"rateLimits"`
}

// accountLimit is a limit as the app-server gives it.
type accountLimit struct {
	ID        string      `json:"limitId"`
	Name      string      `json:"limitName"`
	Primary   givenWindow `json:"primary"`
	Secondary givenWindow `json:"secondary"`
}

// givenWindow is a window, nil for null, and whether the answer had either: a
// limit that names no window differs from one attn no longer finds them in.
type givenWindow struct {
	window *accountWindow
	given  bool
}

type accountWindow struct {
	Used     *float64 `json:"usedPercent"`
	Minutes  int64    `json:"windowDurationMins"`
	ResetsAt int64    `json:"resetsAt"`
}

func (w *givenWindow) UnmarshalJSON(b []byte) error {
	w.given = true
	return json.Unmarshal(b, &w.window)
}

// parseLimits reads the limits, as of now, of an answer; none when it says that
// the account has none. It is false for an answer whose limits aren't of the
// form attn knows, as a guess at them would replace numbers that were read.
func parseLimits(b []byte, now time.Time) ([]model.UsageLimit, bool) {
	var a limitsAnswer
	if json.Unmarshal(b, &a) != nil || a.Main == nil && len(a.All) == 0 {
		return nil, false
	}
	if len(a.All) == 0 {
		a.All = map[string]accountLimit{a.Main.ID: *a.Main}
	}
	limits := make([]model.UsageLimit, 0, len(a.All))
	for id, l := range a.All {
		r := rolloutLimit{
			ID: cmp.Or(l.ID, id), Name: l.Name,
			Primary: (*rolloutWindow)(l.Primary.window), Secondary: (*rolloutWindow)(l.Secondary.window),
		}
		if !l.Primary.given && !l.Secondary.given || !r.numbered() {
			return nil, false
		}
		limits = append(limits, r.limit(now))
	}
	return newest(limits), true
}
