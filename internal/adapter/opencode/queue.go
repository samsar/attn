package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
)

// OpenCode keeps a queue of prompts for each session (its inbox), in its
// database. Its server takes the first as a turn's prompt once no turn runs,
// after one you interrupted too, and names it by the id it was put there under
// (EventInboxDelivered).
//
// OpenCode's own command would put a prompt there, but takes the words on its
// command line, where any process can read them. So attn's plugin does it, in
// a TUI that shows the session and is signed in to the server: attn leaves the
// reply in a file only the user can read (Config.Replies), and the plugin, which
// looks there every second, removes the file before it acts. Only one can
// remove it, so no reply is put there twice, and none stays in a file. Taking
// one back says no words, so OpenCode's command does that, whatever became of
// the TUI.

const (
	// queuedIn bounds the wait for the plugin: it looks each second, asks the
	// server, and runs attn to say how that went.
	queuedIn = 6 * time.Second
	// maxMessage is the most of a message that attn reads to learn that there
	// is one: a reply's words, escaped, and what OpenCode adds.
	maxMessage = 1 << 20
	// messagePrefix begins the id of each of OpenCode's messages, one on a queue
	// among them. attn's own ids go without it.
	messagePrefix = "msg_"
	replyFile     = ".json"
)

// The outcomes the plugin reports besides one that worked (""): any other is
// the name of the error OpenCode refused the reply with.
const (
	replyUnsure    = "unsure"
	sessionMissing = "SessionNotFoundError"
)

var (
	errNoTUI  = errors.New("no OpenCode shows it")
	errOldTUI = errors.New("the OpenCode that shows it began before attn's plugin there took replies: quit it, and u resumes the session")
)

var _ harness.Queues = (*Adapter)(nil)

// leftReply is a reply left for attn's plugin. Until, in Unix milliseconds, is
// when nobody waits for it any more: the plugin drops one it finds later.
type leftReply struct {
	ID      string `json:"id"`
	Session string `json:"sessionID"`
	Text    string `json:"text"`
	Until   int64  `json:"until"`
}

// Enqueue has a TUI that shows session put text on its queue under id
// (harness.Queues).
func (a *Adapter) Enqueue(ctx context.Context, session, id, text string) error {
	pid, err := a.replier(session)
	if err != nil {
		return err
	}
	answer := a.expectAnswer(id)
	defer a.forgetAnswer(id)
	path := filepath.Join(a.cfg.Replies, strconv.Itoa(pid)+"-"+id+replyFile)
	if err := leaveReply(path, leftReply{ID: messagePrefix + id, Session: session, Text: text, Until: a.cfg.Now().Add(queuedIn).UnixMilli()}); err != nil {
		return err
	}
	late := time.NewTimer(queuedIn)
	defer late.Stop()
	select {
	case outcome := <-answer:
		return replyError(outcome)
	case <-late.C:
	case <-ctx.Done():
	}
	// Whoever removes the file has the reply.
	switch err := os.Remove(path); {
	case err == nil:
		return fmt.Errorf("the OpenCode that shows it didn't take it in %s: is it stopped?", queuedIn)
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%w: attn's plugin in OpenCode took it, and didn't say what came of it", node.ErrMaybeTyped)
	default:
		return fmt.Errorf("%w: %w", node.ErrMaybeTyped, err)
	}
}

// replyError is what outcome, as the plugin reports it, says of a reply.
func replyError(outcome string) error {
	switch outcome {
	case "":
		return nil
	case replyUnsure:
		return fmt.Errorf("%w: OpenCode's server didn't say whether it took it", node.ErrMaybeTyped)
	case sessionMissing: // OpenCode writes a session as its first prompt comes
		return node.ErrNotBegun
	}
	return fmt.Errorf("OpenCode refused it (%s)", outcome)
}

// replier is the pid of the TUI that puts a reply on session's queue: of those
// that show it and take replies, the one paneOf picks.
func (a *Adapter) replier(session string) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var takes []*tui
	shown := false
	for _, key := range slices.Sorted(maps.Keys(a.tuis)) {
		t := a.tuis[key]
		if !slices.ContainsFunc(t.sessions(), func(id string) bool { return a.rootOf(id) == session }) {
			continue
		}
		shown = true
		if t.replies {
			takes = append(takes, t)
		}
	}
	switch {
	case len(takes) > 0:
		return a.paneOf(session, takes).pid, nil
	case shown:
		return 0, errOldTUI
	}
	return 0, errNoTUI
}

// expectAnswer is where the plugin's word on the reply id will come (answered).
func (a *Adapter) expectAnswer(id string) <-chan string {
	answer := make(chan string, 1)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.answers[id] = answer
	return answer
}

func (a *Adapter) forgetAnswer(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.answers, id)
}

// answered takes in e, the plugin's word on a reply. Callers hold mu.
func (a *Adapter) answered(e model.HookEvent) {
	if answer, ok := a.answers[e.Queued]; ok {
		delete(a.answers, e.Queued)
		answer <- e.Kind
	}
}

// Dequeue takes what Enqueue put on session's queue under id off it, and
// reports whether it was still there (harness.Queues). OpenCode answers the same
// for one its server has taken, but holds that as a message by then.
func (a *Adapter) Dequeue(ctx context.Context, session, id string) (bool, error) {
	at, message := "/api/session/"+session, messagePrefix+id
	if _, err := a.api(ctx, session, "DELETE", at+"/inbox/"+message, maxCmdStdout); err != nil && !notFound(err) {
		return false, err
	}
	_, err := a.api(ctx, session, "GET", at+"/message/"+message, maxMessage)
	if notFound(err) {
		return true, nil
	}
	return false, err
}

// notFound reports whether err is `opencode api` saying that there is no such
// thing.
func notFound(err error) bool {
	exit, ok := errors.AsType[*procutil.ExitError](err)
	return ok && strings.HasPrefix(exit.Stderr, "HTTP 404")
}

// leaveReply writes r at path, whole, for the plugin alone.
func leaveReply(path string, r leftReply) error {
	b, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("leave a reply for OpenCode: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("leave a reply for OpenCode: %w", err)
	}
	if err := writeWhole(path, b, 0o600); err != nil {
		return fmt.Errorf("leave a reply for OpenCode: %w", err)
	}
	return nil
}

// dropReplies removes the replies an earlier node, stopped before it could,
// left in Config.Replies.
func (a *Adapter) dropReplies() {
	entries, err := os.ReadDir(a.cfg.Replies)
	if err != nil {
		return // there is no such folder before the first reply
	}
	for _, e := range entries {
		if err := os.Remove(filepath.Join(a.cfg.Replies, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			a.cfg.Log.Warn("can't remove a reply an earlier node left for OpenCode", "err", err)
		}
	}
}
