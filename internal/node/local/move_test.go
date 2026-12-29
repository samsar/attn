package local

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// yours is a Claude you started in your own terminal tab, as the poll
// lists it.
func yours(pid int, began time.Time) node.Run {
	return node.Run{
		Key: node.ProcessKey(pid, began), PID: pid, StartedAt: began, Kind: model.KindInteractive,
		Terminal: model.TerminalITerm2, Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone,
	}
}

func runArgsOf(t *testing.T, n *Node, key string) ([]string, bool) {
	t.Helper()
	for _, r := range n.Snapshot().Runs {
		if r.Key == key {
			return r.Args, r.ArgsRead
		}
	}
	t.Fatalf("no run %s", key)
	return nil, false
}

// Arguments are read once per unhosted interactive process, prompt left
// out. Nothing is read for a hosted run, a background job, or a reused
// pid, and nothing counts as read for an unreadable or retitled process.
func TestReadArgs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.UnixMicro(1_700_000_000_000_000)
		mine, hosted, job, reused, unreadable := yours(4242, began), yours(4300, began), yours(4400, began), yours(4500, began), yours(4600, began)
		retitled := yours(4700, began)
		hosted.Terminal = model.TerminalTmux
		job.Kind = model.KindBackground
		procs := &fakeProcesses{
			procs: []platform.Proc{
				{PID: 4242, Start: began}, {PID: 4300, Start: began}, {PID: 4400, Start: began},
				{PID: 4500, Start: began.Add(time.Hour)}, {PID: 4600, Start: began}, {PID: 4700, Start: began},
			},
			args: map[int][]string{
				4242: {"claude", "--model", "opus", "fix the flaky test"},
				4300: {"claude"}, 4400: {"claude"}, 4500: {"claude"},
			},
			errs:     map[int]error{4600: errors.New("sysctl: operation not permitted")},
			readErrs: map[int]error{4700: fmt.Errorf("pid 4700: %w", platform.ErrArgsOverwritten)},
		}
		rt := &fakeRuntime{}
		rt.host(tmux.Session{ID: "r-1", PID: 4300})
		obs := &fakeObserver{runs: []node.Run{mine, hosted, job, reused, unreadable, retitled}}
		n := startWith(t, obs, Options{Processes: procs, Runtime: rt})

		args, read := runArgsOf(t, n, mine.Key)
		if !read || !slices.Equal(args, []string{"--model", "opus"}) {
			t.Errorf("your session: %q, read %t; want its options, its prompt left out", args, read)
		}
		for _, r := range []node.Run{hosted, job, reused, retitled} {
			if args, read := runArgsOf(t, n, r.Key); read || args != nil {
				t.Errorf("run %s: %q, read %t; want nothing read", r.Key, args, read)
			}
		}
		if got := procs.readPIDs(); !slices.Equal(got, []int{4242}) {
			t.Errorf("read the arguments of %v, want 4242's alone", got)
		}

		// A process's arguments don't change, so they are read once.
		procs.mu.Lock()
		procs.args[4242] = []string{"claude", "--model", "sonnet"}
		procs.errs[4600] = nil
		procs.mu.Unlock()
		time.Sleep(idleInterval)
		synctest.Wait()
		if args, _ := runArgsOf(t, n, mine.Key); !slices.Equal(args, []string{"--model", "opus"}) {
			t.Errorf("after another poll: %q, want what it read first", args)
		}
		if args, read := runArgsOf(t, n, unreadable.Key); read || args != nil {
			t.Errorf("one that couldn't be read: %q, read %t; still nothing", args, read)
		}
		if got := procs.readPIDs(); !slices.Equal(got, []int{4242}) {
			t.Errorf("read the arguments of %v after another poll, want nothing more", got)
		}
	})
}

// A session whose command line reads as empty, as on Linux one that is starting or
// ending does, isn't one started with no options: they count as unread, and are asked for
// again at each look until they can be read, and then no more.
func TestReadArgsAsksAgainForEmptyOnes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.UnixMicro(1_700_000_000_000_000)
		mine := yours(4242, began)
		procs := &fakeProcesses{
			procs:   []platform.Proc{{PID: 4242, Start: began}},
			args:    map[int][]string{4242: {"claude", "--model", "opus"}},
			empties: map[int]int{4242: 2},
		}
		n := startWith(t, &fakeObserver{runs: []node.Run{mine}}, Options{Processes: procs})
		for look := 1; look <= 2; look++ {
			if args, read := runArgsOf(t, n, mine.Key); read || args != nil {
				t.Errorf("look %d, which found none: %q, read %t; want nothing read", look, args, read)
			}
			time.Sleep(idleInterval)
			synctest.Wait()
		}
		for look := 3; look <= 4; look++ {
			if args, read := runArgsOf(t, n, mine.Key); !read || !slices.Equal(args, []string{"--model", "opus"}) {
				t.Errorf("look %d: %q, read %t; want its options", look, args, read)
			}
			time.Sleep(idleInterval)
			synctest.Wait()
		}
		if got := procs.readPIDs(); len(got) != 3 {
			t.Errorf("read %d times, want 3", len(got))
		}
	})
}

// picky is a harness that says why each of its sessions can't be moved.
type picky struct{ *fakeObserver }

func (picky) Moves(argv []string) string {
	if argv == nil {
		return "not unread"
	}
	return "not with " + strings.Join(argv, " ")
}

// Why a session can't be moved is judged by all it was started with, or as one
// whose command line can't be read, and said of no run that attn hosts.
func TestReadArgsSaysWhatCantBeMoved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.UnixMicro(1_700_000_000_000_000)
		mine, unread, hosted := yours(4242, began), yours(4250, began), yours(4300, began)
		hosted.Terminal = model.TerminalTmux
		procs := &fakeProcesses{
			procs:    []platform.Proc{{PID: 4242, Start: began}, {PID: 4250, Start: began}, {PID: 4300, Start: began}},
			args:     map[int][]string{4242: {"claude", "--worktree"}, 4300: {"claude"}},
			readErrs: map[int]error{4250: errors.New("sysctl: not now")},
		}
		rt := &fakeRuntime{}
		rt.host(tmux.Session{ID: "r-1", PID: 4300})
		obs := picky{&fakeObserver{runs: []node.Run{mine, unread, hosted}}}
		n := New(harness.NewRegistry(obs), Options{Processes: procs, Runtime: rt, Log: slog.New(slog.DiscardHandler)})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = n.Run(ctx) // it ends with ctx
		}()
		defer func() { cancel(); <-done }()
		synctest.Wait()
		for _, r := range n.Snapshot().Runs {
			want := map[string]string{mine.Key: "not with claude --worktree", unread.Key: "not unread"}[r.Key]
			if r.CantMove != want {
				t.Errorf("run %s can't be moved for %q, want %q", r.Key, r.CantMove, want)
			}
		}
	})
}

// End signals only a verified process: one gone or whose pid was reused
// counts as ended with nothing sent. It waits up to Claude's shutdown time,
// then returns ErrNotExited. Asked again, it signals again.
func TestEnd(t *testing.T) {
	began := time.UnixMicro(1_700_000_000_000_000)
	key := node.ProcessKey(4242, began)
	for _, tt := range []struct {
		name    string
		procs   []platform.Proc
		linger  time.Duration // -1: never exits
		key     string
		want    error
		signals int
		took    time.Duration
	}{
		{"at once", []platform.Proc{{PID: 4242, Start: began}}, 0, key, nil, 1, 0},
		{"after its shutdown", []platform.Proc{{PID: 4242, Start: began}}, 30 * time.Second, key, nil, 1, 30 * time.Second},
		{"never", []platform.Proc{{PID: 4242, Start: began}}, -1, key, node.ErrNotExited, 1, model.HarnessWordsOf("claude").ExitWait(nil)},
		{"gone already", nil, 0, key, nil, 0, 0},
		{"dead, not collected yet", []platform.Proc{{PID: 4242, Start: began, Dead: true}}, 0, key, nil, 0, 0},
		{"its pid another's", []platform.Proc{{PID: 4242, Start: began.Add(time.Minute)}}, 0, key, nil, 0, 0},
		{"no process's key", []platform.Proc{{PID: 4242, Start: began}}, 0, "bg:4242", node.ErrNoRun, 0, 0},
	} {
		synctest.Test(t, func(t *testing.T) {
			procs := &fakeProcesses{procs: tt.procs, lingers: map[int]bool{4242: tt.linger != 0}}
			var logs syncBuffer
			n := newNode(&fakeObserver{}, Options{Processes: procs, Log: slog.New(slog.NewJSONHandler(&logs, nil))})
			if tt.linger > 0 {
				go func() {
					time.Sleep(tt.linger)
					procs.exit(4242)
				}()
			}
			start := time.Now()
			err := n.End(t.Context(), tt.key)
			if !errors.Is(err, tt.want) || (tt.want == nil && err != nil) {
				t.Errorf("%s: End = %v, want %v", tt.name, err, tt.want)
			}
			if took := time.Since(start); took < tt.took || took > tt.took+endPace {
				t.Errorf("%s: took %v, want %v", tt.name, took, tt.took)
			}
			sent := procs.signals()
			if len(sent) != tt.signals || slices.ContainsFunc(sent, func(s signalled) bool { return s.pid != 4242 || s.sig != syscall.SIGTERM }) {
				t.Errorf("%s: sent %v, want SIGTERM to 4242 %d times", tt.name, sent, tt.signals)
			}
			if asked := strings.Contains(logs.String(), `"harness":"claude","pid":4242`); asked != (tt.signals > 0) {
				t.Errorf("%s: the log names the harness it asked to end: %t, want %t\n%s", tt.name, asked, tt.signals > 0, logs.String())
			}
		})
	}

	// After the signal, failed checks don't mean it exited: End keeps
	// checking, and returns ErrNotExited if the wait runs out.
	for _, exits := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			procs := &fakeProcesses{
				procs: []platform.Proc{{PID: 4242, Start: began}}, lingers: map[int]bool{4242: true},
				blinds: map[int]bool{4242: true}, errs: map[int]error{},
			}
			n := newNode(&fakeObserver{}, Options{Processes: procs, Log: slog.New(slog.DiscardHandler)})
			if exits {
				go func() {
					time.Sleep(10 * time.Second)
					procs.exit(4242)
				}()
			}
			switch err := n.End(t.Context(), key); {
			case exits && err != nil:
				t.Errorf("its looks failing, then gone: End = %v", err)
			case !exits && !errors.Is(err, node.ErrNotExited):
				t.Errorf("its looks failing to the end: End = %v, want ErrNotExited", err)
			}
		})
	}

	synctest.Test(t, func(t *testing.T) {
		procs := &fakeProcesses{procs: []platform.Proc{{PID: 4242, Start: began}}, lingers: map[int]bool{4242: true}}
		n := newNode(&fakeObserver{}, Options{Processes: procs, Log: slog.New(slog.DiscardHandler)})
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if err := n.End(ctx, key); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("cut short: %v", err)
		}
		// Retried, as the next daemon would: signalled again, and ended
		// once it exits.
		go func() {
			time.Sleep(5 * time.Second)
			procs.exit(4242)
		}()
		if err := n.End(t.Context(), key); err != nil {
			t.Errorf("asked again: %v", err)
		}
		if sent := procs.signals(); len(sent) != 2 {
			t.Errorf("sent %v, want SIGTERM twice", sent)
		}
	})
}

// A session of yours that a move ends is told to its harness before it is signalled.
func TestEndTellsTheHarness(t *testing.T) {
	began := time.UnixMicro(1_700_000_000_000_000)
	procs := &fakeProcesses{procs: []platform.Proc{{PID: 4242, Start: began}}}
	var told []int
	h := hearing{&fakeObserver{}, func(pids ...int) {
		if told = append(told, pids...); len(procs.signals()) != 0 {
			t.Error("told once it was signalled")
		}
	}}
	n := New(harness.NewRegistry(h), Options{Processes: procs, Log: slog.New(slog.DiscardHandler)})
	if err := n.End(t.Context(), node.ProcessKey(4242, began)); err != nil || !slices.Equal(told, []int{4242}) || len(procs.signals()) != 1 {
		t.Errorf("End = %v, told of %v, sent %v", err, told, procs.signals())
	}
}

// A move ends nothing where its harness finds the conversation open elsewhere.
func TestReadyEndAsksItsHarness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		yours := node.Run{Key: "pid:42:1000001", PID: 42, Conversation: node.Conversation{SessionID: "s-1"}, Kind: model.KindInteractive, Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone}
		procs := &fakeProcesses{procs: []platform.Proc{{PID: 42, Start: time.UnixMicro(1000001)}}}
		told, refuses := 0, node.ErrInUse
		h := replacing{hearing{&fakeObserver{runs: []node.Run{yours}}, func(...int) { told++ }}, func(spec node.RunSpec, pid int) error {
			if spec.Resume != "s-1" || pid != 42 {
				t.Errorf("asked of %+v, process %d", spec, pid)
			}
			return refuses
		}}
		n := New(harness.NewRegistry(h), Options{Processes: procs, Log: slog.New(slog.DiscardHandler)})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = n.Run(ctx) // it ends with ctx
		}()
		defer func() { cancel(); <-done }()
		synctest.Wait()
		if err := n.ReadyEnd(t.Context(), yours.Key); !errors.Is(err, node.ErrInUse) {
			t.Errorf("open elsewhere: %v", err)
		}
		refuses = nil
		if err := n.ReadyEnd(t.Context(), yours.Key); err != nil || told != 0 || len(procs.signals()) != 0 {
			t.Errorf("free: %v, told %d times, sent %v; want nothing ended", err, told, procs.signals())
		}
		refuses = errors.New("asked again")
		if err := n.End(t.Context(), yours.Key); err != nil || told != 1 || len(procs.signals()) != 1 {
			t.Errorf("End = %v, told %d times, sent %v; want it ended with nothing asked", err, told, procs.signals())
		}
	})
}

// LeftBehind skips variables naming the terminal, set by tmux in a pane,
// or set per process by a shell or macOS, and reads only the process its
// key names.
func TestLeftBehind(t *testing.T) {
	began := time.UnixMicro(1_700_000_000_000_000)
	key := node.ProcessKey(4242, began)
	procs := &fakeProcesses{
		procs: []platform.Proc{{PID: 4242, Start: began}, {PID: 4243, Start: began}},
		env: map[int][]string{4242: {
			"PATH=/work/.venv/bin:/usr/bin", "VIRTUAL_ENV=/work/.venv", "AWS_PROFILE=dev", "HOME=/Users/someone", "EMPTY=",
			"TERM=xterm-256color", "TERM_PROGRAM=iTerm.app", "ITERM_SESSION_ID=w0t1p0:x", "LC_TERMINAL=iTerm2", "COLORTERM=truecolor",
			"PWD=/work", "OLDPWD=/", "SHLVL=2", "_=/usr/bin/claude", "__CFBundleIdentifier=com.googlecode.iterm2", "TERMINFO=/x",
			"XPC_SERVICE_NAME=0", "LaunchInstanceID=x", "GHOSTTY_RESOURCES_DIR=/x", "AWS_PROFILE=dev",
			"CLAUDE_CODE_USE_BEDROCK=1",
		}, 4243: {"CLAUDECODE=1", "CLAUDE_PID=9", "CLAUDE_CODE_SESSION_ID=s-1", "CLAUDE_CODE_USE_BEDROCK=1", "CLAUDE_CODE_CUSTOM_OAUTH_URL=x", "VIRTUAL_ENV=/v"}},
	}
	login := []string{"PATH=/usr/bin", "AWS_PROFILE=dev", "HOME=/Users/someone", "SHELL=/bin/zsh"}
	n := newNode(&fakeObserver{}, Options{Processes: procs, Log: slog.New(slog.DiscardHandler)})
	got, err := n.LeftBehind(t.Context(), key, login)
	if want := []string{"CLAUDE_CODE_USE_BEDROCK", "EMPTY", "PATH", "VIRTUAL_ENV"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("LeftBehind = %q, %v; want %q", got, err, want)
	}
	// A Claude started by another Claude's command: the variables tying
	// it to that session aren't reported.
	nested, err := n.LeftBehind(t.Context(), node.ProcessKey(4243, began), login)
	if want := []string{"CLAUDE_CODE_CUSTOM_OAUTH_URL", "VIRTUAL_ENV"}; err != nil || !slices.Equal(nested, want) {
		t.Errorf("LeftBehind of a nested Claude = %q, %v; want %q", nested, err, want)
	}
	if got := procs.readPIDs(); !slices.Equal(got, []int{4242, 4243}) {
		t.Errorf("read the environment of %v, want 4242's and 4243's alone", got)
	}
	for _, gone := range []string{node.ProcessKey(4242, began.Add(time.Second)), node.ProcessKey(4999, began), "bg:4242"} {
		if _, err := n.LeftBehind(t.Context(), gone, login); !errors.Is(err, node.ErrNoProcess) {
			t.Errorf("LeftBehind(%s) = %v, want ErrNoProcess", gone, err)
		}
	}
	if got := procs.readPIDs(); len(got) != 2 {
		t.Errorf("read the environment of %v, want nothing more", got)
	}
	// An unreadable environment is ErrNoEnv, not an empty one.
	procs.procs = append(procs.procs, platform.Proc{PID: 4244, Start: began})
	procs.readErrs = map[int]error{4244: fmt.Errorf("pid 4244: %w", platform.ErrNoEnv)}
	if got, err := n.LeftBehind(t.Context(), node.ProcessKey(4244, began), login); !errors.Is(err, node.ErrNoEnv) || got != nil {
		t.Errorf("LeftBehind of a process with no environment to read = %q, %v; want ErrNoEnv", got, err)
	}
}

// shared is OpenCode as far as these tests go: a session is its server's, which ready
// readies, and a TUI shows it.
type shared struct {
	*fakeObserver
	ready func(node.RunSpec) error
}

func (shared) ID() string                     { return model.HarnessOpenCode }
func (shared) Carried(argv []string) []string { return argv[1:] }

func (s shared) Observe(ctx context.Context) (harness.Observation, error) {
	obs, err := s.fakeObserver.Observe(ctx)
	for i := range obs.Runs {
		obs.Runs[i].Harness = model.HarnessOpenCode
	}
	return obs, err
}

func (s shared) Ready(_ context.Context, spec node.RunSpec) error { return s.ready(spec) }

// run runs a node of s until the test ends.
func (s shared) run(t *testing.T, opts Options) *Node {
	t.Helper()
	opts.Log = slog.New(slog.DiscardHandler)
	n := New(harness.NewRegistry(s), opts)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = n.Run(ctx) // it ends with ctx
	}()
	t.Cleanup(func() { cancel(); <-done })
	synctest.Wait()
	return n
}

// An OpenCode session has no process of its own: what a move of it carries and leaves
// behind is what the TUI that shows it began with, read again as another shows it.
func TestAMoveGoesByTheTUIThatShowsASession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.UnixMicro(1_700_000_000_000_000)
		procs := &fakeProcesses{
			procs: []platform.Proc{{PID: 4242, Start: began}, {PID: 4300, Start: began}},
			args:  map[int][]string{4242: {"opencode", "--auto"}, 4300: {"opencode"}},
			env:   map[int][]string{4242: {"AWS_PROFILE=dev", "HOME=/Users/test"}},
		}
		session := node.Run{
			Key: "opencode:ses_a", Harness: model.HarnessOpenCode, Kind: model.KindInteractive, Terminal: model.TerminalITerm2,
			Pane: node.Pane{Key: node.ProcessKey(4242, began), PID: 4242},
		}
		obs := &fakeObserver{runs: []node.Run{session}}
		n := shared{fakeObserver: obs}.run(t, Options{Processes: procs})
		if args, read := runArgsOf(t, n, session.Key); !read || !slices.Equal(args, []string{"--auto"}) {
			t.Errorf("its arguments %q, read %t; want its TUI's", args, read)
		}
		if got, err := n.LeftBehind(t.Context(), session.Key, []string{"HOME=/Users/test"}); err != nil || !slices.Equal(got, []string{"AWS_PROFILE"}) {
			t.Errorf("left behind %q, %v; want what its TUI has", got, err)
		}
		session.Pane.Key, session.Pane.PID = node.ProcessKey(4300, began), 4300
		obs.setRuns(session)
		time.Sleep(idleInterval)
		synctest.Wait()
		if args, read := runArgsOf(t, n, session.Key); !read || len(args) != 0 {
			t.Errorf("shown by another: %q, read %t; want that one's", args, read)
		}
	})
}
