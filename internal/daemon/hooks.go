package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// ErrHooksRefused means attn node hooks won't edit any harness's hooks here:
// the error says why.
var ErrHooksRefused = errors.New("attn node hooks refused")

// startHooksWait bounds how long a start waits for an install, or another
// edit of the hooks, to end before it puts its harness's in.
const startHooksWait = 2 * time.Second

// HooksOptions configure InstallHooks, UninstallHooks and LookAtHooks.
type HooksOptions struct {
	Home home.Home
	// LoginEnv reads the login shell's environment, whose PATH finds each
	// harness and whose variables say where it keeps its things.
	LoginEnv func(context.Context) ([]string, error)
	// Harnesses are those whose hooks to edit, by id. None means
	// hostinstall.OwnFields, and an uninstall then takes out every other's too,
	// leaving those out of its answer: an attn that asks for none by name may not
	// know them. An uninstall passes over one attn here doesn't know, leaving it
	// out as well: the record may name one a newer attn put hooks in, which must
	// not keep the others' in.
	Harnesses []string

	// starting: one of Harnesses is about to run here.
	starting bool
	lockWait time.Duration
	goos     string
	now      func() time.Time
	userHome func() (string, error)
}

func (o HooksOptions) withDefaults() HooksOptions {
	o.lockWait = cmp.Or(o.lockWait, installLockWait)
	o.goos = cmp.Or(o.goos, runtime.GOOS)
	if o.now == nil {
		o.now = time.Now
	}
	if o.userHome == nil {
		o.userHome = os.UserHomeDir
	}
	return o
}

// InstallHooks puts attn's hooks in each harness here (attn node hooks
// install, which attn host add runs on a host), each running the home's
// bin/attn by its absolute path: in the harness attn always runs, and in any
// other the login shell's PATH finds. Hooks of attn's there already that attn
// didn't put there are someone else's: they stay, and none are added beside
// them; so does a plugin's folder with another attn's plugin, or anyone else's
// files; and a harness that has yet to make its home gets them as an agent
// starts. It records how each stands in install.json, under the install's lock;
// one failing leaves the others done.
func InstallHooks(ctx context.Context, o HooksOptions) (hostinstall.HookedAll, error) {
	return editHooks(ctx, o.withDefaults(), true)
}

// UninstallHooks takes attn's own hooks out of where attn put them (attn node
// hooks uninstall, which attn host remove runs first): exactly the commands and
// files it added, nothing of anyone else's. Where attn put none, it changes
// nothing. Either way install.json records them off.
func UninstallHooks(ctx context.Context, o HooksOptions) (hostinstall.HookedAll, error) {
	return editHooks(ctx, o.withDefaults(), false)
}

// LookAtHooks says how attn's hooks stand here, as install.json records them,
// changing nothing (attn node hooks status, which attn host add asks before
// it asks you); of a harness attn doesn't always run, only where it is on the
// login shell's PATH.
func LookAtHooks(ctx context.Context, o HooksOptions) (hostinstall.HookedAll, error) {
	o = o.withDefaults()
	e, err := o.begin(ctx)
	if err != nil {
		return hostinstall.HookedAll{}, err
	}
	if err := o.knowsAll(); err != nil {
		return hostinstall.HookedAll{}, err
	}
	var all hostinstall.HookedAll
	for _, k := range adapter.Kinds {
		if !slices.Contains(o.asked(), k.ID) {
			continue
		}
		part, err := e.look(k)
		if err != nil {
			return all, err
		}
		if part != nil {
			all.Set(k.ID, *part)
		}
	}
	return all, nil
}

// StartHooks is how h's node puts attn's hooks in a harness for its first
// run there (local.Served), in env, the login shell's environment.
func StartHooks(h home.Home) func(ctx context.Context, id string, env []string) error {
	return func(ctx context.Context, id string, env []string) error {
		o := HooksOptions{
			Home: h, Harnesses: []string{id}, starting: true, lockWait: startHooksWait,
			LoginEnv: func(context.Context) ([]string, error) { return env, nil },
		}
		put, err := InstallHooks(ctx, o)
		if err != nil {
			return fmt.Errorf("attn's hooks didn't go in: %w", err)
		}
		k, _ := adapter.Kinds.Get(id)
		if one := put.Of(id); isPlugin(k) && one != nil && one.Hooks == hostinstall.HooksTheirs {
			return fmt.Errorf("%s holds a plugin this attn didn't write, which attn leaves alone: move it away, and start %s again", one.Path, model.HarnessWord(id))
		}
		return nil
	}
}

// hooksEdit is one edit of the hooks here: what it is asked, install.json's
// record of them, and the login shell's environment, read when first needed.
type hooksEdit struct {
	HooksOptions
	rec *hostinstall.Record
	env func() ([]string, error)
}

// asked are the harnesses an answer says how attn's hooks stand in.
func (o HooksOptions) asked() []string {
	if len(o.Harnesses) == 0 {
		return hostinstall.OwnFields
	}
	return o.Harnesses
}

// begin checks that the hooks here may be edited, and reads their record.
func (o HooksOptions) begin(ctx context.Context) (*hooksEdit, error) {
	if err := o.check(); err != nil {
		return nil, err
	}
	rec := readRecord(o.Home)
	if rec == nil {
		return nil, fmt.Errorf("%w: no node is installed in %s (its node/install.json)", ErrHooksRefused, o.Home.Path)
	}
	return &hooksEdit{HooksOptions: o, rec: rec, env: sync.OnceValues(func() ([]string, error) { return o.LoginEnv(ctx) })}, nil
}

// editHooks installs or uninstalls attn's hooks, as install says.
func editHooks(ctx context.Context, o HooksOptions, install bool) (hostinstall.HookedAll, error) {
	if err := o.check(); err != nil {
		return hostinstall.HookedAll{}, err
	}
	if install {
		if err := o.knowsAll(); err != nil {
			return hostinstall.HookedAll{}, err
		}
	}
	lock, err := takeLock(o.Home.NodeInstallLock(), o.lockWait, fmt.Errorf("%w: an install runs here", ErrHooksRefused))
	if err != nil {
		return hostinstall.HookedAll{}, err
	}
	defer lock.Release() //nolint:errcheck // releasing a lock about to close; the kernel drops it anyway
	e, err := o.begin(ctx)
	if err != nil {
		return hostinstall.HookedAll{}, err
	}
	was := *e.rec
	edit := e.takeOut
	if install {
		edit = e.putIn
	}
	var all hostinstall.HookedAll
	var failed []error
	for _, k := range adapter.Kinds {
		asked := slices.Contains(o.asked(), k.ID)
		if everything := !install && len(o.Harnesses) == 0; !asked && !everything {
			continue
		}
		part, err := edit(k)
		if err != nil {
			failed = append(failed, err)
		}
		if part != nil && asked {
			all.Set(k.ID, *part)
		}
	}
	if !reflect.DeepEqual(*e.rec, was) {
		if err := writeRecord(o.Home, *e.rec); err != nil {
			failed = append(failed, err)
		}
	}
	return all, errors.Join(failed...)
}

// look says how attn's hooks stand in k, nil where k isn't here.
func (e *hooksEdit) look(k harness.Kind) (*hostinstall.Hooked, error) {
	rec := e.rec.HooksOf(k.ID)
	in := rec.In
	if in == "" || !alwaysRun(k.ID) {
		s, here, err := e.find(k)
		if err != nil || !here {
			return nil, err
		}
		in = s.In
	}
	return &hostinstall.Hooked{Path: k.Hooks.Path(in), Hooks: cmp.Or(rec.Hooks, hostinstall.HooksOff)}, nil
}

// putIn puts attn's hooks in k, nil where k isn't here, and takes them out of
// where they were before, if k's config moved since: the record names one place,
// which is all an uninstall looks in.
func (e *hooksEdit) putIn(k harness.Kind) (*hostinstall.Hooked, error) {
	if held := model.HooksHeldWords(k.ID); held != "" {
		return nil, fmt.Errorf("%w: %s", ErrHooksRefused, held)
	}
	s, here, err := e.find(k)
	if err != nil || !here {
		return nil, err
	}
	if was := e.rec.HooksOf(k.ID); !alwaysRun(k.ID) && was.Hooks == hostinstall.HooksAttn && was.In != s.In {
		if _, err := e.takeOut(k); err != nil {
			return nil, err
		}
	}
	put, err := k.Hooks.Put(s)
	if err != nil {
		return nil, err
	}
	stand := hostinstall.HooksAttn
	switch {
	case put.Theirs:
		stand = hostinstall.HooksTheirs
	case put.NoHome:
		stand = hostinstall.HooksOff
	}
	return e.record(k, s.In, stand, put), nil
}

// takeOut takes out of k the hooks attn put in it. Where it put none, or they
// are someone else's, they stay as they are recorded: nil for a harness attn
// doesn't always run.
func (e *hooksEdit) takeOut(k harness.Kind) (*hostinstall.Hooked, error) {
	was := e.rec.HooksOf(k.ID)
	if !alwaysRun(k.ID) && (was.Hooks != hostinstall.HooksAttn || was.In == "") {
		return nil, nil //nolint:nilnil // nothing of attn's is there, which is no failure
	}
	s := e.site(was.In)
	if was.In == "" {
		var err error
		if s, _, err = e.find(k); err != nil {
			return nil, err
		}
	}
	if was.Hooks == hostinstall.HooksTheirs {
		return e.record(k, s.In, hostinstall.HooksTheirs, harness.Edit{}), nil
	}
	var took harness.Edit
	if was.Hooks == hostinstall.HooksAttn {
		var err error
		if took, err = k.Hooks.Take(s); err != nil {
			return nil, err
		}
	}
	return e.record(k, s.In, hostinstall.HooksOff, took), nil
}

// record records how attn's hooks now stand in k, at in, and returns what the
// answer says of them after edit.
func (e *hooksEdit) record(k harness.Kind, in, stand string, edit harness.Edit) *hostinstall.Hooked {
	e.rec.SetHooks(k.ID, hostinstall.HooksRecord{Hooks: stand, In: in})
	return &hostinstall.Hooked{Changed: edit.Changed, Path: k.Hooks.Path(in), Backup: edit.Backup, Hooks: stand}
}

// find is where attn's hooks go in the k the login shell runs; false where its
// PATH finds none, unless attn always runs k.
func (e *hooksEdit) find(k harness.Kind) (harness.Site, bool, error) {
	known, _ := config.HarnessOf(k.ID)
	env, err := e.env()
	if err != nil {
		return harness.Site{}, false, fmt.Errorf("read the login shell's environment, for its %s: %w", cmp.Or(known.HomeEnv, model.HarnessWord(k.ID)), err)
	}
	found := tmux.OnPath(lookupEnv(env, "PATH"), known.Command)
	if len(found) == 0 && !known.Always {
		return harness.Site{}, false, nil
	}
	userHome, err := e.userHome()
	if err != nil {
		return harness.Site{}, false, fmt.Errorf("find the home directory: %w", err)
	}
	in := func(getenv func(string) string) string {
		return k.Hooks.In(harness.Place{Getenv: getenv, UserHome: userHome, OnHost: true})
	}
	s := e.site(in(func(name string) string { return lookupEnv(env, name) }))
	// A harness makes its default home alone, never one a variable names.
	s.MakesHome = e.starting && s.In == in(func(string) string { return "" })
	if len(found) > 0 {
		s.Bin = found[0]
	}
	return s, true, nil
}

func (e *hooksEdit) site(in string) harness.Site { return hostSite(e.Home, in, e.now()) }

// hostSite is in, a place on a host, where hooks run h's attn.
func hostSite(h home.Home, in string, now time.Time) harness.Site {
	return harness.Site{In: in, Attn: h.Bin(), OnHost: true, Backups: h.BackupsDir(), Now: now}
}

func isPlugin(k harness.Kind) bool { return model.HarnessFactsOf(k.ID).Plugin }

// alwaysRun reports whether attn runs harness id whatever config.yaml says.
func alwaysRun(id string) bool {
	known, _ := config.HarnessOf(id)
	return known.Always
}

// refreshPlugin brings k's plugin up to this build's, where rec says attn put
// one in and it runs h's attn still, reporting whether that changed it. Hooks
// that aren't a plugin run attn by its path alone, so a build changes nothing
// of them.
func refreshPlugin(h home.Home, rec hostinstall.Record, k harness.Kind, now time.Time) (bool, error) {
	was := rec.HooksOf(k.ID)
	s := hostSite(h, was.In, now)
	if !isPlugin(k) || was.Hooks != hostinstall.HooksAttn || model.HooksHeldWords(k.ID) != "" || !k.Hooks.Stand(s).In {
		return false, nil
	}
	put, err := k.Hooks.Put(s)
	return put.Changed, err
}

// recordUnrecorded adds to rec the hooks that run h's attn in a harness rec
// says nothing of, as an install by an attn that didn't know the harness
// leaves them, so attn host remove still takes them out. It looks where env
// puts them. Every attn that kept a record knew the harness attn always runs.
func recordUnrecorded(h home.Home, rec *hostinstall.Record, getenv func(string) string, now time.Time) {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return
	}
	for _, k := range adapter.Kinds {
		if alwaysRun(k.ID) || rec.HooksOf(k.ID).Hooks != "" {
			continue
		}
		in := k.Hooks.In(harness.Place{Getenv: getenv, UserHome: userHome, OnHost: true})
		if k.Hooks.Stand(hostSite(h, in, now)).In {
			rec.SetHooks(k.ID, hostinstall.HooksRecord{Hooks: hostinstall.HooksAttn, In: in})
		}
	}
}

// check refuses on macOS, where attn install hooks edits the hooks, in a home
// that isn't attn's or is a daemon's.
func (o HooksOptions) check() error {
	if o.goos == "darwin" {
		return fmt.Errorf("%w: on a Mac, attn install hooks puts attn's hooks in", ErrHooksRefused)
	}
	if err := o.Home.Check(); err != nil {
		return fmt.Errorf("%w: %w", ErrHooksRefused, err)
	}
	if _, err := os.Stat(o.Home.DB()); err == nil {
		return fmt.Errorf("%w: %s is a daemon's home (attn.db): attn install hooks puts its hooks in there", ErrHooksRefused, o.Home.Path)
	}
	return nil
}

// knowsAll refuses a harness attn here doesn't know.
func (o HooksOptions) knowsAll() error {
	for _, id := range o.Harnesses {
		if _, ok := adapter.Kinds.Get(id); !ok {
			return fmt.Errorf("%w: attn here knows no harness %q", ErrHooksRefused, id)
		}
	}
	return nil
}
