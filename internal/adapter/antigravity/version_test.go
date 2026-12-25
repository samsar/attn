package antigravity

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/procutil"
)

// installed is an agy at path that is asked its version. Each time takes takes, and
// then says what its file held as it began, or fails with fails.
type installed struct {
	t    *testing.T
	a    *Adapter
	path string
	log  bytes.Buffer

	mu         sync.Mutex
	takes      time.Duration
	fails      error
	deaf       bool // to being killed
	asked, out int
	home       string // of the last one asked
}

// inInstall runs test with an agy that says 1.6.4, in time that passes only as the
// test waits.
func inInstall(t *testing.T, test func(t *testing.T, in *installed)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		in := &installed{t: t, path: filepath.Join(t.TempDir(), "agy")}
		in.holds("1.6.4")
		in.a = New(Config{Run: in.run, Log: slog.New(slog.NewTextHandler(&in.log, nil))})
		test(t, in)
		synctest.Wait()
	})
}

func (in *installed) holds(version string) {
	in.t.Helper()
	if err := os.WriteFile(in.path, []byte(version), 0o700); err != nil {
		in.t.Fatal(err)
	}
}

func (in *installed) run(ctx context.Context, c procutil.Cmd) ([]byte, error) {
	said, err := os.ReadFile(in.path)
	in.mu.Lock()
	in.asked, in.out, in.home = in.asked+1, in.out+1, c.Dir
	takes, fails, killed := in.takes, in.fails, ctx.Done()
	if in.deaf {
		killed = nil
	}
	if in.out > 1 {
		in.t.Error("two agys are asked at a time")
	}
	in.mu.Unlock()
	select {
	case <-time.After(takes):
	case <-killed:
		fails = ctx.Err()
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	in.out--
	return said, errors.Join(err, fails)
}

func (in *installed) will(takes time.Duration, fails error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.takes, in.fails = takes, fails
}

// left is how many are being asked, and whether the last one's home is there.
func (in *installed) left() (out int, err error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	_, err = os.Stat(in.home)
	return in.out, err
}

// times checks how often agy has been asked so far.
func (in *installed) times(when string, want int) {
	in.t.Helper()
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.asked != want {
		in.t.Errorf("%s: asked %d times, want %d", when, in.asked, want)
	}
}

// look checks what a look has, and how long it waited.
func (in *installed) look(when, want string, waits time.Duration) {
	in.t.Helper()
	began := time.Now()
	if got := in.a.versions.of(in.t.Context(), in.path); got != want || time.Since(began) != waits {
		in.t.Errorf("%s: a look has %q after %v, want %q after %v", when, got, time.Since(began), want, waits)
	}
}

// await checks what one that can wait has, and how long it did.
func (in *installed) await(at string, first when, want string, waits time.Duration) {
	in.t.Helper()
	began := time.Now()
	if got := in.a.versions.await(in.t.Context(), in.path, first); got != want || time.Since(began) != waits {
		in.t.Errorf("%s: %q after %v, want %q after %v", at, got, time.Since(began), want, waits)
	}
}

// An agy slow to say its version is asked once: a look waits a moment, and the next
// has it. One that can wait has it at once it is said, asking no second agy.
func TestAVersionThatIsSlow(t *testing.T) {
	inInstall(t, func(_ *testing.T, in *installed) {
		in.will(3*time.Second, nil)
		in.look("the first", "", versionWait)
		in.look("at once again", "", 0)
		in.await("one that can wait", atOnce, "1.6.4", time.Second)
		in.look("after that", "1.6.4", 0)
		in.times("in all", 1)
	})
	inInstall(t, func(t *testing.T, in *installed) {
		in.will(3*time.Second, nil)
		go in.await("the usage's question", ifDue, "1.6.4", 3*time.Second)
		time.Sleep(time.Second)
		in.look("a look meanwhile, for the rest of its time", "", versionWait-time.Second)
		time.Sleep(2 * time.Second)
		in.look("a look after that", "1.6.4", 0)
		in.times("in all", 1)
		in.will(versionWait+time.Second/2, nil)
		if got := New(Config{Run: in.run}).InstalledVersion(in.path); got != "1.6.4" {
			t.Errorf("a command, which can wait longer than a look, has %q", got)
		}
	})
}

// A try that ran out of time is made again soon, at your word at once, and the looks
// have what that brought. attn's own questions keep to the time between tries.
func TestAVersionOutOfTime(t *testing.T) {
	const tries = versionTimeout + versionDrain
	inInstall(t, func(_ *testing.T, in *installed) {
		in.will(tries, procutil.ErrTimeout)
		in.await("the first try", ifDue, "", tries)
		in.will(0, nil)
		time.Sleep(versionSoon - time.Nanosecond)
		in.look("before it is time", "", 0)
		in.await("the usage's question before it is time", ifDue, "", 0)
		in.times("so far", 1)
		time.Sleep(time.Nanosecond)
		in.await("then", ifDue, "1.6.4", 0)
		in.times("in all", 2)
	})
	inInstall(t, func(_ *testing.T, in *installed) {
		in.will(tries, procutil.ErrTimeout)
		in.await("the first try", ifDue, "", tries)
		in.await("at your word, out of time again", atOnce, "", tries)
		in.will(3*time.Second, nil)
		in.await("at your word", atOnce, "1.6.4", 3*time.Second)
		in.look("a look then", "1.6.4", 0)
		in.times("in all", 3)
	})
	inInstall(t, func(_ *testing.T, in *installed) {
		in.will(tries, procutil.ErrTimeout)
		for i := range 3 {
			in.await("at your word, in vain", atOnce, "", tries)
			in.times("at your word, in vain", i+1)
		}
		time.Sleep(versionSoon - time.Nanosecond)
		in.look("before it is time, put off by none of yours", "", 0)
		in.times("before it is time", 3)
		time.Sleep(time.Nanosecond)
		in.look("then", "", 0)
		synctest.Wait()
		in.times("then", 4)
	})
	inInstall(t, func(t *testing.T, in *installed) {
		in.will(time.Hour, nil)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		began := time.Now()
		if got := in.a.versions.await(ctx, in.path, atOnce); got != "" || time.Since(began) != time.Second {
			t.Errorf("as attn stops: %q after %v", got, time.Since(began))
		}
	})
}

// A file that is another each time is asked twice at most: nobody waits for ever, nor
// has the version of one that is gone.
func TestAVersionOfAFileThatKeepsChanging(t *testing.T) {
	inInstall(t, func(t *testing.T, in *installed) {
		in.will(5*time.Second, nil)
		done := make(chan struct{})
		go func() {
			for i := 0; ; i++ {
				select {
				case <-done:
					return
				case <-time.After(time.Second):
					in.holds("1.10." + strings.Repeat("1", i+1))
				}
			}
		}()
		in.await("at your word", atOnce, "", 10*time.Second)
		synctest.Wait()
		in.times("at your word", 2)
		close(done)
		if !in.a.versions.retries() {
			t.Error("the last one, which was never asked, counts as one that failed")
		}
	})
}

// Whether an agy whose version isn't known is asked again soon, which is why attn says
// nothing yet: not once it says none, nor where there is none any more.
func TestAnAgyThatIsAskedAgainSoon(t *testing.T) {
	inInstall(t, func(t *testing.T, in *installed) {
		soon := func(when string, want bool) {
			t.Helper()
			if got := in.a.versions.retries(); got != want {
				t.Errorf("%s: %t, want %t", when, got, want)
			}
		}
		in.will(0, procutil.ErrTimeout)
		in.await("out of time", ifDue, "", 0)
		soon("out of time", true)
		in.will(0, &procutil.ExitError{Code: 1})
		in.await("failing", atOnce, "", 0)
		soon("failing", false)
		in.holds("1.10.0")
		in.will(0, procutil.ErrTimeout)
		in.await("another, out of time", ifDue, "", 0)
		soon("another, out of time", true)
		if err := os.Remove(in.path); err != nil {
			t.Fatal(err)
		}
		in.await("gone", ifDue, "", 0)
		soon("gone", false)
	})
}

// A command such as attn doctor waits for commandWait alone, and an agy that takes
// longer is gone by then, with its folder. One that can't be killed costs a moment more.
func TestAVersionForACommand(t *testing.T) {
	for _, tt := range []struct {
		takes, waits time.Duration
		deaf         bool
		want         string
	}{
		{commandWait - time.Nanosecond, commandWait - time.Nanosecond, false, "1.6.4"},
		{10 * time.Second, commandWait, false, ""},
		{time.Hour, commandWait, false, ""},
		{time.Hour, commandWait + versionEnds, true, ""},
	} {
		inInstall(t, func(t *testing.T, in *installed) {
			in.will(tt.takes, nil)
			in.deaf = tt.deaf
			began := time.Now()
			if got := in.a.InstalledVersion(in.path); got != tt.want || time.Since(began) != tt.waits {
				t.Errorf("one that takes %v: %q after %v, want %q after %v", tt.takes, got, time.Since(began), tt.want, tt.waits)
			}
			if out, err := in.left(); !tt.deaf && (out != 0 || !errors.Is(err, fs.ErrNotExist)) {
				t.Errorf("one that takes %v: %d are asked still, in a home: %v", tt.takes, out, err)
			}
			if tt.deaf {
				time.Sleep(tt.takes)
			}
		})
	}
}

// As the node that asks stops, so does the agy it asked, whose folder goes. That says
// nothing of the agy: it isn't logged, and the next to ask is asked anew.
func TestAVersionAsAttnStops(t *testing.T) {
	for name, asks := range map[string]func(ctx context.Context, in *installed) string{
		"a look": func(ctx context.Context, in *installed) string { return in.a.versions.of(ctx, in.path) },
		"the usage's question": func(ctx context.Context, in *installed) string {
			return in.a.versions.await(ctx, in.path, ifDue)
		},
	} {
		t.Run(name, func(t *testing.T) {
			inInstall(t, func(t *testing.T, in *installed) {
				in.will(10*time.Second, nil)
				ctx, stop := context.WithCancel(t.Context())
				got := make(chan string)
				go func() { got <- asks(ctx, in) }()
				time.Sleep(time.Second)
				if out, err := in.left(); out != 1 || err != nil {
					t.Fatalf("%d are asked, in a home: %v", out, err)
				}
				stop()
				synctest.Wait()
				if out, err := in.left(); out != 0 || !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("once it stops %d are asked, in a home: %v", out, err)
				}
				if log := in.log.String(); log != "" {
					t.Errorf("it is logged:\n%s", log)
				}
				if version := <-got; version != "" {
					t.Errorf("it has %q", version)
				}
				in.will(time.Second, nil)
				in.look("the next look", "1.6.4", time.Second)
			})
		})
	}
}

// One that fails by itself, or says no version, is asked every versionRetry at most,
// however many looks there are, but at your word.
func TestAVersionItDoesntSay(t *testing.T) {
	for _, tt := range []struct {
		name, says string
		fails      error
	}{
		{"it fails", "1.6.4", &procutil.ExitError{Code: 1}},
		{"it says no version", "who knows", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inInstall(t, func(_ *testing.T, in *installed) {
				in.holds(tt.says)
				in.will(time.Second, tt.fails)
				in.look("the first", "", time.Second)
				for began := time.Now(); time.Since(began) < versionRetry; time.Sleep(2 * time.Second) {
					in.look("soon after", "", 0)
					in.await("the usage's question soon after", ifDue, "", 0)
				}
				in.times("within its time", 1)
				in.look("after it", "", time.Second)
				in.times("after it", 2)
				in.await("at your word", atOnce, "", time.Second)
				in.times("at your word", 3)
			})
		})
	}
}

// A file that takes another's place as that one is asked is asked itself, once the
// other has ended, whose version is nobody's.
func TestAVersionOfAFileReplacedMeanwhile(t *testing.T) {
	for _, first := range []when{ifDue, atOnce} {
		inInstall(t, func(t *testing.T, in *installed) {
			in.will(5*time.Second, nil)
			in.look("the first", "", versionWait)
			in.holds("1.10.0")
			in.look("another file", "", 0)
			time.Sleep(3*time.Second + time.Millisecond)
			if got := in.a.versions.last.version; got != "" {
				t.Errorf("the version of the one before is taken for its own: %q", got)
			}
			in.await("another file", first, "1.10.0", 5*time.Second)
			in.look("then", "1.10.0", 0)
			in.times("in all", 2)
		})
	}
}
