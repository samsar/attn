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
	// maxAnswer is the longest message read from it.
	maxAnswer = 1 << 20
)

// errForm means attn can't read an answer. It quotes nothing of it, which may
// hold the account's own.
var errForm = errors.New("codex app-server's answer isn't of a form attn knows")

// askID is the id of the request whose answer attn waits for.
const askID = 2

// invalidRequest is the JSON-RPC code Codex refuses a request with that it
// can't answer as things are, and needsAccount what it says with it when that
// is for want of a ChatGPT account. The code alone could mean that it no longer
// knows the request.
const (
	invalidRequest = -32600
	needsAccount   = "authentication required"
)

// question is what attn says to codex app-server, a JSON-RPC message a line:
// hello, then a request with its parameters.
const question = `{"id":1,"method":"initialize","params":{"clientInfo":{"name":"attn","title":"attn","version":"1"}}}
{"method":"initialized"}
{"id":2,"method":%q,"params":%s}
`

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
	err := r.ask(ctx, path, env, "account/rateLimits/read", `{"excludeResetCreditDetails":true}`, &raw)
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

// ask has the Codex at path, run in env, answer method for the Reader's home,
// and decodes from the answer what v names. It is a `codex app-server` of its
// own, over its stdin and stdout, which starts no daemon, touches none that
// runs, and ends with the answer. No error quotes the answer.
func (r *Reader) ask(ctx context.Context, path string, env []string, method, params string, v any) error {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "app-server")
	cmd.Env = append(slices.Clone(env), homeEnv+"="+r.home)
	cmd.Dir = r.home // where no project's settings apply
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	in, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("run codex app-server: %w", err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("run codex app-server: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("run codex app-server: %w", pathless(err))
	}
	// Killing it doesn't end the read: a process it left behind may hold its
	// output open.
	stop := context.AfterFunc(ctx, func() { _ = out.Close() })
	a, askErr := exchange(in, out, fmt.Sprintf(question, method, params))
	stop()
	exitErr := cmd.Wait()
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
		return fmt.Errorf("codex app-server gave no answer: %w", ctx.Err())
	default:
		return fmt.Errorf("codex app-server gave no answer: %w", errors.Join(askErr, exitErr, io.ErrUnexpectedEOF))
	}
}

// exchange sends asked and returns its answer; nil when out ends without
// one. in stays open until the answer comes, since the app-server drops what
// it was asked as its input ends, and its closing then ends the app-server.
func exchange(in io.WriteCloser, out io.Reader, asked string) (*answer, error) {
	_, writeErr := io.WriteString(in, asked)
	lines := bufio.NewScanner(out)
	lines.Buffer(nil, maxAnswer)
	for lines.Scan() {
		var a answer
		if !decode(lines.Bytes(), &a) || a.ID != askID || a.Method != "" {
			continue // a notification, or the answer to hello
		}
		return &a, errors.Join(writeErr, in.Close())
	}
	return nil, errors.Join(writeErr, lines.Err())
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
