package antigravity

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/shellenv"
)

// planted is what agy's answers and its file hold that attn may say and log nowhere.
const planted = "PLANTED"

// says is an answer of agy login --status, and how long it takes: never for one below 0.
type says struct {
	out   string
	code  int
	takes time.Duration
	left  bool // it leaves a process that holds its output open
}

const quick = 200 * time.Millisecond

var (
	saysIn     = says{out: "Signed in as " + planted + "@example.com (Google OAuth).\n", takes: quick}
	saysOut    = says{out: "Error: not signed in; run 'agy login' to sign in\n", code: 1, takes: quick}
	saysCant   = says{out: "Error: could not verify saved credentials: " + planted + ": no route to host\n", code: 1, takes: quick}
	saysOdd    = says{out: "Error: go to https://example.com/" + planted + " and enter " + planted + "\n", code: 1, takes: quick}
	saysLate   = says{out: saysOut.out, code: 1, takes: 5200 * time.Millisecond}
	saysOddly  = says{out: saysOdd.out, code: 1, takes: 5200 * time.Millisecond}
	saysSilent = says{out: saysCant.out, code: 1, takes: 10200 * time.Millisecond}
	saysNever  = says{takes: -1}
)

// host is a made-up host with an agy on it, which says plain where it looks for its
// sign-in by itself, and file where it is told to look in the file.
type host struct {
	t           *testing.T
	home, work  string // the user's, and attn's folder
	bus         string // the address of its session bus, "" for one it doesn't name
	unnoted     bool   // attn is to write no note of asking it, and to leave one from planted
	planted     time.Time
	plain, file says
	during      func() // what happens as agy looks by itself
	stat        func(string) (fs.FileInfo, error)
	a           *Adapter
	log         bytes.Buffer

	mu     sync.Mutex
	asked  []string
	envs   [][]string
	plains []time.Time // when it was asked to look by itself
}

// inHost runs test in a bubble, whose clock is made up, on a host with a session bus and a
// sign-in file of size bytes, or without one below 0.
func inHost(t *testing.T, size int, test func(t *testing.T, h *host)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		h := &host{t: t, home: t.TempDir(), work: t.TempDir(), bus: "unix:path=/run/user/1000/bus", plain: saysOut, file: saysOut, during: func() {}}
		h.inUserBus(nil)
		h.restart()
		h.signInFile(size)
		test(t, h)
		if strings.Contains(h.log.String(), planted) {
			t.Errorf("the log has what agy said: %s", h.log.String())
		}
	})
}

// restart has another node run agy from here on, set up by more.
func (h *host) restart(more ...func(*Config)) {
	h.a = onHost(h.home, append([]func(*Config){func(c *Config) {
		c.Bin, c.Run, c.WorkDir, c.Log = "/opt/agy", h.run, h.work, slog.New(slog.NewTextHandler(&h.log, nil))
		c.Stat = func(path string) (fs.FileInfo, error) { return h.stat(path) }
	}}, more...)...)
}

func (h *host) note() string { return filepath.Join(h.work, keyringNote) }

// noteStands checks that attn's note is as it was planted, or that there is none.
func (h *host) noteStands() {
	h.t.Helper()
	info, err := os.Stat(h.note())
	if h.planted.IsZero() && errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil || !info.ModTime().Equal(h.planted) {
		h.t.Errorf("attn's note isn't as it was: %v", err)
	}
}

func (h *host) path(name string) string { return filepath.Join(h.home, homeName, stateDir, name) }

// signInFile has the sign-in file be of size bytes, and gone below 0. Nobody may read it.
func (h *host) signInFile(size int) {
	h.t.Helper()
	err := os.RemoveAll(h.path(signInFile))
	if size >= 0 {
		err = errors.Join(err, os.MkdirAll(h.path(""), 0o700), os.WriteFile(h.path(signInFile), []byte(strings.Repeat(planted, size)[:size]), 0o000))
	}
	if err != nil {
		h.t.Fatal(err)
	}
}

// mark has agy note, so long ago, that its keyring didn't answer.
func (h *host) mark(ago time.Duration) {
	h.t.Helper()
	path, at := h.path(keyringMark), time.Now().Add(-ago)
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, nil, 0o600), os.Chtimes(path, at, at)); err != nil {
		h.t.Fatal(err)
	}
}

func (h *host) env(more ...string) []string {
	env := []string{"HOME=" + h.home, "PATH=/bin"}
	if h.bus != "" {
		env = append(env, "DBUS_SESSION_BUS_ADDRESS="+h.bus)
	}
	return append(env, more...)
}

// run is the made-up agy, which notes that its keyring didn't answer, as agy does.
func (h *host) run(ctx context.Context, c procutil.Cmd) ([]byte, error) {
	name, answer := "plain", h.plain
	if shellenv.Value(c.Env, signInVariable) == "1" {
		name, answer = "file", h.file
	}
	h.mu.Lock()
	h.asked, h.envs = append(h.asked, name), append(h.envs, c.Env)
	if name == "plain" {
		h.plains = append(h.plains, time.Now())
	}
	h.mu.Unlock()
	if got := c.Path + " " + strings.Join(c.Args, " "); got != "/opt/agy login --status" || c.Dir != h.work || !c.Joined {
		h.t.Errorf("attn ran %q in %q, joined %t", got, c.Dir, c.Joined)
	}
	if name == "plain" {
		if h.unnoted {
			h.noteStands()
		} else if info, err := os.Stat(h.note()); err != nil || time.Since(info.ModTime()).Abs() >= signInWait {
			h.t.Errorf("agy is asked with no note of it from now: %v", err)
		}
		h.during()
	}
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	var done <-chan time.Time
	if answer.takes >= 0 {
		done = time.After(answer.takes)
	}
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("interrupted: %w", ctx.Err())
	case <-done:
	}
	if name == "plain" && (answer == saysLate || answer == saysOddly) {
		h.mark(0)
	}
	if answer.code != 0 {
		return nil, &procutil.ExitError{Code: answer.code, Stdout: []byte(answer.out)}
	}
	if answer.left {
		return []byte(answer.out), fmt.Errorf("%w for 1s", procutil.ErrOutputLeftOpen)
	}
	return []byte(answer.out), nil
}

// ask is what a check says, in a word or why there is none, and which ways it asked.
func (h *host) ask(ctx context.Context, why harness.Reason) (said, asked string) {
	h.t.Helper()
	h.mu.Lock()
	h.asked = nil
	h.mu.Unlock()
	said = h.word(h.a.Auth(ctx, h.env(), why))
	h.mu.Lock()
	defer h.mu.Unlock()
	return said, strings.Join(h.asked, " ")
}

func (h *host) word(auth harness.Auth, err error) string {
	h.t.Helper()
	switch {
	case err != nil:
		var none *harness.NoAnswer
		if !errors.As(err, &none) || auth != (harness.Auth{}) {
			h.t.Errorf("no NoAnswer: %+v, %v", auth, err)
		}
		if strings.Contains(err.Error(), planted) || strings.Contains(harness.WhyUnknown(err), planted) {
			h.t.Errorf("it has what agy said: %v", err)
		}
		return "unknown: " + harness.WhyUnknown(err)
	case auth == harness.Auth{SignedIn: true}:
		return "in"
	case auth != (harness.Auth{}):
		h.t.Errorf("it says more than whether: %+v", auth)
	}
	return "out"
}

// goes is where an agy that attn starts now looks for its sign-in.
func (h *host) goes(more ...string) string { return wayIn(h.a.Complete(h.env(more...))) }

func wayIn(env []string) string {
	i := slices.IndexFunc(env, func(kv string) bool { return strings.HasPrefix(kv, signInVariable+"=") })
	if i < 0 {
		return "plain"
	}
	return strings.TrimPrefix(env[i], signInVariable+"=")
}

const (
	unsure   = "unknown: agy has a sign-in but couldn't check it, as when it can't reach Google"
	noBus    = "unknown: agy may not reach the keyring from here, as DBUS_SESSION_BUS_ADDRESS names no bus"
	lost     = "unknown: the keyring there didn't answer agy"
	slow     = "unknown: agy login --status didn't answer in time"
	tooLate  = "unknown: there was no time left to ask agy"
	odd      = "unknown: agy login --status gave an answer attn doesn't know (exit status 1)"
	fileSize = 596
)

// agy is asked both ways, first where a sign-in is likelier, and signed out only where
// both say so. What an agy that attn starts then does goes by what was found.
func TestAuth(t *testing.T) {
	for _, tt := range []struct {
		name        string
		size        int
		plain, file says
		want, asked string
		goes        string
		took        time.Duration
	}{
		{"in the file", fileSize, saysOut, saysIn, "in", "file", "1", quick},
		{"in the keyring, no file", -1, saysIn, saysOut, "in", "plain", "plain", quick},
		{"in the keyring, a file that is no longer good", fileSize, saysIn, saysOut, "in", "file plain", "plain", 2 * quick},
		{"in the keyring, an empty file", 0, saysIn, saysOut, "in", "plain", "plain", quick},
		{"in a file elsewhere", -1, saysOut, saysIn, "in", "plain file", "1", 2 * quick},
		{"nowhere", -1, saysOut, saysOut, "out", "plain file", "plain", 2 * quick},
		{"nowhere, and a file", fileSize, saysOut, saysOut, "out", "file plain", "1", 2 * quick},

		{"in the file, no network", fileSize, saysOut, saysCant, unsure, "file", "1", quick},
		{"in the file, a silent network", fileSize, saysOut, saysSilent, unsure, "file", "1", saysSilent.takes},
		{"in the keyring, no network", -1, saysCant, saysOut, unsure, "plain", "plain", quick},

		{"in the file, a keyring that hangs", fileSize, saysLate, saysIn, "in", "file", "1", quick},
		{"a keyring that hangs, no file", -1, saysLate, saysOut, lost, "plain file", "plain", saysLate.takes + quick},
		{"a keyring that hangs, a file elsewhere", -1, saysLate, saysIn, "in", "plain file", "1", saysLate.takes + quick},
		{"as slow as one, with no note of agy's", -1, says{out: saysOut.out, code: 1, takes: keyringSlow}, saysOut, lost, "plain file", "plain", keyringSlow + quick},
		{"not as slow", -1, says{out: saysOut.out, code: 1, takes: keyringSlow - 1}, saysOut, "out", "plain file", "plain", keyringSlow - 1 + quick},
		{"no answer", -1, saysNever, saysIn, slow, "plain", "plain", signInWait},

		{"words attn doesn't know, by the file", fileSize, saysOut, saysOdd, odd, "file plain", "1", 2 * quick},
		{"words attn doesn't know, by itself", -1, saysOdd, saysOut, odd, "plain file", "plain", 2 * quick},
		{"signed in, by an exit status that fails", -1, says{out: saysIn.out, code: 1}, saysOut, odd, "plain file", "plain", quick},
		{"signed out, by one that doesn't", -1, says{out: saysOut.out}, saysOut, "unknown: agy login --status gave an answer attn doesn't know (exit status 0)", "plain file", "plain", quick},
		{"signed in, its output left open", -1, says{out: saysIn.out, left: true}, saysOut, "in", "plain", "plain", 0},
		{"in the file, its output left open", fileSize, saysOut, says{out: saysIn.out, left: true}, "in", "file", "1", 0},
		{"after a line of another kind", -1, says{out: "A new version is out.\r\n" + saysIn.out}, saysOut, "in", "plain", "plain", 0},
	} {
		inHost(t, tt.size, func(t *testing.T, h *host) {
			h.plain, h.file = tt.plain, tt.file
			began := time.Now()
			said, asked := h.ask(t.Context(), harness.AskedFor)
			if took := time.Since(began); said != tt.want || asked != tt.asked || took != tt.took {
				t.Errorf("%s: %q, asking %q in %s, want %q, asking %q in %s", tt.name, said, asked, took, tt.want, tt.asked, tt.took)
			}
			if got := h.goes(); got != tt.goes {
				t.Errorf("%s: an agy goes %q, want %q", tt.name, got, tt.goes)
			}
		})
	}
}

// Whatever agy says, each way, and whatever it has noted of its keyring, it is signed out
// only where both ways say so, neither having taken as long as a keyring that hangs, and
// no such note is fresh. Nothing of what it said is told or logged.
func TestSignedOutOnlyWhereBothSayIt(t *testing.T) {
	fresh, old, none := 10*time.Minute, 48*time.Hour, time.Duration(-1)
	all := map[string]says{"in": saysIn, "out": saysOut, "offline": saysCant, "odd": saysOdd, "late": saysLate, "late, odd": saysOddly, "silent": saysSilent, "never": saysNever}
	outs := 0
	for plainly, plain := range all {
		for byFile, file := range all {
			for _, size := range []int{-1, 0, fileSize} {
				for _, marked := range []time.Duration{none, fresh, old} {
					inHost(t, size, func(t *testing.T, h *host) {
						h.plain, h.file = plain, file
						if marked != none {
							h.mark(marked)
						}
						said, _ := h.ask(t.Context(), harness.AskedFor)
						out := plain == saysOut && (file == saysOut || file == saysLate) && marked != fresh
						if (said == "out") != out {
							t.Errorf("%s by itself, %s by a file of %d, marked %s ago: %q", plainly, byFile, size, marked, said)
						}
						if in := plain == saysIn || file == saysIn; said == "in" && !in {
							t.Errorf("%s by itself, %s by a file of %d: %q", plainly, byFile, size, said)
						}
						if out {
							outs++
						}
					})
				}
			}
		}
	}
	if outs != 12 {
		t.Errorf("signed out %d times", outs)
	}
}

// agy's own note that its keyring didn't answer counts for as long as agy goes by it, and
// not for good: one it has left there would keep attn from ever saying signed out.
func TestAgysNoteOnItsKeyring(t *testing.T) {
	for _, tt := range []struct {
		name string
		note func(h *host)
		want string
	}{
		{"none", func(*host) {}, "out"},
		{"one of just now", func(h *host) { h.mark(0) }, lost},
		{"one of an hour ago", func(h *host) { h.mark(time.Hour) }, lost},
		{"one from after now", func(h *host) { h.mark(-24 * time.Hour) }, lost},
		{"an old one", func(h *host) { h.mark(markCounts) }, "out"},
		{"one of months ago", func(h *host) { h.mark(2000 * time.Hour) }, "out"},
		{"one that can't be looked at", func(h *host) {
			h.stat = func(path string) (fs.FileInfo, error) {
				if path == h.path(keyringMark) {
					return nil, &fs.PathError{Op: "stat", Path: path, Err: fs.ErrPermission}
				}
				return os.Stat(path)
			}
		}, lost},
	} {
		inHost(t, -1, func(t *testing.T, h *host) {
			tt.note(h)
			if said, asked := h.ask(t.Context(), harness.AskedFor); said != tt.want || asked != "plain file" {
				t.Errorf("%s: %q, asking %q, want %q", tt.name, said, asked, tt.want)
			}
		})
	}
}

// Where the time runs short, what fits in it is asked, and the rest can't be told.
func TestAuthInLittleTime(t *testing.T) {
	for _, tt := range []struct {
		name        string
		within      time.Duration
		plain, file says
		want, asked string
	}{
		{"for none", 900 * time.Millisecond, saysOut, saysOut, tooLate, ""},
		{"for one", 1100 * time.Millisecond, saysOut, saysOut, tooLate, "plain"},
		{"for both", 3 * time.Second, saysOut, saysOut, "out", "plain file"},
		{"less than a keyring takes", 4 * time.Second, saysLate, saysIn, slow, "plain"},
	} {
		inHost(t, -1, func(t *testing.T, h *host) {
			h.plain, h.file = tt.plain, tt.file
			ctx, cancel := context.WithTimeout(t.Context(), tt.within)
			defer cancel()
			if said, asked := h.ask(ctx, harness.AskedFor); said != tt.want || asked != tt.asked {
				t.Errorf("%s: %q, asking %q, want %q, asking %q", tt.name, said, asked, tt.want, tt.asked)
			}
		})
	}
}

// Each time a keyring doesn't answer has every agy on the host pass over it for an hour. So
// attn by itself leaves it for 6 hours, however agy came not to answer, whatever becomes of
// agy's own note, and however often attn starts anew, its first question then being one
// asked for too. The file it asks all the while.
func TestAKeyringThatHangsRests(t *testing.T) {
	for name, plain := range map[string]says{"it hangs": saysLate, "it hangs, in words attn doesn't know": saysOddly, "agy hangs": saysNever} {
		for _, restarts := range []bool{false, true} {
			for _, forgets := range []bool{false, true} {
				inHost(t, -1, func(t *testing.T, h *host) {
					h.plain = plain
					checks := 0
					for began := time.Now(); time.Since(began) < 24*time.Hour; time.Sleep(10 * time.Minute) {
						why := harness.Routine
						if restarts && checks%3 == 0 {
							h.restart()
						}
						if checks == 0 || restarts && checks%3 == 0 {
							why = harness.AskedFor
						}
						if forgets {
							if err := os.RemoveAll(h.path(keyringMark)); err != nil {
								t.Fatal(err)
							}
						}
						if said, _ := h.ask(t.Context(), why); !strings.HasPrefix(said, "unknown: ") {
							t.Fatalf("%s: %q", name, said)
						}
						checks++
					}
					if len(h.plains) != 4 || checks < 100 {
						t.Errorf("%s, restarts %t, agy's note gone %t: asked %d times in %d checks", name, restarts, forgets, len(h.plains), checks)
					}
					for i := range h.plains[1:] {
						if after := h.plains[i+1].Sub(h.plains[i]); after < keyringRest {
							t.Errorf("%s: asked again after %s", name, after)
						}
					}
				})
			}
		}
	}
}

// A check in a process of its own, as a doctor's, asks a keyring that rests at once. The
// node's own never does, nor after a sign-in: that can be another harness's, and one of
// agy's goes into the file. One that answers again is asked as usual, and one that hangs
// since rests anew.
func TestAKeyringThatRestsIsAskedForYou(t *testing.T) {
	inHost(t, -1, func(t *testing.T, h *host) {
		look := func(when string, why harness.Reason, want, wantAsked string) {
			t.Helper()
			if said, asked := h.ask(t.Context(), why); said != want || asked != wantAsked {
				t.Errorf("%s: %q, asking %q, want %q, asking %q", when, said, asked, want, wantAsked)
			}
		}
		h.plain = saysLate
		look("at first", harness.AskedFor, lost, "plain file")
		time.Sleep(signInWait)
		look("soon after", harness.Routine, lost, "file")
		h.a.Forget()
		look("a sign-in has ended, whichever harness's", harness.AskedFor, lost, "file")

		doctor := func() string {
			h.asked = nil
			return h.word(signInOn("linux").Check(t.Context(), harness.Asking{Run: h.run, Path: "/opt/agy", Env: h.env(), Dir: h.work}))
		}
		time.Sleep(5 * time.Hour)
		if said := doctor(); said != lost || !slices.Equal(h.asked, []string{"plain", "file"}) {
			t.Errorf("a doctor: %q, asking %q", said, h.asked)
		}
		time.Sleep(5 * time.Hour)
		look("less than 6 hours after the doctor's", harness.Routine, lost, "file")

		h.plain = saysIn
		if said := doctor(); said != "in" {
			t.Errorf("a doctor, once it answers: %q", said)
		}
		look("it answers again", harness.Routine, "in", "plain")
		if _, err := os.Stat(h.note()); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("attn's note once it has answered: %v", err)
		}

		h.plain, h.file = saysLate, saysIn
		h.signInFile(fileSize)
		look("signed in to the file", harness.Routine, "in", "file")
	})
}

// A check that starts as another asks a keyring, as a node's while a doctor's runs, or soon
// after one that a node was stopped at, asks it too: nothing says yet that it doesn't
// answer. It leaves the time of the first as it is, so that however many there are, none
// asks later than signInWait after the first until the 6 hours are over.
func TestAKeyringThatIsAskedNow(t *testing.T) {
	for _, tt := range []struct {
		name  string
		plain says
		want  string
	}{
		{"signed in to it", saysIn, "in"},
		{"signed out", saysOut, "out"},
	} {
		inHost(t, -1, func(t *testing.T, h *host) {
			h.plain = tt.plain
			var both sync.WaitGroup
			both.Go(func() {
				q := harness.Asking{Run: h.run, Path: "/opt/agy", Env: h.env(), Dir: h.work}
				if said := h.word(signInOn("linux").Check(t.Context(), q)); said != tt.want {
					t.Errorf("%s, a doctor: %q", tt.name, said)
				}
			})
			time.Sleep(quick / 4)
			if said, _ := h.ask(t.Context(), harness.AskedFor); said != tt.want {
				t.Errorf("%s, a node beside a doctor: %q", tt.name, said)
			}
			both.Wait()
			if len(h.plains) != 2 {
				t.Errorf("%s: asked at %v, want by both", tt.name, h.plains)
			}
			if _, err := os.Stat(h.note()); !errors.Is(err, fs.ErrNotExist) || strings.Contains(h.log.String(), "WARN") {
				t.Errorf("%s: attn's note since: %v, logging %s", tt.name, err, h.log.String())
			}
		})
	}

	for _, lives := range []time.Duration{3 * time.Second, time.Minute} { // each node, at most
		inHost(t, -1, func(t *testing.T, h *host) {
			h.plain = saysLate
			began := time.Now()
			for time.Since(began) < keyringRest+time.Hour {
				ctx, stop := context.WithTimeout(t.Context(), lives)
				h.ask(ctx, harness.AskedFor)
				stop()
				h.restart()
				if time.Since(began) < 5*time.Minute {
					time.Sleep(time.Second)
				} else {
					time.Sleep(10 * time.Minute)
				}
			}
			again := slices.IndexFunc(h.plains, func(at time.Time) bool { return at.Sub(began) >= signInWait })
			if again < 2 || h.plains[again].Sub(began) < keyringRest {
				t.Errorf("nodes of %s: asked at %v, want none from %s after the first to %s", lives, h.plains, signInWait, keyringRest)
			}
		})
	}
}

// A note from after now is of a clock since set back. However close it is, it isn't of a
// question asked now, and it counts from when it is seen.
func TestANoteFromAfterNow(t *testing.T) {
	for _, ahead := range []time.Duration{time.Second, signInWait, 1000 * time.Hour} {
		inHost(t, -1, func(t *testing.T, h *host) {
			h.plain = saysLate
			began, at := time.Now(), time.Now().Add(ahead)
			if err := errors.Join(os.WriteFile(h.note(), nil, 0o600), os.Chtimes(h.note(), at, at)); err != nil {
				t.Fatal(err)
			}
			for time.Since(began) < keyringRest+time.Hour {
				h.ask(t.Context(), harness.AskedFor)
				h.restart()
				if time.Since(began) < 5*time.Minute {
					time.Sleep(time.Second)
				} else {
					time.Sleep(10 * time.Minute)
				}
			}
			if len(h.plains) == 0 || h.plains[0].Sub(began) < keyringRest-signInWait {
				t.Errorf("%s ahead: asked at %v, want nothing for %s", ahead, h.plains, keyringRest)
			}
		})
	}
}

// inUserBus has a look at the user's session bus, where systemd puts it, say there.
func (h *host) inUserBus(there error) {
	h.stat = func(path string) (fs.FileInfo, error) {
		if path != fmt.Sprintf("/run/user/%d/bus", os.Getuid()) {
			return os.Stat(path)
		}
		if there != nil {
			return nil, &fs.PathError{Op: "stat", Path: path, Err: there}
		}
		return os.Stat(h.work)
	}
}

// Where the environment names no session bus, as over some ssh, though the user has one,
// agy may not reach a keyring that the node's does. Asked all the same it would say "not
// signed in", so attn doesn't ask, and says why. A user with no bus has hardly a keyring,
// as in many containers: there "not signed in" is an answer, but a node rests by its note there
// too. A doctor that names no bus neither writes that nor removes it.
func TestAuthWithNoSessionBusNamed(t *testing.T) {
	type answer struct{ want, asked string }
	for _, tt := range []struct {
		name  string
		there error // what a look at the user's bus says
		file  says
		says  answer
		rests answer // a node's, with a note of an hour ago
	}{
		{"one there", nil, saysOut, answer{noBus, "file"}, answer{noBus, "file"}},
		{"one there, signed in to the file", nil, saysIn, answer{"in", "file"}, answer{"in", "file"}},
		{"one that can't be looked at", fs.ErrPermission, saysOut, answer{noBus, "file"}, answer{noBus, "file"}},
		{"none", fs.ErrNotExist, saysOut, answer{"out", "plain file"}, answer{lost, "file"}},
		{"none, signed in to the file", fs.ErrNotExist, saysIn, answer{"in", "plain file"}, answer{"in", "file"}},
	} {
		for i, bus := range []string{"", "", "disabled:", "disabled:"} {
			noted := i%2 == 1
			inHost(t, -1, func(t *testing.T, h *host) {
				h.bus, h.file = bus, tt.file
				h.inUserBus(tt.there)
				node := tt.says
				if noted {
					node = tt.rests
					h.planted = time.Now().Add(-time.Hour)
					if err := errors.Join(os.WriteFile(h.note(), nil, 0o600), os.Chtimes(h.note(), h.planted, h.planted)); err != nil {
						t.Fatal(err)
					}
				}
				check := func(who string, want answer, check func() (harness.Auth, error)) {
					t.Helper()
					h.asked = nil
					if said := h.word(check()); said != want.want || strings.Join(h.asked, " ") != want.asked {
						t.Errorf("%s, by %q, noted %t, %s: %q, asking %q, want %q, asking %q", tt.name, bus, noted, who, said, h.asked, want.want, want.asked)
					}
					h.noteStands()
				}
				q := harness.Asking{Run: h.run, Path: "/opt/agy", Env: h.env(), Dir: h.work}
				for range 2 {
					check("a node", node, func() (harness.Auth, error) { return h.a.Auth(t.Context(), h.env(), harness.Routine) })
				}
				h.unnoted = true
				check("a doctor", tt.says, func() (harness.Auth, error) { return h.a.signIn.check(t.Context(), q, true) })
			})
		}
	}
}

// A keyring that hangs though attn finds no bus to it rests as any other does, for a node.
func TestAKeyringThatHangsWithNoBusFound(t *testing.T) {
	for _, tt := range []struct {
		name, bus string
		there     error // what a look at the user's bus says
		asks      int   // in a day
	}{
		{"none named, none there", "", fs.ErrNotExist, 4},
		{"none named, one there", "", nil, 0},
		{"another kind, none there", "tcp:host=localhost,port=12434", fs.ErrNotExist, 4},
		{"another kind, one there", "tcp:host=localhost,port=12434", nil, 0},
		{"one to be started", "autolaunch:", fs.ErrNotExist, 4},
	} {
		for name, plain := range map[string]says{"it hangs": saysLate, "agy hangs": saysNever} {
			inHost(t, -1, func(t *testing.T, h *host) {
				h.bus, h.plain = tt.bus, plain
				h.inUserBus(tt.there)
				checks := 0
				for began := time.Now(); time.Since(began) < 24*time.Hour; time.Sleep(10 * time.Minute) {
					if checks%3 == 0 {
						h.restart()
					}
					if said, _ := h.ask(t.Context(), harness.AskedFor); !strings.HasPrefix(said, "unknown: ") {
						t.Fatalf("%s, %s: %q", tt.name, name, said)
					}
					checks++
				}
				if len(h.plains) != tt.asks {
					t.Errorf("%s, %s: asked %d times in %d checks of a day, want %d", tt.name, name, len(h.plains), checks, tt.asks)
				}
			})
		}
	}
}

// attn's own note is what keeps a node that starts anew from asking, so without one it
// asks nothing of the keyring, and one from after now counts from now. The file is asked
// all the same.
func TestAttnsNoteOnTheKeyring(t *testing.T) {
	inHost(t, -1, func(t *testing.T, h *host) {
		h.file = saysIn
		h.stat = func(path string) (fs.FileInfo, error) {
			if path == h.note() {
				return nil, &fs.PathError{Op: "stat", Path: path, Err: fs.ErrPermission}
			}
			return os.Stat(path)
		}
		if said, asked := h.ask(t.Context(), harness.AskedFor); said != "in" || asked != "file" {
			t.Errorf("it can't be looked at: %q, asking %q", said, asked)
		}
		h.file = saysOut
		if said, asked := h.ask(t.Context(), harness.AskedFor); said != "unknown: attn can't look at its note of asking agy: permission denied" || asked != "file" {
			t.Errorf("it can't be looked at: %q, asking %q", said, asked)
		}
		q := harness.Asking{Run: h.run, Path: "/opt/agy", Env: h.env(), Dir: h.work}
		h.plain = saysIn
		if said := h.word(h.a.signIn.check(t.Context(), q, true)); said != "in" {
			t.Errorf("it can't be looked at, a doctor: %q", said)
		}
		h.stat, h.plain = os.Stat, saysOut

		ahead := time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC)
		if err := errors.Join(os.WriteFile(h.note(), nil, 0o600), os.Chtimes(h.note(), ahead, ahead)); err != nil {
			t.Fatal(err)
		}
		if said, asked := h.ask(t.Context(), harness.Routine); said != lost || asked != "file" {
			t.Errorf("it is from after now: %q, asking %q", said, asked)
		}
		if info, err := os.Stat(h.note()); err != nil || !info.ModTime().Before(ahead) {
			t.Errorf("it isn't written anew: %v", err)
		}
		// A full disk still has room for a file with nothing in it, and would leave one that
		// can't be written, which reads as a question asked.
		if err := os.Remove(h.note()); err != nil {
			t.Fatal(err)
		}
		h.plain = saysLate
		h.ask(t.Context(), harness.Routine)
		if info, err := os.Stat(h.note()); err != nil || info.Size() != 0 {
			t.Errorf("it holds something: %v", err)
		}

		h.plain, h.during = saysIn, func() {
			if err := os.Remove(h.note()); err != nil {
				t.Error(err)
			}
		}
		h.restart()
		if said := h.word(h.a.signIn.check(t.Context(), q, true)); said != "in" || strings.Contains(h.log.String(), "WARN") {
			t.Errorf("another check removed it meanwhile: %q, logging %s", said, h.log.String())
		}

		h.work, h.during = filepath.Join(h.work, "gone"), func() {}
		h.restart()
		if said, asked := h.ask(t.Context(), harness.AskedFor); said != "unknown: attn can't note in its folder that it asks agy: no such file or directory" || asked != "file" {
			t.Errorf("it can't be written: %q, asking %q", said, asked)
		}
	})
}

// What worked stands for as long as nothing says better: an answer that can't be told
// changes nothing of where an agy looks, and signing out and in does.
func TestAnAgyGoesTheWayThatWorked(t *testing.T) {
	inHost(t, -1, func(t *testing.T, h *host) {
		want := func(when, way string) {
			t.Helper()
			if got := h.goes(); got != way {
				t.Errorf("%s: %q, want %q", when, got, way)
			}
		}
		ask := func(plain, file says, want string) {
			t.Helper()
			h.plain, h.file = plain, file
			if said, _ := h.ask(t.Context(), harness.Routine); said != want {
				t.Fatalf("%q, want %q", said, want)
			}
		}
		want("before a check, no file", "plain")
		h.signInFile(0)
		want("an empty one", "plain")
		h.signInFile(fileSize)
		want("a file", "1")

		ask(saysIn, saysOut, "in")
		want("the keyring worked, beside a file", "plain")
		ask(saysIn, saysCant, unsure)
		want("the file's can't be checked since", "plain")
		ask(saysOdd, saysOdd, odd)
		want("nothing can be told since", "plain")
		h.a.Forget()
		want("a sign-in has ended", "1")

		h.signInFile(-1)
		ask(saysCant, saysOut, unsure)
		h.signInFile(fileSize)
		want("the keyring's can't be checked, and none worked", "plain")
		ask(saysOut, saysIn, "in")
		h.signInFile(-1)
		want("the file worked, and went", "1")
		ask(saysOut, saysOut, "out")
		want("signed out", "plain")
	})
}

// A check that is cut short, as when a sign-in ends or the node stops, says so and nothing
// more, and changes nothing of what is known. A keyring it asked may be one that hangs: the
// next node leaves it.
func TestAuthCutShort(t *testing.T) {
	inHost(t, -1, func(t *testing.T, h *host) {
		h.file = saysIn
		if said, _ := h.ask(t.Context(), harness.AskedFor); said != "in" {
			t.Fatal(said)
		}
		h.plain, h.file = saysNever, saysOut
		ctx, cut := context.WithCancel(t.Context())
		go func() { time.Sleep(time.Second); cut() }()
		auth, err := h.a.Auth(ctx, h.env(), harness.AskedFor)
		var none *harness.NoAnswer
		if !errors.Is(err, context.Canceled) || errors.As(err, &none) || auth != (harness.Auth{}) {
			t.Errorf("cut short: %+v, %v", auth, err)
		}
		if got := h.goes(); got != "1" {
			t.Errorf("an agy goes %q since", got)
		}
		time.Sleep(signInWait)
		h.restart()
		if said, asked := h.ask(t.Context(), harness.AskedFor); said != lost || asked != "file" {
			t.Errorf("the next node: %q, asking %q", said, asked)
		}
	})
}

// Launches come while a check runs.
func TestCompleteBesideAuth(t *testing.T) {
	inHost(t, fileSize, func(t *testing.T, h *host) {
		h.file = saysIn
		var both sync.WaitGroup
		both.Go(func() {
			for range 20 {
				if _, err := h.a.Auth(t.Context(), h.env(), harness.Routine); err != nil {
					t.Error(err)
				}
				h.a.Forget()
			}
		})
		both.Go(func() {
			for range 200 {
				if got := h.goes(); got != "1" {
					t.Errorf("an agy goes %q", got)
				}
			}
		})
		both.Wait()
	})
}

// How you set agy up yourself stays for as long as attn knows nothing better, and never
// makes its two questions one. Nothing of a session goes to either.
func TestYourOwnSetting(t *testing.T) {
	inHost(t, -1, func(t *testing.T, h *host) {
		own := signInVariable + "=true"
		if got := h.goes(own); got != "true" {
			t.Errorf("before a check: %q", got)
		}
		h.plain = saysIn
		if _, err := h.a.Auth(t.Context(), h.env(own, "ANTIGRAVITY_CSRF_TOKEN=x", "AGY_CLI_DISABLE_AUTO_UPDATE=0"), harness.AskedFor); err != nil {
			t.Fatal(err)
		}
		if got := h.goes(own); !slices.Equal(h.asked, []string{"plain"}) || got != "plain" {
			t.Errorf("asked %q, and an agy goes %q", h.asked, got)
		}
		env := h.envs[0]
		if wayIn(env) != "plain" || shellenv.Value(env, "ANTIGRAVITY_CSRF_TOKEN") != "" || env[len(env)-1] != "AGY_CLI_DISABLE_AUTO_UPDATE=1" {
			t.Errorf("asked in %d variables, the last %q", len(env), env[len(env)-1])
		}
	})
}

// On a Mac the sign-in is in the Keychain: no check, sign-in or launch there tells agy to
// look in a file or to write one, not even where there is one.
func TestNeverTheFileOnAMac(t *testing.T) {
	for _, tt := range []struct {
		name string
		mac  func(*Config)
	}{
		{"this machine", func(c *Config) { c.OS, c.OnHost = "darwin", false }},
		{"a Mac that is a host", func(c *Config) { c.OS = "darwin" }},
	} {
		inHost(t, fileSize, func(t *testing.T, h *host) {
			h.restart(tt.mac)
			h.file, h.unnoted = saysIn, true
			if said, asked := h.ask(t.Context(), harness.AskedFor); said != "out" || asked != "plain" {
				t.Errorf("%s: %q, asking %q", tt.name, said, asked)
			}
			if env := h.a.Complete(h.env()); !slices.Equal(env, h.env()) {
				t.Errorf("%s: an agy gets %q", tt.name, env)
			}
			bin, _ := standIn(t)
			h.restart(tt.mac, func(c *Config) { c.Bin = bin })
			known(t, h.a, bin, "1.6.4")
			cmd, err := h.a.Launch(node.RunSpec{Env: h.env()})
			if err != nil || wayIn(h.a.Complete(cmd.Env)) != "plain" {
				t.Errorf("%s: it starts with %q, %v", tt.name, cmd.Env, err)
			}

			signIn, q := signInOn("darwin"), harness.Asking{Run: h.run, Path: "/opt/agy", Env: h.env(), Dir: h.work}
			h.asked = nil
			if said := h.word(signIn.Check(t.Context(), q)); said != "out" || !slices.Equal(h.asked, []string{"plain"}) {
				t.Errorf("a check with no adapter: %q, asking %q", said, h.asked)
			}
			if env := signIn.Env(t.Context(), q); !slices.Equal(env, h.env()) {
				t.Errorf("a sign-in gets %q", env)
			}
			h.noteStands()
		})
	}
}

// attn node sign-in is a process of its own, with no adapter: it asks both ways too, and
// the sign-in it starts goes into the file, whatever is there.
func TestSignInOnAHost(t *testing.T) {
	for _, size := range []int{-1, fileSize} {
		inHost(t, size, func(t *testing.T, h *host) {
			signIn := signInOn("linux")
			q := harness.Asking{Run: h.run, Path: "/opt/agy", Env: h.env(signInVariable + "=0"), Dir: h.work}
			if env, want := signIn.Env(t.Context(), q), h.env(signInVariable+"=1"); !slices.Equal(env, want) || len(h.asked) != 0 {
				t.Errorf("it signs in with %q, asking %q, want %q", env, h.asked, want)
			}
			h.file = saysIn
			if said := h.word(signIn.Check(t.Context(), q)); said != "in" {
				t.Errorf("once it has: %q", said)
			}
			h.asked, h.file = nil, saysOut
			if said := h.word(signIn.Check(t.Context(), q)); said != "out" || len(h.asked) != 2 {
				t.Errorf("signed out: %q, asking %q", said, h.asked)
			}
		})
	}
}

// A real process says it on either stream, in an environment of its own, and one that
// isn't there isn't installed.
func TestAuthOfAProcess(t *testing.T) {
	for _, stream := range []string{"1", "2"} {
		yours, bin := t.TempDir(), filepath.Join(t.TempDir(), "agy")
		script := `#!/bin/sh
[ "$*" = "login --status" ] && [ "$AGY_CLI_DISABLE_AUTO_UPDATE" = 1 ] && [ -z "$ANTIGRAVITY_CSRF_TOKEN" ] || exit 9
[ "$` + signInVariable + `" = 1 ] && { echo "` + strings.TrimSpace(saysIn.out) + `" >&` + stream + `; exit 0; }
echo "` + strings.TrimSpace(saysOut.out) + `" >&` + stream + `
exit 1
`
		if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		env := []string{"PATH=/usr/bin:/bin", "HOME=" + yours, "DBUS_SESSION_BUS_ADDRESS=unix:path=/none", "ANTIGRAVITY_CSRF_TOKEN=x"}
		a := onHost(yours, func(c *Config) { c.Bin, c.WorkDir = bin, yours })
		if auth, err := a.Auth(t.Context(), env, harness.AskedFor); err != nil || auth != (harness.Auth{SignedIn: true}) {
			t.Errorf("on stream %s: %+v, %v", stream, auth, err)
		}
		if got := wayIn(a.Complete(env)); got != "1" {
			t.Errorf("on stream %s: an agy goes %q", stream, got)
		}
	}
	if _, err := onHost(t.TempDir()).Auth(t.Context(), nil, harness.AskedFor); !errors.Is(err, node.ErrNotInstalled) {
		t.Errorf("with none there: %v", err)
	}
}
