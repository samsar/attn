package antigravity

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
)

// attn's plugin is a folder of its own beside agy's others, config/plugins/attn
// in agy's home: plugin.json, by which agy knows a plugin, and hooks.json, what
// it runs. agy takes them up at a session's next prompt, with nothing for you to
// approve. attn writes nothing else there, and never a folder of that name that
// holds anything it didn't write.

// Kind is Antigravity's CLI as attn knows it whether or not one runs. No
// variable says where agy keeps its things.
var Kind = harness.Kind{
	ID:     ID,
	Env:    harness.Env{Session: func(name string) bool { return slices.Contains(sessionEnv, name) }},
	Hooks:  pluginFolder{},
	SignIn: signInOn(runtime.GOOS),
	Shares: Shares,
}

// sessionEnv are the variables that tie what a session runs to it, the address
// and the token of its own server among them, by agy's docs and its binary
// (1.6.4).
var sessionEnv = []string{
	"ANTIGRAVITY_CONVERSATION_ID", "ANTIGRAVITY_ROOT_CONVERSATION_ID", "ANTIGRAVITY_TRAJECTORY_ID", "ANTIGRAVITY_PROJECT_ID",
	"ANTIGRAVITY_LS_ADDRESS", "ANTIGRAVITY_CSRF_TOKEN", "ANTIGRAVITY_LS_VERSION", "ANTIGRAVITY_AGENT", "ANTIGRAVITY_AGENTAPI_EXE",
	"ANTIGRAVITY_SOURCE_METADATA", "ANTIGRAVITY_EXECUTABLE_DATA_DIR", "ANTIGRAVITY_APP_DATA_DIR", "ANTIGRAVITY_PERM_GRANTS",
	"ANTIGRAVITY_PLUGIN_CLI_TOKEN", "ANTIGRAVITY_PLUGIN_CLI_CONFIG_DIR",
}

// OldestVersion is the oldest agy attn puts its plugin in: the oldest whose
// records and hooks were looked at. Before 1.5.30 a hook's {} could refuse a
// tool call.
const OldestVersion = "1.6.3"

// Enable is what you do once you have turned attn's plugin off in agy.
const Enable = "run agy plugin enable attn"

// ErrNoHome: agy, which makes its home as it first runs, has none yet.
var ErrNoHome = errors.New("no Antigravity home")

// ErrTooOld: attn's plugin needs a later agy.
var ErrTooOld = errors.New("agy is too old for attn's plugin")

// ErrNotAttns: the plugin's folder holds something attn didn't write, which
// attn leaves alone.
var ErrNotAttns = errors.New("holds files attn didn't write")

// pluginFolder puts attn's plugin in agy.
type pluginFolder struct{}

func (pluginFolder) In(p harness.Place) string {
	return filepath.Join(p.UserHome, ".gemini", "config", "plugins")
}

func (pluginFolder) Path(in string) string { return filepath.Join(in, pluginName) }

// Put writes the plugin. It never makes agy's home (Site.MakesHome): agy does, as
// it first runs.
func (h pluginFolder) Put(s harness.Site) (harness.Edit, error) {
	dir, home := h.Path(s.In), filepath.Dir(filepath.Dir(s.In))
	files, err := PluginFiles(s.Attn)
	if err != nil {
		return harness.Edit{}, err
	}
	there, err := lookIn(dir)
	switch {
	case err != nil:
		return harness.Edit{}, err
	case s.OnHost && (there.foreign || len(there.files) > 0 && !there.runs(s.Attn)):
		return harness.Edit{Theirs: true}, nil
	case there.foreign:
		return harness.Edit{}, fmt.Errorf("%s %w: attn leaves it as it is", dir, ErrNotAttns)
	case there.same(files):
		return harness.Edit{Did: "its plugin already installed in " + dir}, nil
	}
	switch _, err := os.Stat(home); {
	case !errors.Is(err, fs.ErrNotExist):
	case s.OnHost:
		return harness.Edit{NoHome: true}, nil
	default:
		return harness.Edit{}, fmt.Errorf("%w at %s: run agy once, then attn install hooks again", ErrNoHome, home)
	}
	if err := newEnough(s.Bin, s.OnHost); err != nil {
		return harness.Edit{}, err
	}
	if s.Dry {
		return harness.Edit{Changed: true}, nil
	}
	if err := writePlugin(s.In, files); err != nil {
		return harness.Edit{}, err
	}
	return harness.Edit{
		Changed: true, Did: "installed its plugin in " + dir,
		Next:    "Each Antigravity session runs it from its next prompt on; attn uninstall hooks takes it out.",
		Reports: "its plugin in Antigravity reports to the attn home of each session's environment",
	}, nil
}

// newEnough asks the agy at bin its version, "" where none is found, and says
// what to do about one that attn's plugin can't go in. On a host an agent may be
// waiting to start, so it asks for versionWait at most: the next start asks again.
func newEnough(bin string, onHost bool) error {
	const only = "attn puts its plugin only in an agy whose version it knows"
	if bin == "" {
		return errors.New("agy isn't on your PATH, and " + only)
	}
	ctx := context.Background()
	if onHost {
		short, cancel := context.WithTimeout(ctx, versionWait)
		defer cancel()
		ctx = short
	}
	version, err := versionOf(ctx, procutil.Run, bin)
	if err != nil {
		return fmt.Errorf("%s, and %s didn't say its own: %w", only, bin, err)
	}
	if order, ok := model.CompareVersions(version, OldestVersion); !ok || order < 0 {
		return tooOld{fmt.Sprintf("attn's plugin needs agy %s or later, and %s is %s: run agy update, then attn install hooks again", OldestVersion, bin, version)}
	}
	return nil
}

// tooOld is ErrTooOld, saying which agy it is and what to do.
type tooOld struct{ why string }

func (e tooOld) Error() string      { return e.why }
func (tooOld) Is(target error) bool { return target == ErrTooOld }

// Take takes attn's files out, then the folders attn made for them that are left
// empty. Anything else there stays.
func (h pluginFolder) Take(s harness.Site) (harness.Edit, error) {
	dir := h.Path(s.In)
	there, err := lookIn(dir)
	if err != nil {
		return harness.Edit{}, err
	}
	if s.OnHost && !there.runs(s.Attn) {
		return harness.Edit{}, nil // another's has replaced it since
	}
	if err := removePlugin(s.In, there); err != nil {
		return harness.Edit{}, err
	}
	if len(there.attns) == 0 {
		return harness.Edit{}, nil
	}
	return harness.Edit{Changed: true, Did: "removed its plugin from " + dir}, nil
}

// Stand says whether attn's plugin there runs s.Attn, and whether you turned it
// off in agy.
func (h pluginFolder) Stand(s harness.Site) harness.Stand {
	there, err := lookIn(h.Path(s.In))
	switch {
	case err != nil, there.foreign, !there.runs(s.Attn):
		return harness.Stand{}
	case turnedOff(s.In, there.files[manifestFile], there.files[hooksFile]):
		return harness.Stand{In: true, Waiting: Enable}
	}
	return harness.Stand{In: true}
}

// HooksWaiting is what turns attn's plugin on again where you turned it off in
// agy, as of the last HooksInstalled.
func (a *Adapter) HooksWaiting() string {
	if a.plugin.off.Load() {
		return Enable
	}
	return ""
}

// HooksUnsure is "": agy's own files say whether it runs attn's plugin.
func (*Adapter) HooksUnsure() string { return "" }
