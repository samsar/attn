package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"syscall"
	"time"
)

const (
	// askTimeout bounds one question to codex app-server, which takes about
	// a third of a second to answer.
	askTimeout = 15 * time.Second
	// maxAnswer is the longest message read from it.
	maxAnswer = 1 << 20
)

// ErrNoLimits means the account Codex is signed in with, if any, has no
// limits to ask for: they come with a ChatGPT plan, not with an API key.
var ErrNoLimits = errors.New("no usage limits: Codex isn't signed in with a ChatGPT plan")

// askID is the id of the request whose answer attn waits for; invalidRequest
// is the JSON-RPC code Codex refuses one with that it can't answer.
const (
	askID          = 2
	invalidRequest = -32600
)

// question is what attn says to codex app-server, a JSON-RPC message a line:
// hello, then a request with its parameters.
const question = `{"id":1,"method":"initialize","params":{"clientInfo":{"name":"attn","title":"attn","version":"1"}}}
{"method":"initialized"}
{"id":2,"method":%q,"params":%s}
`

// refused is codex app-server's refusal of a request, by its JSON-RPC code.
type refused struct{ code int }

func (e *refused) Error() string { return fmt.Sprintf("codex app-server refused (code %d)", e.code) }

// AskUsage asks OpenAI, through the Codex at path run in env, for the limits
// of the account the Reader's home is signed in to. The answer holds more of
// the account than its limits, so nothing else of it is decoded.
func (r *Reader) AskUsage(ctx context.Context, path string, env []string) (Usage, error) {
	var a limitsAnswer
	// Those Codex may reset early aren't asked for.
	err := r.ask(ctx, path, env, "account/rateLimits/read", `{"excludeResetCreditDetails":true}`, &a)
	if no, ok := errors.AsType[*refused](err); ok && no.code == invalidRequest {
		return Usage{}, ErrNoLimits
	}
	if err != nil {
		return Usage{}, fmt.Errorf("read the limits: %w", err)
	}
	return a.usage(time.Now()), nil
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
		return &refused{code: a.Error.Code}
	case a != nil:
		// How it ended once it answered changes nothing.
		if !decode(a.Result, v) {
			return errors.New("codex app-server's answer isn't of a form attn knows")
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
	ID        string         `json:"limitId"`
	Name      string         `json:"limitName"`
	Primary   *accountWindow `json:"primary"`
	Secondary *accountWindow `json:"secondary"`
}

type accountWindow struct {
	Used     *float64 `json:"usedPercent"`
	Minutes  int64    `json:"windowDurationMins"`
	ResetsAt int64    `json:"resetsAt"`
}

func (l accountLimit) limit(at time.Time) Limit {
	return rolloutLimit{ID: l.ID, Name: l.Name, Primary: (*rolloutWindow)(l.Primary), Secondary: (*rolloutWindow)(l.Secondary)}.limit(at)
}

// usage is a's limits, read at now.
func (a limitsAnswer) usage(now time.Time) Usage {
	var u Usage
	for id, l := range a.All {
		if l.ID == "" {
			l.ID = id
		}
		u = u.Merge(Usage{Limits: []Limit{l.limit(now)}})
	}
	if len(u.Limits) == 0 && a.Main != nil {
		u = u.Merge(Usage{Limits: []Limit{a.Main.limit(now)}})
	}
	return u
}
