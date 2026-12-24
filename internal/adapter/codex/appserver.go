package codex

import (
	"bufio"
	"context"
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
// is the JSON-RPC code Codex refuses it with when there are no limits.
const (
	askID          = 2
	invalidRequest = -32600
)

// question is what attn says to codex app-server, a JSON-RPC message a line:
// hello, then what is used of the account's limits. Those it may reset early
// aren't asked for.
var question = []byte(`{"id":1,"method":"initialize","params":{"clientInfo":{"name":"attn","title":"attn","version":"1"}}}
{"method":"initialized"}
{"id":2,"method":"account/rateLimits/read","params":{"excludeResetCreditDetails":true}}
`)

// AskUsage asks OpenAI, through the Codex at path run in env, for the limits
// of the account the Reader's home is signed in to: a `codex app-server` of
// its own, over its stdin and stdout, which starts no daemon, touches none
// that runs, and ends with the answer. The answer holds more of the account
// than its limits, so nothing else of it is decoded, and no error quotes it.
func (r *Reader) AskUsage(ctx context.Context, path string, env []string) (Usage, error) {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "app-server")
	cmd.Env = append(slices.Clone(env), "CODEX_HOME="+r.home)
	cmd.Dir = r.home // where no project's settings apply
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	in, err := cmd.StdinPipe()
	if err != nil {
		return Usage{}, fmt.Errorf("run codex app-server: %w", err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return Usage{}, fmt.Errorf("run codex app-server: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return Usage{}, fmt.Errorf("run codex app-server: %w", pathless(err))
	}
	// Killing it doesn't end the read: a process it left behind may hold its
	// output open.
	stop := context.AfterFunc(ctx, func() { _ = out.Close() })
	a, askErr := ask(in, out)
	stop()
	exitErr := cmd.Wait()
	switch {
	case a != nil:
		// How it ended once it answered changes nothing.
		return a.usage(time.Now())
	case ctx.Err() != nil:
		return Usage{}, fmt.Errorf("codex app-server gave no answer: %w", ctx.Err())
	default:
		return Usage{}, fmt.Errorf("codex app-server gave no answer: %w", errors.Join(askErr, exitErr, io.ErrUnexpectedEOF))
	}
}

// ask sends the question and returns its answer; nil when out ends without
// one. in stays open until the answer comes, since the app-server drops what
// it was asked as its input ends, and its closing then ends the app-server.
func ask(in io.WriteCloser, out io.Reader) (*answer, error) {
	_, writeErr := in.Write(question)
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

// answer is what attn reads of a message from codex app-server.
type answer struct {
	ID     int    `json:"id"`
	Method string `json:"method"`
	Error  *struct {
		Code int `json:"code"`
	} `json:"error"`
	Result struct {
		// All is every limit by its id, and Main the one an older Codex gives
		// alone.
		All  map[string]accountLimit `json:"rateLimitsByLimitId"`
		Main *accountLimit           `json:"rateLimits"`
	} `json:"result"`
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
func (a answer) usage(now time.Time) (Usage, error) {
	switch {
	case a.Error != nil && a.Error.Code == invalidRequest:
		return Usage{}, ErrNoLimits
	case a.Error != nil:
		return Usage{}, fmt.Errorf("codex app-server refused to read the limits (code %d)", a.Error.Code)
	}
	var u Usage
	for id, l := range a.Result.All {
		if l.ID == "" {
			l.ID = id
		}
		u = u.Merge(Usage{Limits: []Limit{l.limit(now)}})
	}
	if len(u.Limits) == 0 && a.Result.Main != nil {
		u = u.Merge(Usage{Limits: []Limit{a.Result.Main.limit(now)}})
	}
	return u, nil
}
