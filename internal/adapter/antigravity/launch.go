package antigravity

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/shellenv"
	"github.com/samsar/attn/internal/textutil"
)

var (
	_ harness.Arguments = (*Adapter)(nil)
	_ harness.Ending    = (*Adapter)(nil)
	_ harness.Restarts  = (*Adapter)(nil)
	_ harness.Moves     = (*Adapter)(nil)
)

// howToFind ends a sentence on an agy attn can't find with where it looks.
const howToFind = "ATTN_AGY_BIN, config.yaml's harnesses: antigravity: path:, or agy on PATH"

// homeName is agy's home in yours, where it isn't told another.
const homeName = ".gemini"

// Launch returns the command that resumes spec's conversation, or begins one, with
// what of spec's arguments suits that, in spec's environment as LaunchEnv gives it.
// agy names a conversation itself, so there is none to begin under an id
// (RunSpec.Begin). It refuses, wrapping node.ErrCantStart, an agy it can't find (on a
// host node.ErrNotInstalled), one from before those attn has looked at, and one that
// would keep its conversations where attn doesn't look; and a first message
// (RunSpec.Prompt).
//
// Of its own it gives agy which conversation to open and noServer, and nothing that
// has agy ask you less than your settings do.
func (a *Adapter) Launch(spec node.RunSpec) (harness.Command, error) {
	if err := spec.NoPrompt(a.Name()); err != nil {
		return harness.Command{}, err
	}
	path := a.Path()
	if err := a.cantRun(path); err != nil {
		return harness.Command{}, err
	}
	env := LaunchEnv(spec.Env)
	if home := homeOf(env); home != "" && a.cfg.Home != "" && !a.sameFolder(home, a.cfg.Home) {
		return harness.Command{}, fmt.Errorf("%w: %s", node.ErrCantStart, a.wrongHome(home))
	}
	args, says := Start(spec.Args), ""
	if spec.Resume != "" {
		var on string
		on, says = a.modelOn(spec.Resume, spec.Args)
		args = Resume(spec.Resume, spec.Args, on)
	}
	return harness.Command{Argv: append([]string{path}, args...), Env: env, Says: says}, nil
}

// checkModel is what a card says of an agent that can be back on another model than the
// one it had.
const checkModel = "check its model"

// cantRun is why attn starts no agy at path, nil where it does. A version that
// isn't known yet, as agy can take a while to say it, is no reason.
func (a *Adapter) cantRun(path string) error {
	if path == "" {
		return a.missing("agy")
	}
	_, err, _ := a.starting.Do(path, func() (any, error) {
		return looks.Do(context.Background(), a.starts, path, func() (fs.FileInfo, error) { return a.cfg.Stat(path) })
	})
	switch {
	case looks.Unanswered(err):
		return fmt.Errorf("%w: the folder of %s doesn't answer in time: try again in a moment", node.ErrCantStart, path)
	case err != nil:
		return a.missing("agy at " + path)
	}
	version := a.InstalledVersion(path)
	if order, ok := model.CompareVersions(version, OldestVersion); ok && order < 0 {
		return fmt.Errorf("%w: attn starts agy %s or later, and %s is %s: run agy update", node.ErrCantStart, OldestVersion, path, version)
	}
	return nil
}

// missing is why attn starts no agy where it can't find what.
func (a *Adapter) missing(what string) error {
	if a.cfg.OnHost {
		return node.ErrNotInstalled
	}
	return fmt.Errorf("%w: attn can't find %s: %s", node.ErrCantStart, what, howToFind)
}

// wrongHome says why attn starts no agy that would keep its conversations in home, which
// isn't the one attn reads, and what to do about it: first on a host, whose words are cut
// to a length.
func (a *Adapter) wrongHome(home string) string {
	if a.cfg.OnHost {
		return fmt.Sprintf("leave HOME in the login shell there as your account has it: attn reads Antigravity's home %s, and an agy started there would keep its sessions in %s", a.cfg.Home, home)
	}
	return fmt.Sprintf("attn's daemon reads Antigravity's home %s, and yours here is %s, whose sessions it wouldn't see: restart the daemon with yours", a.cfg.Home, home)
}

// homeOf is the home of an agy run in env, "" where env doesn't say.
func homeOf(env []string) string {
	home := shellenv.Value(env, "HOME")
	if home == "" {
		return ""
	}
	return filepath.Join(home, homeName)
}

// sameFolder reports whether one and other are one folder. Two that can't be looked
// at go by their names. other is attn's home in every call, so one alone names the look.
func (a *Adapter) sameFolder(one, other string) bool {
	if filepath.Clean(one) == filepath.Clean(other) {
		return true
	}
	look := func() (bool, error) {
		its, err := a.cfg.Stat(one)
		if err != nil {
			return false, err
		}
		ours, err := a.cfg.Stat(other)
		return err == nil && os.SameFile(its, ours), err
	}
	same, err, _ := a.starting.Do(one, func() (any, error) { return looks.Do(context.Background(), a.starts, one, look) })
	return err == nil && same == any(true)
}

// modelOn is the model to resume conversation id on, for an agent started with args, ""
// to leave agy to choose, and what its card says of that. agy keeps no model for a
// conversation: with none named it goes by your settings, whatever the conversation had.
// So attn names the one its last reply came from, or before any reply the one you gave.
// Where it can't tell, it names none and says so: agy passes over a name it doesn't know,
// and says that in its log alone.
//
// A subagent's replies are in a transcript of its own, never in its agent's. For one
// whose conversation you opened yourself, the last reply there counts as any other's.
func (a *Adapter) modelOn(id string, args []string) (on, says string) {
	ran, err := a.transcripts.ran(context.Background(), id)
	on = ran
	given, effort := valueOf(args, "--model"), valueOf(args, "--effort")
	switch {
	case ran == "":
		on = given
	case orchestrates(given) && !orchestrates(ran):
		// Its replies may come from the models beneath it: to name one would end it.
		on, says = given, checkModel
	case effort != "" && !strings.HasSuffix(ran, "-"+effort):
		// An --effort counts for more than the level a model's name ends in. It is given
		// again, as all you gave is, and you may have chosen another since.
		says = checkModel
	}
	if err == nil && strings.HasPrefix(on, "-") {
		// agy could take it for an option, one that has it ask you less among them.
		err = errors.New("its name begins with a dash")
	}
	if err != nil {
		a.cfg.Log.Info("resuming an Antigravity agent without naming a model, as attn can't tell which it had: agy chooses one", "err", err)
		return "", checkModel
	}
	return on, says
}

// orchestrates reports whether name, either of the two agy has for a model, is an
// Orchestrator's, which has other models do the work.
func orchestrates(name string) bool {
	return strings.Contains(strings.ToLower(name), "orchestrator")
}

// ran is the model that the last reply of conversation id came from, in the words of its
// transcript, which agy's --model takes; "" while it has none. It fails where attn can't
// tell: the transcript can't be read, or as much of it as one read takes has no reply.
func (t *transcripts) ran(ctx context.Context, id string) (string, error) {
	name, err := ask(ctx, t, id, func(ctx context.Context) (name string, err error) {
		s, err := t.transcript(id)
		if err != nil {
			return "", err
		}
		defer func() { err = errors.Join(err, s.Close()) }()
		if name, err = s.lastModel(ctx, s.end); err == nil && name == "" && s.end >= scanBytes {
			err = errors.New("no reply in the last of its transcript")
		}
		return name, err
	})
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return textutil.Clean(name, nameRunes), err
}

// Inherited returns the names of env's variables that tie a process to the agy
// session whose command started it.
func Inherited(env []string) []string {
	var names []string
	for _, kv := range env {
		if name, _, _ := strings.Cut(kv, "="); Kind.Env.Session(name) {
			names = append(names, name)
		}
	}
	return names
}

// LaunchEnv returns env as an agy attn starts gets it: without what ties it to the
// session that asked for it (Inherited).
func LaunchEnv(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return Kind.Env.Session(name)
	})
}

// Carried returns what attn keeps of argv, the command line of an agy with a session
// of its own; nil for any other.
func (*Adapter) Carried(argv []string) []string {
	if !Matches(argv) {
		return nil
	}
	return Carried(argv[1:])
}

// CarriedArgs is the package's Carried, for harness.Arguments.
func (*Adapter) CarriedArgs(args []string) []string { return Carried(args) }

// Inherited is the package's Inherited, for harness.Arguments.
func (*Adapter) Inherited(env []string) []string { return Inherited(env) }

// Refuses is the package's Refuses, for harness.Arguments.
func (*Adapter) Refuses(args []string) string { return Refuses(args) }

// End is SIGTERM, which ends an agy with its terminal's modes put back.
func (*Adapter) End() (syscall.Signal, time.Duration) { return syscall.SIGTERM, exitWait() }

// Restarts: an agy keeps running what an update has put another in place of, and the new
// one goes on with its conversation. Launch starts that at agy's own path, whatever file
// the old one runs.
func (*Adapter) Restarts() {}

// Moves says why a session started as argv can't be moved, as by an option that a
// resume wouldn't give back (Loses).
func (*Adapter) Moves(argv []string) string {
	if !Matches(argv) {
		return "attn can't tell how its Antigravity was started"
	}
	if option := Loses(argv[1:]); option != "" {
		return "it was started with " + option + ", which attn starts no Antigravity with, so moving it would lose that"
	}
	return ""
}
