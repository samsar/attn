package antigravity

import (
	"bytes"
	"cmp"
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
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/shellenv"
)

// agy keeps its sign-in in a keyring, or in a file in its home (signInFile), where it
// looks if it takes itself to run under ssh, or is told to (signInVariable). What a
// host's node runs isn't under ssh, so agy there can look in the wrong place. attn asks
// it both ways, and has every agy it runs there go the way that worked. On a Mac the
// sign-in is in the Keychain, and attn asks one way and tells agy nothing. Of the file attn
// looks at the size alone, never into it.

const (
	// signInWait bounds a check: a network that never answers took 10 s of it, and a
	// keyring that doesn't 5. signInLeast is the least time worth asking agy in.
	signInWait  = 20 * time.Second
	signInLeast = time.Second
	// A keyring that doesn't answer has agy say, no sooner than keyringSlow, that it isn't
	// signed in, and leave keyringMark in its folder, by which any agy there, yours too,
	// passes over the keyring for an hour and says the same at once. No agy is known to
	// remove it, so it counts for markCounts. attn by itself asks that way again only after
	// keyringRest.
	keyringMark     = "cache/antigravity-keyring-unavailable"
	keyringSlow     = 4 * time.Second
	markCounts      = 70 * time.Minute
	keyringRest     = 6 * time.Hour
	maxSignInAnswer = 64 << 10
	// keyringNote, in attn's folder, is there from before attn asks agy to look by itself
	// until its keyring has answered, so that a node that starts anew knows when it was.
	keyringNote = "antigravity-keyring-asked"
)

// What agy login --status says, each on a line of its own: the first with exit status 0
// and before the account, which attn neither keeps nor quotes, the others with 1. The
// first two are those of 1.6.3 and 1.6.4, the last, before its cause, of 1.6.3.
const (
	saysSignedIn  = "Signed in as "
	saysSignedOut = "Error: not signed in; run 'agy login' to sign in"
	saysUnsure    = "Error: could not verify saved credentials: "
)

// What a question came to that found no sign-in: errSignedOut is an answer, the others
// are why there is none.
var (
	errSignedOut = errors.New("agy isn't signed in")
	errUnsure    = errors.New("agy has a sign-in but couldn't check it, as when it can't reach Google")
	errKeyring   = errors.New("the keyring there didn't answer agy")
	errNoBus     = errors.New("agy may not reach the keyring from here, as DBUS_SESSION_BUS_ADDRESS names no bus")
	errSlow      = errors.New("agy login --status didn't answer in time")
	errNoTime    = errors.New("there was no time left to ask agy")
	errOddAnswer = errors.New("agy login --status gave an answer attn doesn't know")
)

// way is where an agy that attn runs looks for its sign-in.
type way int

const (
	noWay  way = iota
	plain      // where it does by itself
	inFile     // in the file, as it is told to
)

// signIn is what attn knows of agy's sign-in on one machine, in memory but for keyringNote.
type signIn struct {
	// both says that agy can be told to look in the file.
	both bool
	stat func(string) (fs.FileInfo, error)
	log  *slog.Logger
	// file is whether the file is there, and marks bounds the looks for keyringMark.
	file  kept[bool]
	marks *looks.Looks

	mu sync.Mutex
	// worked is the way that last found agy signed in, and unsure the one that last found a
	// sign-in agy couldn't check.
	worked, unsure way
}

func newSignIn(cfg Config) *signIn {
	return &signIn{
		both: cfg.OnHost && cfg.OS != "darwin", stat: cfg.Stat, log: cfg.Log,
		file: kept[bool]{looks: looks.New(cfg.Log, cfg.lookLimit, 1)}, marks: looks.New(cfg.Log, cfg.lookLimit, 1),
	}
}

// signInOn is agy's sign-in on goos where no adapter of it runs. One that attn starts goes
// into the file, which your own agy there reads over ssh.
func signInOn(goos string) harness.SignIn {
	return harness.SignIn{
		Args: []string{"login", "--no-browser"},
		Env: func(_ context.Context, q harness.Asking) []string {
			if goos == "darwin" {
				return q.Env
			}
			return signInEnv(q.Env, inFile)
		},
		Check: func(ctx context.Context, q harness.Asking) (harness.Auth, error) {
			s := newSignIn(Config{OnHost: true, OS: goos, Stat: os.Stat, Log: slog.New(slog.DiscardHandler), lookLimit: lookLimit})
			return s.check(ctx, q, true)
		},
	}
}

// Auth asks agy whether it is signed in (harness.Authed). It never asks a keyring that
// didn't answer again at once, whatever the reason: harness.AskedFor is a node's first
// question too, and one after any harness's sign-in. One of agy's goes into the file.
func (a *Adapter) Auth(ctx context.Context, env []string, _ harness.Reason) (harness.Auth, error) {
	path := a.found(ctx)
	if path == "" {
		return harness.Auth{}, node.ErrNotInstalled
	}
	return a.signIn.check(ctx, harness.Asking{Run: a.cfg.Run, Path: path, Env: LaunchEnv(env), Dir: a.cfg.WorkDir}, false)
}

// Complete is env with where an agy that attn runs in it is to look for its sign-in
// (harness.Completes): the way that last worked, else the one that found a sign-in, else
// the file where there is one.
func (a *Adapter) Complete(env []string) []string {
	s := a.signIn
	if !s.both {
		return env
	}
	s.mu.Lock()
	w := cmp.Or(s.worked, s.unsure)
	s.mu.Unlock()
	if w == noWay && !s.fileThere(env) {
		return env
	}
	return signInEnv(env, cmp.Or(w, inFile))
}

// Forget drops which way worked, as a sign-in there ended (harness.Remembers).
func (a *Adapter) Forget() {
	s := a.signIn
	s.mu.Lock()
	defer s.mu.Unlock()
	s.worked, s.unsure = noWay, noWay
}

// signInEnv is env as an agy that goes w has it.
func signInEnv(env []string, w way) []string {
	env = slices.DeleteFunc(slices.Clone(env), func(kv string) bool { return strings.HasPrefix(kv, signInVariable+"=") })
	if w == inFile {
		env = append(env, signInVariable+"=1")
	}
	return env
}

// check asks the agy at q whether it is signed in, and takes in what that says of where
// the next one is to look. What can't be told changes nothing of what worked.
func (s *signIn) check(ctx context.Context, q harness.Asking, yours bool) (harness.Auth, error) {
	w, err := s.find(ctx, q, yours)
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case err == nil:
		if w != noWay && w != s.worked {
			s.log.Info("agy is signed in here", "in_its_file", w == inFile)
		}
		s.worked, s.unsure = w, noWay
		return harness.Auth{SignedIn: w != noWay}, nil
	case errors.Is(err, context.Canceled):
		return harness.Auth{}, err
	case errors.Is(err, errUnsure):
		s.unsure = w
	}
	return harness.Auth{}, &harness.NoAnswer{Err: err}
}

// find is the way the agy at q is signed in, noWay only where both say it isn't. It asks
// first where a sign-in is likelier: in the file where there is one, which spares a
// keyring that may not answer, and otherwise where agy looks by itself, so that a keyring
// that works isn't passed over. A sign-in agy can't check ends it, with errUnsure: what
// keeps agy from checking that one would the other too.
func (s *signIn) find(ctx context.Context, q harness.Asking, yours bool) (way, error) {
	ctx, cancel := context.WithTimeout(ctx, signInWait)
	defer cancel()
	ways := []way{plain}
	if s.both {
		ways = append(ways, inFile)
		if s.fileThere(q.Env) {
			slices.Reverse(ways)
		}
	}
	var unknown error
	for _, w := range ways {
		err := s.ask(ctx, q, w, yours)
		switch {
		case errors.Is(ctx.Err(), context.Canceled):
			return noWay, ctx.Err()
		case err == nil, errors.Is(err, errUnsure):
			return w, err
		case !errors.Is(err, errSignedOut):
			unknown = cmp.Or(unknown, err)
		}
	}
	return noWay, unknown
}

// ask is nil where agy, going w, is signed in, and otherwise what it came to.
func (s *signIn) ask(ctx context.Context, q harness.Asking, w way, yours bool) error {
	if by, _ := ctx.Deadline(); time.Until(by) < signInLeast {
		return errNoTime
	}
	note, keyring := filepath.Join(q.Dir, keyringNote), w == plain && s.both
	named := strings.HasPrefix(shellenv.Value(q.Env, "DBUS_SESSION_BUS_ADDRESS"), "unix:")
	if _, err := s.stat(fmt.Sprintf("/run/user/%d/bus", os.Getuid())); keyring && !named && !errors.Is(err, fs.ErrNotExist) {
		return errNoBus
	}
	// Where systemd gives the user no session bus either, hardly any agy has a keyring, and
	// "not signed in" counts. A node notes all the same that it asks, for one that hangs.
	noted := keyring && (named || !yours)
	if noted {
		if err := s.mayAsk(note, yours); err != nil {
			return err
		}
	}
	began := time.Now()
	out, err := q.Run(ctx, procutil.Cmd{
		Path: q.Path, Args: []string{"login", "--status"}, Env: append(signInEnv(q.Env, w), "AGY_CLI_DISABLE_AUTO_UPDATE=1"), Dir: q.Dir,
		Timeout: signInWait, MaxStdout: maxSignInAnswer, Joined: true,
	})
	said := saidBy(out, err)
	if w == inFile {
		return said
	}
	found := said == nil || errors.Is(said, errUnsure)
	switch answered := found || time.Since(began) < keyringSlow && !s.marked(ctx, q.Env); {
	case !answered && errors.Is(said, errSignedOut):
		return errKeyring
	case answered && noted:
		if err := os.Remove(note); err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.log.Warn("attn can't remove its note of asking agy's keyring", "err", cause(err))
		}
	}
	return said
}

// noteAsked has note say that agy's keyring was asked at at. It holds nothing, so that a
// full disk doesn't leave one that couldn't be written.
func noteAsked(note string, at time.Time) error {
	if err := cmp.Or(os.WriteFile(note, nil, 0o600), os.Chtimes(note, at, at)); err != nil {
		return fmt.Errorf("attn can't note in its folder that it asks agy: %w", cause(err))
	}
	return nil
}

// mayAsk is nil once agy may look in its keyring, or for a check of yours, and else why
// not. Beside a question asked now it may too, and the note keeps the time of that one:
// otherwise many in a row would never let the keyring rest. A note from after now is of a
// clock since set back, and counts from now.
func (s *signIn) mayAsk(note string, yours bool) error {
	info, err := s.stat(note)
	if err != nil && !yours && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("attn can't look at its note of asking agy: %w", cause(err))
	} else if err != nil {
		return noteAsked(note, time.Now())
	}
	switch age := time.Since(info.ModTime()); {
	case age >= 0 && age < signInWait:
		return nil
	case yours, age >= keyringRest:
		return noteAsked(note, time.Now())
	case age < 0:
		return cmp.Or(noteAsked(note, time.Now().Add(-signInWait)), errKeyring)
	}
	return errKeyring
}

// saidBy is what out and err, of agy login --status, say: nil for signed in. It quotes
// nothing of them.
func saidBy(out []byte, err error) error {
	code := 0
	if exit, ok := errors.AsType[*procutil.ExitError](err); ok {
		out, code = exit.Stdout, exit.Code
	} else if errors.Is(err, context.DeadlineExceeded) {
		return errSlow
	} else if err != nil && !errors.Is(err, procutil.ErrOutputLeftOpen) {
		return fmt.Errorf("agy login --status: %w", err)
	}
	for line := range bytes.Lines(out) {
		switch line := string(bytes.TrimSpace(line)); {
		case code == 0 && strings.HasPrefix(line, saysSignedIn):
			return nil
		case code == 1 && line == saysSignedOut:
			return errSignedOut
		case code == 1 && strings.HasPrefix(line, saysUnsure):
			return errUnsure
		}
	}
	return fmt.Errorf("%w (exit status %d)", errOddAnswer, code)
}

// marked reports whether agy, in env, has noted so short a time ago that the keyring
// doesn't answer that it passes over it, or may have: always so once ctx is over.
func (s *signIn) marked(ctx context.Context, env []string) bool {
	path := filepath.Join(homeOf(env), stateDir, keyringMark)
	info, err := looks.Do(ctx, s.marks, "agy's note on the keyring", func() (fs.FileInfo, error) { return s.stat(path) })
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	return time.Since(info.ModTime()) < markCounts
}

// fileThere reports whether agy, in env, has a sign-in in the file, as looked at just now.
func (s *signIn) fileThere(env []string) bool {
	path := filepath.Join(homeOf(env), stateDir, signInFile)
	return s.file.ask(context.Background(), s.log, "agy's sign-in file", func() (bool, error) {
		info, err := s.stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return err == nil && info.Size() > 0, err
	})
}
