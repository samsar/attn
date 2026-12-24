package looks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// quiet is a log for the tests that look at none.
var quiet = slog.New(slog.DiscardHandler)

func now() (string, error) { return "now", nil }

// hangs is a call that answers late, once release is closed.
func hangs(release <-chan struct{}) func() (string, error) {
	return func() (string, error) { <-release; return "late", nil }
}

// ask fails t unless a call about what answers want or wantErr.
func ask(t *testing.T, l *Looks, what string, call func() (string, error), want string, wantErr error) {
	t.Helper()
	if got, err := Do(t.Context(), l, what, call); got != want || !errors.Is(err, wantErr) {
		t.Errorf("%s: %q, %v; want %q, %v", what, got, err, want, wantErr)
	}
}

func TestDo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := New(quiet, time.Second, 2)
		release := make(chan struct{})
		began := time.Now()
		ask(t, l, "a", now, "now", nil)
		ask(t, l, "a", hangs(release), "", ErrSlow)
		if took := time.Since(began); took != time.Second {
			t.Errorf("a slow call took %v, want its limit", took)
		}
		ask(t, l, "a", now, "", ErrStuck)
		ask(t, l, "b", now, "now", nil)
		ask(t, l, "b", hangs(release), "", ErrSlow)
		ask(t, l, "c", now, "", ErrTooMany)
		if took := time.Since(began); took != 2*time.Second {
			t.Errorf("calls that couldn't be made took %v", took-2*time.Second)
		}
		close(release)
		synctest.Wait()
		ask(t, l, "a", now, "now", nil)
		ask(t, l, "c", now, "now", nil)
		no := errors.New("no")
		ask(t, l, "c", func() (string, error) { return "", no }, "", no)
	})
}

// Whoever has an answer can ask about the same thing at once: by then the call
// is no longer marked as out.
func TestAskedAgainAtOnce(t *testing.T) {
	l := New(quiet, time.Minute, 1)
	// The mark can't be taken away for a moment, and so nothing is answered.
	ask(t, l, "a", func() (string, error) {
		l.mu.Lock()
		time.AfterFunc(5*time.Millisecond, l.mu.Unlock)
		return "now", nil
	}, "now", nil)
	if !l.mu.TryLock() {
		t.Fatal("it answered while the call was still marked as out")
	}
	l.mu.Unlock()
	ask(t, l, "a", now, "now", nil)
}

// What is stuck in one Looks takes nothing from another.
func TestTwoShareNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		one, other := New(quiet, time.Second, 1), New(quiet, time.Second, 1)
		release := make(chan struct{})
		ask(t, one, "a", hangs(release), "", ErrSlow)
		ask(t, one, "a", now, "", ErrStuck)
		ask(t, one, "b", now, "", ErrTooMany)
		ask(t, other, "a", now, "now", nil)
		ask(t, other, "b", now, "now", nil)
		close(release)
		synctest.Wait()
	})
}

// The context bounds many calls together, whether each is slow or almost so.
func TestTheContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := New(quiet, time.Second, 2)
		ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
		defer cancel()
		began, made := time.Now(), 0
		almost := func() (string, error) { made++; time.Sleep(900 * time.Millisecond); return "now", nil }
		for i, want := range []error{nil, context.DeadlineExceeded, context.DeadlineExceeded} {
			if _, err := Do(ctx, l, "a", almost); !errors.Is(err, want) {
				t.Errorf("call %d: %v, want %v", i, err, want)
			}
		}
		took := time.Since(began)
		synctest.Wait() // for what the last call wrote
		if took != 1500*time.Millisecond || made != 2 {
			t.Errorf("%d calls in %v, want 2 in the context's time", made, took)
		}
		// The one it gave up on is still out.
		ask(t, l, "a", now, "", ErrStuck)
		time.Sleep(time.Second)
		ask(t, l, "a", now, "now", nil)
	})
}

// Unanswered is true of Do's own word that it has no answer, and of nothing a
// call answers.
func TestUnanswered(t *testing.T) {
	is := func(what string, err, want error, unanswered bool) {
		t.Helper()
		if !errors.Is(err, want) || Unanswered(err) != unanswered || Unanswered(fmt.Errorf("look: %w", err)) != unanswered {
			t.Errorf("%s: %v, unanswered: %v; want %v, %v", what, err, Unanswered(err), want, unanswered)
		}
	}
	for _, err := range []error{ErrSlow, ErrStuck, ErrTooMany} {
		is("Do's own", err, err, true)
	}
	for _, err := range []error{nil, ErrPanicked, errNoAnswer, fs.ErrNotExist} {
		is("a call's", err, err, false)
	}
	synctest.Test(t, func(t *testing.T) {
		l := New(quiet, time.Hour, 1)
		over, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := Do(over, l, "a", func() (string, error) { return "", context.DeadlineExceeded })
		is("a call whose own time is up", err, context.DeadlineExceeded, false)
		_, err = Do(over, l, "a", func() (string, error) { <-over.Done(); return "", over.Err() })
		is("a call that goes by the same context", err, context.DeadlineExceeded, true)
		synctest.Wait()
		if got, err := Do(over, l, "a", now); got != "" || !Unanswered(err) {
			t.Errorf("once that is over: %q, %v", got, err)
		}
		canceled, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, cancel)
		_, err = Do(canceled, l, "a", func() (string, error) { time.Sleep(time.Minute); return "late", nil })
		is("a call given up on", err, context.Canceled, true)
		time.Sleep(time.Minute)

		// The answer is seen before the context's end: only one that worked
		// counts, as the other can have failed for that end.
		for _, fails := range []error{nil, fs.ErrPermission} {
			ends := &endsUnseen{Context: t.Context()}
			got, err := Do(ends, l, "a", func() (string, error) { ends.over = true; return "now", fails })
			if fails == nil && (got != "now" || err != nil) {
				t.Errorf("a call that answered: %q, %v", got, err)
			}
			if fails != nil {
				is("a call that fails as its context ends", err, context.Canceled, true)
			}
		}
	})
}

// endsUnseen is a context whose end nobody has been told of yet.
type endsUnseen struct {
	context.Context
	over bool
}

func (*endsUnseen) Done() <-chan struct{} { return nil }

func (c *endsUnseen) Err() error {
	if c.over {
		return context.Canceled
	}
	return nil
}

type parts struct{ list []string }

// A call that panics, or ends its goroutine, is an error, and leaves nothing
// marked as out. A panic is logged with where it was. Neither says what the
// call was about, or what the panic held, which can name anything.
func TestACallThatBreaks(t *testing.T) {
	const secret = "PLANTED"
	file := &fs.PathError{Op: "open", Path: secret, Err: fs.ErrNotExist}
	for _, tt := range []struct {
		name   string
		call   func() (string, error)
		panics bool
		want   string
	}{
		{"panics", func() (string, error) { panic(secret) }, true, "a string"},
		{"panics with an error", func() (string, error) { panic(file) }, true, "a *fs.PathError"},
		{"panics in the runtime", func() (string, error) { var p *parts; return p.list[0], nil }, true, "nil pointer"},
		{"panics with nil", func() (string, error) { panic(nil) }, true, "nil"},
		{"ends its goroutine", func() (string, error) { runtime.Goexit(); return "", nil }, false, "without an answer"},
	} {
		for _, late := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, late %v", tt.name, late), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					var log bytes.Buffer
					l := New(slog.New(slog.NewTextHandler(&log, nil)), time.Second, 1)
					got, err := Do(t.Context(), l, secret, func() (string, error) {
						if late {
							time.Sleep(time.Minute)
						}
						return tt.call()
					})
					switch {
					case got != "":
						t.Errorf("it answered %q", got)
					case late:
						if !errors.Is(err, ErrSlow) {
							t.Errorf("%v, want %v", err, ErrSlow)
						}
						time.Sleep(time.Minute)
					case err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), secret):
						t.Errorf("%v: want it to say %q, and nothing of what it held", err, tt.want)
					case errors.Is(err, ErrPanicked) != tt.panics || errors.Is(err, fs.ErrNotExist):
						t.Errorf("%v: taken for another error", err)
					}
					synctest.Wait()
					logged := log.String()
					if tt.panics && (!strings.Contains(logged, "level=ERROR") || !strings.Contains(logged, "TestACallThatBreaks") || !strings.Contains(logged, tt.want)) {
						t.Errorf("logged %q, want an error that says where, and %q", logged, tt.want)
					}
					if strings.Contains(logged, secret) || !tt.panics && logged != "" {
						t.Errorf("logged %q", logged)
					}
					ask(t, l, secret, now, "now", nil)
				})
			})
		}
	}
}

// A panic that comes back is logged once, and another place's for itself.
func TestAPanicAgainAndAgain(t *testing.T) {
	var log bytes.Buffer
	l := New(slog.New(slog.NewTextHandler(&log, nil)), time.Minute, 1)
	index := func(i int) (string, error) { return []string{}[i], nil }
	first := func() (string, error) { return index(1) }
	second := func() (string, error) { return index(2) }
	for range 3 {
		for _, call := range []func() (string, error){first, second} {
			if _, err := Do(t.Context(), l, "a", call); !errors.Is(err, ErrPanicked) {
				t.Errorf("%v, want %v", err, ErrPanicked)
			}
		}
	}
	if n := strings.Count(log.String(), "level=ERROR"); n != 2 {
		t.Errorf("logged %d times, want one for each way there:\n%s", n, log.String())
	}

	// Without a log it is an error all the same.
	if _, err := Do(t.Context(), New(nil, time.Minute, 1), "a", first); !errors.Is(err, ErrPanicked) {
		t.Errorf("without a log: %v, want %v", err, ErrPanicked)
	}
}
