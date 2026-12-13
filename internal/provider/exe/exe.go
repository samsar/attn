// Package exe is exe.dev as a provider. attn drives exe.dev's own CLI, its
// ssh front door (ssh exe.dev <verb> --json), with the system's ssh in
// batch mode, and reads each JSON answer strictly into fixed types. Every
// argument is a token checked by its own pattern, so exe.dev's parsing of
// the line ssh sends can't split one, and nothing in an answer becomes a
// command, a path or a flag.
package exe

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/sshconn"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/textutil"
)

// Name is exe.dev's name in config.yaml.
const Name = model.ProviderExe

// What exe.dev's machines do, each kept here alone. A pause keeps memory
// (exe.dev's help: pause snapshots RAM to disk); nothing pauses a VM by
// itself; and a dial is taken to resume a paused VM, so attn never dials
// one.
const (
	pauseKeeps  = "memory"
	wakesOnDial = true
)

// frontDoor is the host ssh reaches exe.dev's CLI at; routingHost the
// one exe.dev routes any VM's ssh through, its user vm+<name> naming the
// VM.
const (
	frontDoor   = "exe.dev"
	routingHost = "vm.exe.xyz"
)

// How long each call's process may run: a read, a change of a machine's
// state, and a create (exe.dev's own limit for new is 9 minutes).
const (
	readWait   = 30 * time.Second
	changeWait = 5 * time.Minute
	createWait = 10 * time.Minute
)

// The caps on what a call reads: its answer on stdout, and its stderr.
const (
	maxAnswer = 1 << 20
	maxStderr = 64 << 10
)

// maxWordRunes cuts a word exe.dev says of a machine (a status, a type, a
// region) where attn shows or logs it.
const maxWordRunes = 32

// tagPrefix begins the tag of the machines an attn makes, then its id.
const tagPrefix = "attn-"

// vmName is a VM's name as attn passes it to exe.dev.
var vmName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// Options are what exe is made with: ssh's environment, whose
// ATTN_SSH_CONFIG, if set, is ssh's -F; this attn's id, which names the
// tag of the machines it makes; the slots every built-in shares; and the
// log a status word attn doesn't know goes to.
type Options struct {
	Env   []string
	Attn  string
	Slots *provider.Slots
	Log   *slog.Logger
}

// runner runs argv in env within limit and returns its stdout: a
// *procutil.ExitError for a non-zero exit, as procutil.Run does.
type runner func(ctx context.Context, argv, env []string, limit time.Duration) ([]byte, error)

// Exe is exe.dev as a provider. Safe for concurrent use.
type Exe struct {
	env    []string
	config string
	tag    string
	slots  *provider.Slots
	log    *slog.Logger
	run    runner

	mu sync.Mutex
	// vms is each VM the last answer named, by name; unknown the status
	// words attn didn't know that it logged.
	vms     map[string]vm
	unknown map[string]bool
}

// vm is what attn keeps of a VM between answers: where ssh reaches it,
// the host ssh dials for it, and what kind it is.
type vm struct{ dest, host, kind string }

func vmOf(v vmJSON) vm { return vm{dest: v.SSHDest, host: v.SSHHost, kind: v.Type} }

// New is exe.dev as o says.
func New(o Options) *Exe { return newExe(o, runProcess) }

func newExe(o Options, run runner) *Exe {
	e := &Exe{env: o.Env, slots: o.Slots, log: o.Log, run: run, vms: map[string]vm{}, unknown: map[string]bool{}}
	if e.log == nil {
		e.log = slog.New(slog.DiscardHandler)
	}
	if e.slots == nil {
		e.slots = provider.NewSlots(1)
	}
	if o.Attn != "" {
		e.tag = tagPrefix + o.Attn
	}
	for _, kv := range o.Env {
		if path, ok := strings.CutPrefix(kv, sshconn.ConfigEnv+"="); ok {
			e.config = path
		}
	}
	return e
}

// runProcess runs argv by procutil.Run, its answer and stderr capped.
func runProcess(ctx context.Context, argv, env []string, limit time.Duration) ([]byte, error) {
	return procutil.Run(ctx, procutil.Cmd{Path: argv[0], Args: argv[1:], Env: env, Timeout: limit, MaxStdout: maxAnswer, MaxStderr: maxStderr})
}

func (*Exe) Info(context.Context) (provider.Info, error) {
	return provider.Info{
		Name:         Name,
		Capabilities: []provider.Verb{provider.VerbCreate, provider.VerbStart, provider.VerbPause, provider.VerbDestroy},
		Facts:        provider.Facts{PauseKeeps: pauseKeeps, WakesOnDial: wakesOnDial},
	}, nil
}

// List is every VM exe.dev lists, by ls --group=tag, whose groups say
// which carry this attn's tag.
func (e *Exe) List(ctx context.Context) ([]provider.Machine, error) {
	out, err := e.call(ctx, readWait, true, "ls", "--group=tag", "--json")
	if err != nil {
		return nil, err
	}
	l, err := decodeListing(out, true)
	if err != nil {
		return nil, err
	}
	ours := l.tagged(e.tag)
	machines := make([]provider.Machine, 0, len(l.VMs))
	kept := make(map[string]vm, len(l.VMs))
	for _, v := range l.VMs {
		machines = append(machines, e.machine(v, ours[v.Name]))
		kept[v.Name] = vmOf(v)
	}
	e.mu.Lock()
	e.vms = kept
	e.mu.Unlock()
	return machines, nil
}

// Reach is how ssh reaches VM id: its ssh_dest, from the last List that
// named it, else from ls of it alone.
func (e *Exe) Reach(ctx context.Context, id string) (provider.Reach, error) {
	if err := checkName(id); err != nil {
		return provider.Reach{}, err
	}
	e.mu.Lock()
	v, ok := e.vms[id]
	e.mu.Unlock()
	if !ok {
		out, err := e.call(ctx, readWait, true, "ls", "--json", id)
		if err != nil {
			return provider.Reach{}, err
		}
		l, err := decodeListing(out, false)
		if err != nil {
			return provider.Reach{}, err
		}
		i := slices.IndexFunc(l.VMs, func(v vmJSON) bool { return v.Name == id })
		if i < 0 {
			return provider.Reach{}, &provider.Error{Type: provider.NotFound, Why: "exe lists no " + id}
		}
		v = vmOf(l.VMs[i])
		e.mu.Lock()
		e.vms[id] = v
		e.mu.Unlock()
	}
	if !config.ValidDestination(v.dest) {
		return provider.Reach{}, &provider.Error{Type: provider.Broken, Why: "exe gave " + id + " a destination attn doesn't pass to ssh"}
	}
	return provider.Reach{SSH: &provider.SSHReach{Destination: v.dest}}, nil
}

// Aliases is the other destinations ssh reaches VM id by, from the last
// answer that named it: the routing host as user vm+<id>, and its own
// ssh_host, unless that is the routing host, which reaches no VM alone.
func (e *Exe) Aliases(id string) []string {
	e.mu.Lock()
	v, ok := e.vms[id]
	e.mu.Unlock()
	if !ok {
		return nil
	}
	aliases := []string{"vm+" + id + "@" + routingHost}
	if v.host != "" && v.host != routingHost {
		aliases = append(aliases, v.host)
	}
	return aliases
}

// CheckOptions refuses options new wouldn't be given, before any call.
func (*Exe) CheckOptions(options map[string]string) error {
	_, err := newOptions(options)
	return err
}

// Create makes VM spec.Name, tagged as this attn's, with spec's options:
// one of that name already, attn's, is returned as it is, and one not
// attn's refused. The VM is as the List after it says, starting where
// that List doesn't name it yet.
func (e *Exe) Create(ctx context.Context, spec provider.Spec) (provider.Machine, error) {
	if err := checkName(spec.Name); err != nil {
		return provider.Machine{}, err
	}
	if e.tag == "" {
		return provider.Machine{}, &provider.Error{Type: provider.Refused, Why: "attn has no id here to tag the machines it makes with"}
	}
	options, err := newOptions(spec.Options)
	if err != nil {
		return provider.Machine{}, err
	}
	if m, found, err := e.find(ctx, spec.Name); err != nil || found {
		if err == nil && !m.Ours {
			err = &provider.Error{Type: provider.Refused, Why: "exe has a machine " + spec.Name + " that attn didn't make"}
		}
		return m, err
	}
	args := append([]string{"--json", "--no-email", "--tag=" + e.tag, "--name=" + spec.Name}, options...)
	if _, err := e.call(ctx, createWait, false, "new", args...); err != nil {
		return provider.Machine{}, err
	}
	if m, found, err := e.find(ctx, spec.Name); err == nil && found {
		return m, nil
	}
	return provider.Machine{ID: spec.Name, Name: spec.Name, State: model.MachineStarting, Location: spec.Name, Ours: true}, nil
}

// Start resumes VM id, unless it runs already.
func (e *Exe) Start(ctx context.Context, id string) error {
	return e.change(ctx, id, "resume", func(m provider.Machine) bool { return m.State == model.MachineRunning })
}

// Pause pauses VM id, unless it is paused already.
func (e *Exe) Pause(ctx context.Context, id string) error {
	return e.change(ctx, id, "pause", func(m provider.Machine) bool { return m.State == pausedState(pauseKeeps) })
}

// Destroy removes VM id: one exe.dev no longer lists, or is deleting, is
// done.
func (e *Exe) Destroy(ctx context.Context, id string) error {
	if err := checkName(id); err != nil {
		return err
	}
	m, found, err := e.find(ctx, id)
	switch {
	case err != nil:
		return err
	case !found || m.State == model.MachineMissing:
		return nil
	}
	_, err = e.call(ctx, changeWait, false, "rm", "--json", id)
	return err
}

// Stop and Extend are verbs exe.dev doesn't have, which Calls never asks
// of it.
func (*Exe) Stop(context.Context, string) error { return unsupported(provider.VerbStop) }

func (*Exe) Extend(context.Context, string, time.Duration) error {
	return unsupported(provider.VerbExtend)
}

func unsupported(v provider.Verb) error {
	return &provider.Error{Type: provider.Unsupported, Why: "exe can't " + string(v) + " a machine"}
}

// change runs verb on VM id, after a List, unless done says it is in the
// state asked for already.
func (e *Exe) change(ctx context.Context, id, verb string, done func(provider.Machine) bool) error {
	if err := checkName(id); err != nil {
		return err
	}
	m, found, err := e.find(ctx, id)
	switch {
	case err != nil:
		return err
	case !found:
		return &provider.Error{Type: provider.NotFound, Why: "exe lists no " + id}
	case done(m):
		return nil
	}
	_, err = e.call(ctx, changeWait, false, verb, "--json", id)
	return err
}

// find is VM id as a List says it, found false where it names none.
func (e *Exe) find(ctx context.Context, id string) (provider.Machine, bool, error) {
	machines, err := e.List(ctx)
	if err != nil {
		return provider.Machine{}, false, err
	}
	i := slices.IndexFunc(machines, func(m provider.Machine) bool { return m.ID == id })
	if i < 0 {
		return provider.Machine{}, false, nil
	}
	return machines[i], true, nil
}

// machine is v as attn takes it: its state by the table, its location its
// name and region, ours where it carries this attn's tag. A status word
// attn doesn't know is its why, and logged once.
func (e *Exe) machine(v vmJSON, ours bool) provider.Machine {
	m := provider.Machine{ID: v.Name, Name: v.Name, State: stateOf(v.Status, pauseKeeps), Location: location(v), Ours: ours,
		Kind: textutil.Clean(v.Type, maxWordRunes)}
	if m.State == model.MachineUnknown {
		m.Why = textutil.Clean(v.Status, maxWordRunes)
		e.unknownOnce(m.Why)
	}
	return m
}

// unknownOnce logs a status word attn doesn't know, once per run.
func (e *Exe) unknownOnce(word string) {
	e.mu.Lock()
	seen := e.unknown[word]
	e.unknown[word] = true
	e.mu.Unlock()
	if !seen {
		e.log.Warn("provider status unknown", "provider", Name, "status", word)
	}
}

// location is where v is: its name and region, sb1 (lon).
func location(v vmJSON) string {
	name := textutil.Clean(v.Name, 64)
	if region := textutil.Clean(v.Region, maxWordRunes); region != "" {
		return name + " (" + region + ")"
	}
	return name
}

// checkName refuses a VM name attn doesn't pass to exe.dev.
func checkName(name string) error {
	if !vmName.MatchString(name) {
		return &provider.Error{Type: provider.Refused, Why: fmt.Sprintf("%q isn't a name attn passes to exe: lower-case letters, digits and -, at most 63", name)}
	}
	return nil
}

// call runs ssh exe.dev verb args within limit, holding a slot while its
// process runs, and returns its answer, or its failure typed: read says
// whether it only reads, for a failure attn doesn't recognise.
func (e *Exe) call(ctx context.Context, limit time.Duration, read bool, verb string, args ...string) ([]byte, error) {
	argv := e.argv(verb, args...)
	release, err := e.slots.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", provider.ErrNoSlot, err)
	}
	defer release()
	out, err := e.run(ctx, argv, e.env, limit)
	if err != nil {
		return nil, ranWrong(err, read)
	}
	if words, ok := jsonError(out); ok {
		return nil, failure(0, "", words, read)
	}
	return out, nil
}

// sshOptions are ssh's options before -F, every call's: batch mode, no
// master, nothing forwarded, no tty.
var sshOptions = []string{"-T",
	"-o", "BatchMode=yes", "-o", "ConnectTimeout=15", "-o", "ConnectionAttempts=1",
	"-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3",
	"-o", "ControlMaster=no", "-o", "ControlPath=none",
	"-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "ClearAllForwardings=yes",
	"-o", "PermitLocalCommand=no", "-o", "RemoteCommand=none", "-o", "RequestTTY=no", "-o", "LogLevel=ERROR"}

// argv is ssh's argv for verb args at exe.dev's front door: its options,
// -F where ATTN_SSH_CONFIG names a file, and -- before the host. Each
// argument is a token checked already.
func (e *Exe) argv(verb string, args ...string) []string {
	argv := append([]string{sshconn.Path}, sshOptions...)
	if e.config != "" {
		argv = append(argv, "-F", e.config)
	}
	return append(append(argv, "--", frontDoor, verb), args...)
}

// IsCall reports whether command, a process's argv as ps shows it, is a
// call of exe's.
func IsCall(command string) bool {
	return strings.HasPrefix(command, sshconn.Path+" "+strings.Join(sshOptions, " ")+" ") && strings.Contains(command, " -- "+frontDoor+" ")
}

// ranWrong types a call whose process failed: by its exit status and
// words, an answer past its cap broken, a call its caller ended as it is.
func ranWrong(err error, read bool) error {
	if exit, ok := errors.AsType[*procutil.ExitError](err); ok {
		words, _ := jsonError(exit.Stdout)
		return failure(exit.Code, exit.Tail, words, read)
	}
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, procutil.ErrOutputTooLarge):
		return &provider.Error{Type: provider.Broken, Why: fmt.Sprintf("exe's answer is over %d bytes", maxAnswer)}
	}
	return &provider.Error{Type: provider.Broken, Why: "ssh exe.dev didn't run: " + err.Error()}
}

// What exe.dev's and ssh's words say, as far as attn knows them.
var (
	refusedLogin = regexp.MustCompile(`Permission denied|Host key verification failed|REMOTE HOST IDENTIFICATION HAS CHANGED|has changed and you have requested strict checking`)
	needsAccount = regexp.MustCompile(`(?i)please complete registration|choose a plan`)
	tooMany      = regexp.MustCompile(`(?i)\b429\b|too many|rate.?limit`)
	retryAfter   = regexp.MustCompile(`(?i)retry[- ]after\D{0,3}(\d{1,5})`)
	noSuchVM     = regexp.MustCompile(`(?i)no such (vm|machine)|not found|does not exist|doesn't exist|no vm named|unknown vm`)
)

// maxRetryAfter caps how long attn waits on exe.dev's word.
const maxRetryAfter = time.Hour

// failure types a call that failed, from its exit status (0 for an answer
// that is a JSON error), the end of its stderr, and its JSON error's
// words. Its why is the JSON error, else stderr's end; Calls redacts it.
func failure(code int, stderr, jsonWords string, read bool) error {
	words := cmp.Or(jsonWords, strings.TrimSpace(stderr))
	switch all := stderr + "\n" + jsonWords; {
	case code == 255 && refusedLogin.MatchString(stderr):
		return &provider.Error{Type: provider.NeedsYou, Why: "ssh exe.dev refuses attn's login: run ssh exe.dev once by hand"}
	case needsAccount.MatchString(all):
		return &provider.Error{Type: provider.NeedsYou, Why: "exe.dev needs you: " + words}
	case tooMany.MatchString(all):
		return &provider.Error{Type: provider.Limit, Why: words, RetryAfter: retryAfterIn(all)}
	case code == 255:
		return &provider.Error{Type: provider.Transient, Why: cmp.Or(words, "ssh exe.dev failed")}
	case noSuchVM.MatchString(all):
		return &provider.Error{Type: provider.NotFound, Why: words}
	case jsonWords != "" || !read:
		return &provider.Error{Type: provider.Refused, Why: cmp.Or(words, fmt.Sprintf("exit status %d", code))}
	}
	return &provider.Error{Type: provider.Transient, Why: cmp.Or(words, fmt.Sprintf("exit status %d", code))}
}

// retryAfterIn is the wait words name in seconds, at most an hour; zero
// where they name none.
func retryAfterIn(words string) time.Duration {
	m := retryAfter.FindStringSubmatch(words)
	if m == nil {
		return 0
	}
	var s int
	if _, err := fmt.Sscan(m[1], &s); err != nil {
		return 0
	}
	return min(time.Duration(s)*time.Second, maxRetryAfter)
}
