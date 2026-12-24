// Package looks bounds calls that can hang. Whatever asks the system about a
// file can block for as long as the volume that holds it is stalled, as a
// network mount can be, and can't be cancelled. Made through a Looks, such a
// call costs its caller a moment and a goroutine that waits with it, and few of
// those are ever out at once.
//
// Each user has a Looks of its own, so that what is stuck for one takes no
// other's calls: nothing here is shared between two of them. One that asks
// about unlike things, such as processes and files of its own, may want a
// Looks for each kind.
//
// A call is named by what it is about. One about a process is named by its pid
// and its start time together: by the pid alone, a call stuck on a process that
// has ended would hold up those about the next to have its pid.
package looks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"runtime/debug"
	"sync"
	"time"
)

var (
	// ErrSlow means the call didn't answer within the limit. It may still be
	// out, and what it answers then is dropped.
	ErrSlow = errors.New("it didn't answer in time")
	// ErrStuck means nothing was asked, as a call about the same thing is still
	// out: one that hangs, one given up on a moment ago, or another caller's
	// that is about to answer.
	ErrStuck = errors.New("a call about it hasn't answered yet")
	// ErrTooMany means nothing was asked, as too many calls about other things
	// are still out.
	ErrTooMany = errors.New("too many calls haven't answered yet")
	// ErrPanicked means the call panicked, which is a mistake in it.
	ErrPanicked = errors.New("the call panicked")
)

// Unanswered reports whether err is Do's word that it has no answer: ErrSlow,
// ErrStuck, ErrTooMany, or its context's error. None says anything of the thing
// asked about, whether it hangs included, so what was known of it before still
// is, a look older. A context's error that a call answers with, as for a time
// limit of its own, is an answer.
func Unanswered(err error) bool {
	_, over := errors.AsType[*contextOver](err)
	return over || errors.Is(err, ErrSlow) || errors.Is(err, ErrStuck) || errors.Is(err, ErrTooMany)
}

// contextOver is the error of Do's context, done before there was an answer.
type contextOver struct{ error }

func (e *contextOver) Unwrap() error { return e.error }

// errNoAnswer is a call that ended its goroutine (runtime.Goexit).
var errNoAnswer = errors.New("the call ended without an answer")

// Looks makes calls that can hang: each has limit to answer, none is made about
// a thing while one about it is still out, and none at all while most are.
type Looks struct {
	log   *slog.Logger
	limit time.Duration
	most  int

	mu  sync.Mutex
	out map[string]bool
	// told are the panics logged, by the calls that led to each.
	told map[[32]uintptr]bool
}

// New returns a Looks whose calls have limit each to answer, and of which most
// may be out at once. A panic of one is logged to log, where that isn't nil.
func New(log *slog.Logger, limit time.Duration, most int) *Looks {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Looks{log: log, limit: limit, most: most, out: map[string]bool{}, told: map[[32]uintptr]bool{}}
}

// Do makes call, which is about what, within l's bounds, and returns its answer.
// One that comes late is dropped, so it can neither pass for a newer one nor
// for one about something else that has since taken what's name.
//
// It makes no call once ctx is done, and waits for none past that: the error is
// ctx's then. The bounds are on each call, so a caller that makes many needs a
// ctx with a deadline to bound them all, and must not begin with the same ones
// each time: slow ones would leave the last never asked about. Callers that can
// ask about one thing at the same time take turns, or keep the last answer,
// since all but the first get ErrStuck.
//
// A call can go on long after Do has returned, so it must hand over what it has
// in its answer, and write to nothing its caller reads. One that panics is
// ErrPanicked, and is logged however late it comes, once for each way there.
func Do[T any](ctx context.Context, l *Looks, what string, call func() (T, error)) (T, error) {
	type answer struct {
		v   T
		err error
	}
	var none T
	if err := ctx.Err(); err != nil {
		return none, &contextOver{err}
	}
	if err := l.begin(what); err != nil {
		return none, err
	}
	answered := make(chan answer, 1)
	go func() {
		a := answer{err: errNoAnswer}
		defer func() {
			if p := recover(); p != nil {
				a = answer{err: fmt.Errorf("%w: %s", ErrPanicked, say(p))}
				l.tell(p)
			}
			// First, so that whoever has the answer can ask again.
			l.end(what)
			answered <- a
		}()
		a.v, a.err = call()
	}()
	timer := time.NewTimer(l.limit)
	defer timer.Stop()
	select {
	case a := <-answered:
		if over := ctx.Err(); over != nil && a.err != nil {
			// It may have failed for that alone, if it goes by ctx too.
			return none, &contextOver{over}
		}
		return a.v, a.err
	case <-timer.C:
		return none, ErrSlow
	case <-ctx.Done():
		return none, &contextOver{ctx.Err()}
	}
}

// begin marks a call about what as out, or says why none may be made.
func (l *Looks) begin(what string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case l.out[what]:
		return ErrStuck
	case len(l.out) >= l.most:
		return ErrTooMany
	}
	l.out[what] = true
	return nil
}

func (l *Looks) end(what string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.out, what)
}

// tell logs p, which a call has just panicked with, unless one has come this way
// before: the same call can be made every few seconds. It doesn't say what the
// call was about, which can name anything.
func (l *Looks) tell(p any) {
	var way [32]uintptr
	runtime.Callers(1, way[:])
	l.mu.Lock()
	told := l.told[way]
	l.told[way] = true
	l.mu.Unlock()
	if !told {
		l.log.Error("a call that can hang panicked", "panic", say(p), "stack", string(debug.Stack()))
	}
}

// say is what a call panicked with, in words that can go in a log or on a
// screen: the runtime's own, or else only its type, as it could hold anything.
func say(panicked any) string {
	if err, ok := panicked.(runtime.Error); ok {
		return err.Error()
	}
	return fmt.Sprintf("a %T", panicked)
}
