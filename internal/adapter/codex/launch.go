package codex

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/node"
)

// howToFind ends a sentence on a Codex attn can't find with where it looks.
const howToFind = "ATTN_CODEX_BIN, config.yaml's harnesses: codex: path:, or codex on PATH"

// Launch returns the command that resumes spec's conversation, or begins one,
// with what of spec's arguments suits that, in spec's environment as LaunchEnv
// gives it. Codex names its threads itself, so one to begin under an id
// (RunSpec.Begin) begins under another. It refuses, wrapping node.ErrCantStart,
// a Codex it can't find, and one that would keep its sessions where attn doesn't
// look.
func (a *Adapter) Launch(spec node.RunSpec) (harness.Command, error) {
	path := a.Path()
	if path == "" {
		return harness.Command{}, fmt.Errorf("%w: attn can't find codex: %s", node.ErrCantStart, howToFind)
	}
	if _, err := os.Stat(path); err != nil {
		return harness.Command{}, fmt.Errorf("%w: attn can't find codex at %s: %s", node.ErrCantStart, path, howToFind)
	}
	args, env := Start(spec.Args), LaunchEnv(spec.Env)
	if spec.Resume != "" {
		args = Resume(spec.Resume, spec.Args)
	}
	if home := homeOf(env, spec.Dir); home != "" && a.cfg.Home != "" && !sameFolder(home, a.cfg.Home) {
		if spec.Resume == "" && spec.Begin == "" {
			return harness.Command{}, fmt.Errorf("%w: attn's daemon reads Codex's home %s, and yours here is %s, whose sessions it wouldn't see: start it with %s=%s, or restart the daemon with yours",
				node.ErrCantStart, a.cfg.Home, home, homeEnv, a.cfg.Home)
		}
		// An agent attn has already: its thread is in the home attn reads.
		env = append(slices.DeleteFunc(env, func(kv string) bool { return strings.HasPrefix(kv, homeEnv+"=") }), homeEnv+"="+a.cfg.Home)
	}
	return harness.Command{Argv: append([]string{path}, args...), Env: env}, nil
}

// homeOf is the home of a Codex run in env and dir, "" where env doesn't say.
func homeOf(env []string, dir string) string {
	var home, user string
	for _, kv := range env {
		switch name, value, _ := strings.Cut(kv, "="); name {
		case homeEnv:
			home = value
		case "HOME":
			user = value
		}
	}
	switch {
	case home == "" && user == "":
		return ""
	case home == "":
		return filepath.Join(user, ".codex")
	case !filepath.IsAbs(home):
		return filepath.Join(dir, home)
	}
	return home
}

func sameFolder(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	at, err := os.Stat(a)
	if err != nil {
		return false
	}
	other, err := os.Stat(b)
	return err == nil && os.SameFile(at, other)
}

// plainOutput is what Codex sets for the commands it runs, so that they print
// plain text and wait at no pager. It sets TERM and COLORTERM too, which a pane
// has of its own, and a UTF-8 locale, which does no harm.
var plainOutput = []string{"NO_COLOR=1", "PAGER=cat", "GIT_PAGER=cat", "GH_PAGER=cat"}

// Inherited returns the names of env's variables that tie a process to the
// Codex session whose command started it, plainOutput's among them; none where
// no session did.
func Inherited(env []string) []string {
	var session, plain []string
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		switch {
		case Kind.Env.Session(name):
			session = append(session, name)
		case slices.Contains(plainOutput, kv):
			plain = append(plain, name)
		}
	}
	if session == nil {
		return nil
	}
	return append(session, plain...)
}

// LaunchEnv returns env as a Codex attn starts gets it: without what ties it to
// the session that asked for it (Inherited).
func LaunchEnv(env []string) []string {
	inherited := Inherited(env)
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains(inherited, name)
	})
}

// Carried returns what attn keeps of argv, a Codex TUI's command line; nil for
// any other command line.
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
