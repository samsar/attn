package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/adapter/antigravity"
	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/loginitem"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/textutil"
)

type verdict int

const (
	pass verdict = iota
	warn         // attn works, with less than it could
	fail         // something attn needs is broken
)

func (v verdict) glyph() string {
	return [...]string{"✓", "!", "✗"}[v]
}

type finding struct {
	verdict verdict
	topic   string
	text    string
	fix     model.Fix
}

// fixedBy is f with the command that puts it right, which anyone, an agent
// too, can run.
func (f finding) fixedBy(command string) finding {
	f.fix = model.Fix{Command: command, By: model.FixAnyone}
	return f
}

// fixedByYou is f with what puts it right that only a person can do: a sign-in,
// or saying that a CLI may run attn's hooks. command is "" for no one command.
func (f finding) fixedByYou(command string) finding {
	f.fix = model.Fix{Command: command, By: model.FixPerson}
	return f
}

// putHooks is the command that puts attn's hooks everywhere they go.
const putHooks = "attn install hooks"

func newDoctorCmd(d deps) *cobra.Command {
	var (
		host   string
		asJSON bool
	)
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check that attn can see your Claude sessions, and that their hooks reach it",
		Long: `Check what attn depends on, and say how to fix what isn't right: that attn on
your PATH is this one (Claude's hooks run it from there), that its hooks
are installed in Claude's settings, the harnesses attn runs and which is
the default, that claude is found and where from, and, where
OpenCode is installed, its version, its database, and attn's plugin in it with
the servers and TUIs it hears from, and where Codex is, its
version, whether attn can read its sessions, and whether Codex runs attn's
hooks, which doctor asks it (codex app-server, which starts no session),
and where Antigravity is, its version, whether attn can read its
conversations, and attn's plugin in it; how the daemon and the hook events
reaching it are doing, how long Claude keeps a transcript nobody uses and
what attn copies of those it deletes, and the tmux attn new starts agents
in, with attn's own tmux server; whether Claude is signed in (it runs claude auth
status, reading only whether and how); and, where the daemon runs, the
chief of staff (running, off, or why it can't start, and its shift
change), its errands (off, on, paused and why, and today's count against
the cap), and each host in config.yaml (connected, or its state and
why), with its OpenCode, Codex and Antigravity where this machine's are on:
the version, the accounts connected or the sign-in, and attn's plugin or
hooks. It changes nothing, though on Linux it may unpack attn's own tmux
into attn's home, and never starts the daemon, a tmux server or OpenCode.
It exits 1 when something is broken.

--json answers in JSON instead, {"findings": [{"verdict", "topic",
"text", "fix"}]}, each verdict pass, warn or fail, and fix, where there is
one, the command that puts it right and by whom: anyone, an agent too, or a
person alone. It answers within 9 seconds, a check still waiting by then
saying so, and exits 0 once it has. The daemon runs it so for attn mcp's
doctor.

--host <name> checks a host instead: how attn reaches it, its node's
build and how it is kept, and the last gap in its log, then, for an ssh
host, what the host has for agents, as attn node doctor says there (its
login shell, each tmux, Claude and its sign-in, attn's hooks, git, disk,
OpenCode with its accounts and attn's plugin, and, where this machine's is on,
Codex with its sign-in and attn's hooks, and Antigravity with its sign-in).
It changes nothing there either, but that Antigravity, asked so, notes where
a keyring didn't answer, and then passes it over for about an hour.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if asJSON && host != "" {
				return usageError{fmt.Errorf("--json answers for this machine alone: attn doctor --host %s answers in words", host)}
			}
			var findings []finding
			if host != "" {
				var err error
				if findings, err = diagnoseHost(cmd.Context(), d, host); err != nil {
					return err
				}
			} else {
				if asJSON {
					return answerJSON(cmd.Context(), d)
				}
				findings = diagnose(cmd.Context(), d)
				if err := printFindings(d.stdout, findings); err != nil {
					return err
				}
			}
			for _, f := range findings {
				if f.verdict == fail {
					return exitCode(exitFailure)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&host, "host", "", "check this host, by its name in config.yaml, instead of this machine")
	cmd.Flags().BoolVar(&asJSON, "json", false, "answer in JSON, exiting 0 once answered, as the daemon reads it")
	return cmd
}

// Bounds on doctor's checks.
const (
	// jsonTimeout bounds attn doctor --json, which the daemon stops at 12s:
	// its checks stop their own processes as it runs out, so none outlives
	// the answer, and it answers with what it found.
	jsonTimeout = 9 * time.Second
	// signInTimeout bounds asking a harness for its sign-in, so one that hangs
	// costs what is said of that alone.
	signInTimeout = 5 * time.Second
)

// doctorAnswer is findings as attn doctor --json answers them, each that isn't
// right with what fixes it.
func doctorAnswer(findings []finding) any {
	out := struct {
		Findings []model.Finding `json:"findings"`
	}{[]model.Finding{}}
	for _, f := range findings {
		if f.text == "" {
			continue
		}
		said := model.Finding{Verdict: verdictWords[f.verdict], Topic: f.topic, Text: f.text}
		if f.fix.By != "" {
			said.Fix = &f.fix
		}
		out.Findings = append(out.Findings, said)
	}
	return out
}

// answerJSON writes what diagnose finds within jsonTimeout, as JSON.
func answerJSON(ctx context.Context, d deps) error {
	ctx, cancel := context.WithTimeout(ctx, jsonTimeout)
	defer cancel()
	return json.NewEncoder(d.stdout).Encode(doctorAnswer(diagnose(ctx, d)))
}

// diagnoseHost prints, and returns, what attn finds of host: on this Mac,
// how it reaches the host, its node's build and how it is kept, and its
// log's last gap; then what the host has for agents, as its doctor says
// there through attn's ssh connection, for an ssh host. An exec host has
// no such connection: its doctor is attn node doctor, run in its home. A
// host of a provider this build lacks is reached by no side at all, nor is
// a provider's machine that isn't running, so the doctor wakes none.
func diagnoseHost(ctx context.Context, d deps, name string) ([]finding, error) {
	h, err := home.Resolve()
	if err != nil {
		return nil, err
	}
	r, err := d.hostReach(ctx, h, name)
	lacking, lacks := errors.AsType[*lackingError](err)
	asleep, held := errors.AsType[*notRunningError](err)
	exec := errors.Is(err, errExecHost)
	if err != nil && !lacks && !exec && !held {
		return nil, err
	}
	_, c, err := d.connect(ctx)
	if err != nil {
		return nil, err
	}
	hosts, err := c.Hosts(ctx)
	if err != nil {
		return nil, err
	}
	j := slices.IndexFunc(hosts.Hosts, func(x model.Host) bool { return x.Name == name })
	if j < 0 {
		return nil, fmt.Errorf("the daemon doesn't hold %s yet: attn daemon restart reads config.yaml again", name)
	}
	mac := reachFindings(hosts.Hosts[j])
	if !lacks {
		mac = append(mac, machineFindings(hosts.Hosts[j])...)
	}
	switch {
	case asleep != nil:
		mac = append(mac, finding{verdict: warn, topic: "doctor", text: "attn doesn't reach " + name + " to ask its doctor: " + asleep.why})
		return mac, printFindings(d.stdout, mac)
	case lacks:
		mac = append(mac, finding{verdict: fail, topic: "provider", text: fmt.Sprintf("%s is %s's machine %s; this build has no provider %s",
			name, lacking.host.Provider, lacking.host.Machine, lacking.host.Provider)})
		return mac, printFindings(d.stdout, mac)
	case exec:
		mac = append(mac, finding{verdict: warn, topic: "doctor", text: "an exec host: attn node doctor, run in its home where its node runs, says what it has for agents"})
		return mac, printFindings(d.stdout, mac)
	}
	dest, err := r.destination()
	if err != nil {
		return nil, err
	}
	side, err := d.host(h, name, target{dest: dest, shown: r.shown()})
	if err != nil {
		if perr := printFindings(d.stdout, mac); perr != nil {
			return nil, perr
		}
		return nil, err
	}
	there := hostDoctor(ctx, side, askedOf(d.harnessesThere(h)))
	width := topicWidth(mac, there)
	if err := printTable(d.stdout, width, mac); err != nil {
		return nil, err
	}
	fmt.Fprintf(d.stdout, "on %s:\n", name)
	return append(mac, there...), printTable(d.stdout, width, there)
}

func diagnose(ctx context.Context, d deps) []finding {
	h, err := home.Resolve()
	if err != nil {
		return []finding{{verdict: fail, topic: "home", text: err.Error()}}
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return []finding{{verdict: fail, topic: "home", text: fmt.Sprintf("find the home directory: %v", err)}}
	}
	exists, s, problems := config.Check(h.Config(), keys.Defaults(state.Actions()))
	cfg, read := config.HarnessesIn(h.Config())
	st, running := daemonStatus(ctx, d, h)
	installed, server := checkTmux(ctx, d.tmux(h))
	c := d.newClient(h.Socket())
	desk, errands := checkChief(ctx, c, running)
	look := macLook{cfg: cfg, userHome: userHome, st: st, running: running}
	if h.Check() == nil {
		look.attnHome = h.Path
	}
	harnesses, kept := checkEach(ctx, d, look,
		checkHarnesses(ctx, d, h, userHome, cfg, read, st, running))
	findings := append([]finding{checkPath(d)}, harnesses...)
	findings = append(findings,
		checkDaemon(h, st, running),
		checkLogin(ctx, d, h),
		checkClients(st, running, d.now()),
		checkHookEvents(st, running, d.now()),
	)
	findings = append(findings, kept...)
	findings = append(findings,
		checkSearch(st, running, d.now()),
		checkKeys(h, exists, s, problems),
		installed,
		server,
		desk,
		errands,
	)
	return append(findings, checkHosts(ctx, c, running)...)
}

// checkTmux checks the tmux attn new runs agents in, and attn's own tmux
// server. Neither check starts anything. Without a recent enough tmux,
// everything but attn new still works.
func checkTmux(ctx context.Context, srv tmuxServer) (installed, server finding) {
	b, findErr := srv.Find(ctx)
	if findErr != nil {
		installed = finding{verdict: warn, topic: "tmux", text: findErr.Error()}
	} else {
		installed = finding{verdict: pass, topic: "tmux", text: fmt.Sprintf("tmux %s, %s, for the agents attn new starts", b.Version, b.Path)}
	}
	l, err := srv.List(ctx)
	switch {
	case errors.Is(err, tmux.ErrNoServer):
		return installed, finding{verdict: pass, topic: "hosted", text: "attn's tmux server isn't running; attn new starts it"}
	case err != nil:
		return installed, finding{verdict: warn, topic: "hosted", text: "can't list attn's tmux server: " + err.Error()}
	}
	text := fmt.Sprintf("attn's tmux server, pid %d, tmux %s: %s", l.PID, l.Version, count(len(l.Sessions), "agent"))
	switch {
	case l.Client.Gone != "":
		return installed, finding{verdict: warn, topic: "hosted", text: fmt.Sprintf("%s. The tmux that started it, %s, can't be used, so attn attaches with %s, which it may refuse; "+
			"once its agents have ended, the next attn new starts the server with the tmux installed now", text, l.Client.Gone, l.Client.Path)}

	case findErr == nil && l.Version != b.Version.Name:
		text += fmt.Sprintf("; it keeps tmux %s until its agents have ended, when the next attn new starts %s", l.Version, b.Version)
	}
	return installed, finding{verdict: pass, topic: "hosted", text: text}
}

func printFindings(w io.Writer, findings []finding) error {
	return printTable(w, topicWidth(findings), findings)
}

// printTable prints findings, each topic padded to width, so tables
// printed apart line up.
func printTable(w io.Writer, width int, findings []finding) error {
	var b strings.Builder
	for _, f := range findings {
		if f.text != "" {
			fmt.Fprintf(&b, "%s %-*s  %s\n", f.verdict.glyph(), width, f.topic, f.text)
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// topicWidth is the width of the widest topic among lists' findings that
// print.
func topicWidth(lists ...[]finding) int {
	width := 0
	for _, findings := range lists {
		for _, f := range findings {
			if f.text != "" {
				width = max(width, utf8.RuneCountInString(f.topic))
			}
		}
	}
	return width
}

// checkPath checks that `attn` on PATH is this attn. Claude's hooks run it
// from the PATH of the shell a session started from, usually this one's.
func checkPath(d deps) finding {
	if err := checkOnPath(d); err != nil {
		return finding{verdict: fail, topic: "attn", text: err.Error()}.fixedByYou("")
	}
	self, err := d.self()
	if err != nil {
		return finding{verdict: fail, topic: "attn", text: err.Error()}
	}
	onPath, _ := whichAttn(d)
	text := onPath.Path + " on your PATH is this attn"
	if onPath.Path != self.Path {
		text += " (" + self.Path + ")"
	}
	return finding{verdict: pass, topic: "attn", text: text}
}

// checkHooks checks that Claude's settings at path run all of attn's hooks
// and don't turn hooks off.
func checkHooks(path string) finding {
	b, err := os.ReadFile(path)
	return hooksFinding(path, b, err, "attn install hooks")
}

// hooksFinding says whether b, Claude's settings at path as read (readErr
// for one that couldn't be), runs all of attn's hooks and leaves hooks on;
// fix is the command that puts them there.
func hooksFinding(path string, b []byte, readErr error, fix string) finding {
	if readErr != nil && !errors.Is(readErr, fs.ErrNotExist) {
		return finding{verdict: fail, topic: "hooks", text: fmt.Sprintf("can't read %s: %v", path, readErr)}
	}
	r, err := claude.InspectSettings(b)
	switch {
	case err != nil:
		return finding{verdict: fail, topic: "hooks", text: fmt.Sprintf("can't read %s: %v", path, err)}
	case r.Disabled:
		return finding{verdict: fail, topic: "hooks", text: path + " turns every hook off (disableAllHooks)"}.fixedByYou("")
	case len(r.Events) == 0:
		return finding{verdict: warn, topic: "hooks", text: fmt.Sprintf("not installed in %s; %s has sessions report their turns as they happen, where the poll sees them every 2 to 15s", path, fix)}.fixedBy(fix)
	}
	missing := missingHooks(r.Events)
	if len(missing) > 0 {
		return finding{verdict: warn, topic: "hooks", text: fmt.Sprintf("installed in %s for %d of %d events, without %v; %s adds them",
			path, len(claude.Hooks)-len(missing), len(claude.Hooks), missing, fix)}.fixedBy(fix)

	}
	return finding{verdict: pass, topic: "hooks", text: fmt.Sprintf("installed in %s (%d events)", path, len(claude.Hooks))}
}

func missingHooks(installed []string) []string {
	have := map[string]bool{}
	for _, e := range installed {
		have[e] = true
	}
	var missing []string
	for _, h := range claude.Hooks {
		if !have[h.Event] {
			missing = append(missing, h.Event)
		}
	}
	return missing
}

// checkClaude says where the daemon's claude comes from (its variable,
// config.yaml, or PATH) and its home when that isn't ~/.claude. A set path
// that isn't an executable file is a warning naming where it was set.
func checkClaude(d deps, inst config.Install, userHome string) finding {
	elsewhere := ""
	if filepath.Clean(inst.Home) != filepath.Join(userHome, ".claude") {
		elsewhere = fmt.Sprintf("; its home is %s (%s)", inst.Home, inst.HomeFrom)
	}
	if inst.Path != "" {
		if why := cantRun(inst.Path); why != "" {
			return finding{verdict: warn, topic: "claude", text: fmt.Sprintf("%s, so the daemon can't list your sessions; it is set in %s", why, setIn(inst.PathFrom, "claude"))}
		}
		return finding{verdict: pass, topic: "claude", text: fmt.Sprintf("%s (%s)%s", inst.Path, inst.PathFrom, elsewhere)}
	}
	path, err := d.lookPath(inst.Command)
	if err != nil {
		return finding{verdict: warn, topic: "claude", text: "claude isn't on your PATH, so the daemon can't list your sessions; set ATTN_CLAUDE_BIN to its path, " +
			"or give it in config.yaml (harnesses: claude: path:)"}

	}
	return finding{verdict: pass, topic: "claude", text: fmt.Sprintf("%s (%s)%s", path, inst.PathFrom, elsewhere)}
}

// checkOpenCode reports which opencode attn reads the version of and from
// where, whether it is OpenCode 2 (the only version attn supports), and
// whether its database exists in the shape attn reads. It opens the database
// read-only, as an observation does.
func checkOpenCode(ctx context.Context, d deps, cfg config.Harnesses, userHome string) finding {
	inst := cfg.Install(opencode.ID, d.getenv, userHome)
	path := inst.Path
	if path == "" {
		found, err := d.lookPath(inst.Command)
		if err != nil {
			return finding{verdict: warn, topic: "opencode", text: "opencode isn't on your PATH, so attn can't tell which version is installed; " +
				"set ATTN_OPENCODE_BIN to its path, or give it in config.yaml (harnesses: opencode: path:)"}

		}
		path = found
	}
	if why := cantRun(path); why != "" {
		return finding{verdict: warn, topic: "opencode", text: fmt.Sprintf("%s; it is set in %s", why, setIn(inst.PathFrom, "opencode"))}
	}
	version, err := opencode.InstalledVersion(path), error(nil)
	if version == "" {
		version, err = opencode.VersionOf(ctx, d.runCLI, path)
	}
	text := fmt.Sprintf("%s (%s)", path, inst.PathFrom)
	switch {
	case err != nil:
		text += ", its version unknown: " + err.Error()
	case !opencode.V2(version):
		return finding{verdict: warn, topic: "opencode", text: fmt.Sprintf("%s, OpenCode %s, isn't OpenCode 2, which attn supports alone: upgrade it", text, version)}
	default:
		text += ", OpenCode " + version
	}
	db := opencode.DatabasePath(d.getenv, userHome)
	switch err := opencode.CheckDatabase(ctx, db); {
	case errors.Is(err, opencode.ErrNoDatabase):
		return finding{verdict: warn, topic: "opencode", text: fmt.Sprintf("%s; no database at %s: OpenCode makes it as it first runs", text, db)}
	case errors.Is(err, opencode.ErrNotV2):
		return finding{verdict: warn, topic: "opencode", text: fmt.Sprintf("%s; %v (%s): OpenCode 2 migrates it as it first runs", text, err, db)}
	case err != nil:
		return finding{verdict: warn, topic: "opencode", text: fmt.Sprintf("%s; can't read its database: %v", text, err)}
	}
	return finding{verdict: pass, topic: "opencode", text: fmt.Sprintf("%s; its database %s, OpenCode 2's", text, db)}
}

// checkPlugin checks that attn's plugin in OpenCode's config is the one this
// attn writes, and which servers and TUIs report through it. A TUI started
// before the plugin was written loaded none of it and reports once restarted.
// Fewer TUIs reporting than running, once the daemon has observed OpenCode,
// means a TUI didn't load or run the plugin.
func checkPlugin(d deps, userHome string, st model.Status, running bool) finding {
	ocConfig := opencode.ConfigDir(d.getenv, userHome)
	dir := opencode.PluginDir(ocConfig)
	onPath, _ := whichAttn(d)
	attn, err := filepath.Abs(onPath.Path)
	if err != nil || onPath.Path == "" {
		return finding{verdict: warn, topic: "plugin", text: "attn isn't on your PATH, so doctor can't tell whether attn's plugin in OpenCode is this attn's"}
	}
	files, err := opencode.PluginFiles(attn)
	if err != nil {
		return finding{verdict: fail, topic: "plugin", text: err.Error()}
	}
	inspected, err := opencode.InspectPlugin(ocConfig, files)
	switch {
	case err != nil:
		return finding{verdict: fail, topic: "plugin", text: err.Error()}
	case inspected == opencode.PluginAbsent:
		return finding{verdict: warn, topic: "plugin", text: "not installed in " + dir + ", so attn shows no OpenCode agents: attn install hooks writes it"}.fixedBy(putHooks)
	case inspected == opencode.PluginForeign:
		return finding{verdict: fail, topic: "plugin", text: dir + " holds files attn didn't write, which it leaves as they are: move them, then attn install hooks"}
	case inspected == opencode.PluginOther:
		return finding{verdict: warn, topic: "plugin", text: "installed in " + dir + " by another attn: attn install hooks writes this one's"}.fixedBy(putHooks)
	}
	text := "installed in " + dir
	r, observed := reportingOf(st, running)
	if r != nil {
		text += fmt.Sprintf("; %s and %s report", count(r.Servers, "server"), count(r.TUIs, "TUI"))
	}
	// OpenCode loads a plugin again once its files change, so a TUI that started
	// before this one was written may report all the same.
	tuis, err := d.openCodeTUIs()
	if err != nil || r != nil && observed && r.TUIs >= len(tuis) {
		return finding{verdict: pass, topic: "plugin", text: text}
	}
	if late := tuisBeforePlugin(tuis, ocConfig); len(late) > 0 {
		return finding{verdict: warn, topic: "plugin", text: fmt.Sprintf("%s; the OpenCode TUI on %s started before it was written, so it doesn't report: restart it",
			text, strings.Join(late, ", "))}

	}
	if r != nil && observed {
		return finding{verdict: warn, topic: "plugin", text: fmt.Sprintf("%s; %s, and where one still doesn't report, OpenCode's log says why it didn't load attn's plugin",
			text, plural(len(tuis)-r.TUIs, "OpenCode TUI running doesn't report: restart it", "OpenCode TUIs running don't report: restart them"))}

	}
	return finding{verdict: pass, topic: "plugin", text: text}
}

// reportingOf is how many of OpenCode's processes report, per the running
// daemon, and whether it has observed OpenCode yet (it waits a beat for
// reports as it starts); nil when no daemon or no OpenCode runs.
func reportingOf(st model.Status, running bool) (*model.Reporting, bool) {
	if !running {
		return nil, false
	}
	i := slices.IndexFunc(st.Harnesses, func(hs model.HarnessStatus) bool { return hs.ID == opencode.ID })
	if i < 0 {
		return nil, false
	}
	hs := st.Harnesses[i]
	return hs.Hooks.Reporting, !hs.Poll.LastSuccessAt.IsZero()
}

// tuisBeforePlugin is the ttys of the running OpenCode TUIs that started
// before attn's plugin in ocConfig was written, which may not have loaded it.
func tuisBeforePlugin(tuis []opencode.TUI, ocConfig string) []string {
	written, err := opencode.PluginWritten(ocConfig)
	if err != nil {
		return nil
	}
	var late []string
	for _, t := range tuis {
		if t.Start.Before(written) {
			late = append(late, cmp.Or(strings.TrimPrefix(t.TTY, "/dev/"), fmt.Sprintf("no terminal (pid %d)", t.PID)))
		}
	}
	return late
}

// setIn is where a harness's path was set: its variable, or config.yaml's
// harnesses: <id>: path:.
func setIn(from, id string) string {
	if from == config.FromConfig {
		return "config.yaml (harnesses: " + id + ": path:)"
	}
	return from
}

// cantRun says why path isn't a file attn can run, "" when it is.
func cantRun(path string) string {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return path + " isn't there"
	case err != nil:
		return fmt.Sprintf("can't read %s: %v", path, err)
	case !info.Mode().IsRegular():
		return path + " isn't a file"
	case info.Mode().Perm()&0o111 == 0:
		return path + " isn't executable"
	}
	return ""
}

// checkHarnesses lists the harnesses attn runs with their versions, and
// which is the default and where that came from. A daemon running other
// than what a well-read config.yaml says is a warning: harness changes
// apply at attn daemon restart, or, where it starts at login, at attn
// daemon install, since an older agent may set ATTN_CLAUDE_BIN, which
// overrides config.yaml at every restart.
func checkHarnesses(ctx context.Context, d deps, h home.Home, userHome string, cfg config.Harnesses, read bool, st model.Status, running bool) finding {
	def, from := cfg.Default, "config.yaml"
	if def == "" {
		def, from = model.DefaultHarnessOf(harnessIDs(cfg), func(id string) bool { return cfg.Finds(id, d.getenv, d.lookPath) }), "attn's"
	}
	reg := daemonHarnesses(cfg, d.getenv, h, userHome, slog.New(slog.DiscardHandler))
	installs := cfg.Resolve(d.getenv, userHome)
	parts := make([]string, 0, len(installs))
	var absent, unseen []string // unseen: found here, and not by the daemon
	for _, inst := range installs {
		hh, ok := reg.Get(inst.ID)
		if !ok {
			continue
		}
		if !cfg.Finds(inst.ID, d.getenv, d.lookPath) {
			absent = append(absent, hh.Name())
			continue
		}
		if i := slices.IndexFunc(st.Harnesses, func(hs model.HarnessStatus) bool { return hs.ID == inst.ID && hs.Missing }); running && i >= 0 {
			unseen = append(unseen, inst.Command)
		}
		version, found := installedVersion(d, hh, inst)
		name := strings.TrimSpace(hh.Name() + " " + version)
		if inst.ID == antigravity.ID && found && version == "" {
			name += ", its version unknown: agy --version took too long or failed"
		}
		part := inst.ID + " (" + name + ")"
		if inst.ID == def {
			part += ", the default (" + from + ")"
		}
		parts = append(parts, part)
	}
	if len(parts) == 0 {
		return finding{verdict: fail, topic: "harnesses", text: noneFound(cfg)}
	}
	if len(absent) > 0 {
		parts = append(parts, "not found: "+strings.Join(absent, ", "))
	}
	text := strings.Join(parts, "; ")
	if !running || !read || len(st.Harnesses) == 0 {
		return finding{verdict: pass, topic: "harnesses", text: text}
	}
	takes := func() string {
		if loaded, err := d.atLogin(ctx, h); err == nil && loaded {
			return "attn daemon install"
		}
		return "attn daemon restart"
	}
	if differs := daemonDiffers(cfg, installs, st.Harnesses); len(differs) > 0 {
		return finding{verdict: warn, topic: "harnesses", text: fmt.Sprintf("%s; the daemon runs %s, not as config.yaml says: %s takes it",
			text, strings.Join(differs, ", "), takes())}.fixedBy(takes())

	}
	if len(unseen) > 0 {
		return finding{verdict: warn, topic: "harnesses", text: fmt.Sprintf("%s; the daemon's PATH doesn't have %s, which yours does: %s gives it yours",
			text, strings.Join(unseen, ", "), takes())}.fixedBy(takes())

	}
	return finding{verdict: pass, topic: "harnesses", text: text}
}

// installedVersion is the version of harness h's install at inst, "" when
// it can't tell or finds none, and whether there was one to ask.
func installedVersion(d deps, h harness.Harness, inst config.Install) (version string, found bool) {
	v, ok := h.(harness.Versioned)
	if !ok {
		return "", false
	}
	path := inst.Path
	if path == "" {
		onPath, err := d.lookPath(inst.Command)
		if err != nil {
			return "", false
		}
		path = onPath
	}
	return v.InstalledVersion(path), cantRun(path) == ""
}

// daemonDiffers lists how the running harnesses differ from config.yaml,
// as words following "the daemon runs": another default, or a configured
// path it doesn't run.
func daemonDiffers(cfg config.Harnesses, installs []config.Install, running []model.HarnessStatus) []string {
	var differs []string
	def := cfg.Default
	if def == "" { // as the daemon finds them: its PATH may not be this one
		ids := make([]string, len(running))
		for i, hs := range running {
			ids[i] = hs.ID
		}
		def = model.DefaultHarnessOf(ids, func(id string) bool {
			return slices.ContainsFunc(running, func(hs model.HarnessStatus) bool { return hs.ID == id && !hs.Missing })
		})
	}
	for _, hs := range running {
		if hs.Default && hs.ID != def {
			differs = append(differs, hs.ID+" as the default")
		}
	}
	for _, inst := range installs {
		i := slices.IndexFunc(running, func(hs model.HarnessStatus) bool { return hs.ID == inst.ID })
		if inst.PathFrom == config.FromConfig && i >= 0 && running[i].Path != inst.Path {
			differs = append(differs, inst.ID+" from "+running[i].Path)
		}
	}
	return differs
}

// daemonStatus is the running daemon's status, without starting one.
func daemonStatus(ctx context.Context, d deps, h home.Home) (model.Status, bool) {
	held, _, err := daemon.ProbeLock(h.PIDFile())
	if err != nil || !held {
		return model.Status{}, false
	}
	st, err := d.newClient(h.Socket()).Status(ctx)
	return st, err == nil
}

func checkDaemon(h home.Home, st model.Status, running bool) finding {
	if !running {
		text := "not running; any attn command starts it"
		if info, err := os.Stat(h.HookSpool()); err == nil && info.Size() > 0 {
			text += fmt.Sprintf(", and reads the %s of hook events waiting in %s", formatBytes(info.Size()), h.HookSpool())
		}
		return finding{verdict: warn, topic: "daemon", text: text}.fixedBy("attn daemon restart")
	}
	if why := st.Daemon.UpgradeRefused; why != "" {
		return finding{verdict: warn, topic: "daemon", text: fmt.Sprintf("pid %d, attn %s, goes on as it is: the attn now at %s can't take its place: %s", st.Daemon.PID, st.Daemon.Version, st.Daemon.Executable.Path, why)}
	}
	v := pass
	if st.Trust.Level != model.TrustOK {
		v = warn
	}
	return finding{verdict: v, topic: "daemon", text: fmt.Sprintf("pid %d, attn %s: %s", st.Daemon.PID, st.Daemon.Version, st.Trust.Summary)}
}

// checkLogin says whether attn starts at login; nothing where nothing here
// could start it.
func checkLogin(ctx context.Context, d deps, h home.Home) finding {
	on, err := d.atLogin(ctx, h)
	switch {
	case errors.Is(err, loginitem.ErrNoSession):
		return finding{}
	case err != nil:
		return finding{verdict: warn, topic: "login", text: "can't tell whether attn starts at login: " + err.Error()}
	case !on:
		return finding{verdict: pass, topic: "login", text: "attn doesn't start at login; any attn command starts it, and attn daemon install has " + keeper() + " do so"}
	}
	text := "attn starts at login, through " + keeper()
	if on, user := d.lingering(h); !on && user != "" {
		text += ", and stops as you sign out: lingering is off for " + user
	}
	return finding{verdict: pass, topic: "login", text: text}
}

// checkClients lists clients of another build than the daemon's heard
// within the hour, such as an attn mcp an upgrade left behind
// (clientLine); nothing when there are none or no daemon runs.
func checkClients(st model.Status, running bool, now time.Time) finding {
	if !running || len(st.Clients) == 0 {
		return finding{}
	}
	lines := make([]string, 0, len(st.Clients))
	for _, c := range st.Clients {
		lines = append(lines, clientLine(c, now))
	}
	return finding{verdict: warn, topic: "clients", text: strings.Join(lines, "; ")}
}

// checkKeys reports how config.yaml reads, as attn keys check found it. A
// file with problems is a warning: the daemon keeps the keys and settings
// it last read well.
func checkKeys(h home.Home, exists bool, s config.Settings, problems []model.ConfigProblem) finding {
	switch {
	case !exists:
		return finding{verdict: pass, topic: "keys", text: "attn's defaults; " + h.Config() + " changes them (attn keys lists them)"}
	case len(problems) > 0:
		return finding{verdict: warn, topic: "keys", text: fmt.Sprintf("%s: %s; until it's fixed, attn keeps the keys and settings it last read well (attn keys check lists every problem)",
			h.Config(), problems[0])}

	}
	return finding{verdict: pass, topic: "keys", text: h.Config() + ": " + yoursWords(s.Bindings)}
}

// checkHookEvents says how hook events are reaching the running daemon,
// when Claude's settings run attn's hooks.
func checkHookEvents(st model.Status, running bool, now time.Time) finding {
	hk := st.Hooks
	switch {
	case !running || !hk.Installed:
		return finding{}
	case hk.Quiet > 0:
		return finding{verdict: fail, topic: "events", text: fmt.Sprintf("the hooks of %s went quiet: a turn began that no hook reported, so they show as unknown. "+
			"Check that attn is on the PATH their sessions were started with, and that their projects' settings don't turn hooks off "+
			"(disableAllHooks), which doctor can't see", count(hk.Quiet, "agent"))}

	case hk.Events == 0:
		return finding{verdict: warn, topic: "events", text: "none heard since the daemon started; they come as sessions start and end turns"}
	}
	text := fmt.Sprintf("last heard %s ago; %d since the daemon started, %d of them from the spool",
		model.FormatSince(now.Sub(hk.LastEventAt)), hk.Events, hk.FromSpool)
	if hk.Unreadable > 0 {
		return finding{verdict: warn, topic: "events", text: text + ", and " + count(hk.Unreadable, "spooled line") + " unreadable"}
	}
	return finding{verdict: pass, topic: "events", text: text}
}

// findingOf is f, as a doctor of another kind says it, as attn doctor
// prints it.
func findingOf(f model.Finding) finding {
	v := pass
	switch f.Verdict {
	case model.VerdictWarn:
		v = warn
	case model.VerdictFail:
		v = fail
	}
	return finding{verdict: v, topic: f.Topic, text: f.Text}
}

// claudeFound is the claude checkClaude finds and can run, "" for none.
func claudeFound(d deps, inst config.Install) string {
	if inst.Path != "" {
		if cantRun(inst.Path) != "" {
			return ""
		}
		return inst.Path
	}
	path, err := d.lookPath(inst.Command)
	if err != nil {
		return ""
	}
	return path
}

// checkSignIn says whether the claude at path is signed in, as claude auth
// status says within signInTimeout, of which attn reads only whether and
// how; nothing where no claude was found, which the claude line says.
func checkSignIn(ctx context.Context, d deps, path, dir string) finding {
	if path == "" {
		return finding{}
	}
	auth, err := askSignIn(ctx, d, claude.Kind, path, dir)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return finding{verdict: warn, topic: "signin", text: "can't tell: claude auth status didn't answer in time; run it in a terminal to see why"}
	case err != nil:
		return finding{verdict: warn, topic: "signin", text: "can't tell: " + harness.WhyUnknown(err)}
	case !auth.SignedIn:
		return finding{verdict: fail, topic: "signin", text: "not signed in: " + model.HarnessFactsOf(claude.ID).SignIn + " signs it in"}.fixedByYou(signInCommand(claude.ID))
	}
	return finding{verdict: pass, topic: "signin", text: signedInWords(auth)}
}

// askSignIn asks the k at path whether it is signed in on this Mac, within
// signInTimeout.
func askSignIn(ctx context.Context, d deps, k harness.Kind, path, dir string) (harness.Auth, error) {
	ctx, cancel := context.WithTimeout(ctx, signInTimeout)
	defer cancel()
	return d.auth(ctx, k, harness.Asking{Path: path, Env: completing(false)(k.ID, d.environ()), Dir: dir})
}

// signedInWords says a harness is signed in, and how where it says.
func signedInWords(auth harness.Auth) string {
	if how := auth.How(); how != "" {
		return "signed in (" + how + ")"
	}
	return "signed in"
}

// checkChief says, where the daemon runs, how the chief of staff's desk is
// (desk) and its errands (errands); nothing of either where no daemon runs
// or it hosts no chief.
func checkChief(ctx context.Context, c *client.Client, running bool) (desk, errands finding) {
	if !running {
		return finding{}, finding{}
	}
	ch, err := c.Chief(ctx)
	switch {
	case hostsNoChief(err):
		return finding{}, finding{}
	case err != nil:
		return finding{verdict: warn, topic: "chief", text: "the daemon didn't say: " + err.Error()}, finding{}
	case ch.Off:
		// The daemon's errands say why they are off only once their loop has
		// looked, so until then they would say on.
		return chiefFinding(ch), finding{verdict: pass, topic: "errands", text: "off, since the chief is"}
	}
	e, err := c.ChiefErrands(ctx, "", 1)
	switch {
	case hostsNoChief(err):
	case err != nil:
		errands = finding{verdict: warn, topic: "errands", text: "the daemon didn't say: " + err.Error()}
	default:
		errands = errandsFinding(ch, e)
	}
	return chiefFinding(ch), errands
}

// hostsNoChief reports whether err is the daemon saying it hosts no chief.
func hostsNoChief(err error) bool {
	apiErr, ok := errors.AsType[*client.APIError](err)
	return ok && apiErr.Status == http.StatusNotFound
}

// chiefFinding says whether the desk runs, and on what, else why it can't
// start; and, while it runs, its shift change and why memory's errands
// wait, where the shift change doesn't say so already.
func chiefFinding(ch model.Chief) finding {
	switch {
	case ch.Off:
		return finding{verdict: pass, topic: "chief", text: "off: config.yaml says chief: off"}
	case ch.CantStart != "":
		return finding{verdict: warn, topic: "chief", text: "can't start: " + ch.CantStart}
	}
	words := []string{"not running; attn chief starts it, on " + ch.Harness}
	if ch.Running {
		words = []string{"running on " + ch.Harness}
	}
	if l := ch.Lifecycle; l != nil {
		words = append(words, shiftWords(l.Shift))
		if m := ch.Memory; m != nil && m.Waits != "" && l.Shift.Off == "" {
			words = append(words, "memory's errands: "+m.Waits)
		}
	}
	return finding{verdict: pass, topic: "chief", text: strings.Join(words, "; ")}
}

// shiftWords says when the running desk next changes shift: under way, due
// and what it waits for, never by itself and why, or its rule.
func shiftWords(s model.ChiefShift) string {
	switch {
	case !s.HandingOff.IsZero():
		return "a shift change under way, handing the conversation into memory"
	case s.Due != "":
		return "a shift change due, waiting for " + s.Waits
	case s.Off != "":
		return "no shift change by itself: " + s.Off
	}
	switch s.Rule {
	case model.RotateContext:
		return "a shift change (rotate: context) once its context passes 60% and it is quiet"
	case model.RotateNever:
		return "no shift change by itself (rotate: never): attn chief --new begins a desk"
	case model.RotateDaily:
	}
	return "a shift change (rotate: daily) once you're away 6 hours"
}

// errandsFinding says whether the chief's errands run, and today's count
// against the cap; off is a warning only while the desk runs. An errand refused
// is one until another has run: the pause it began ends before that. It says
// where what they read goes, unless they run on Claude.
func errandsFinding(ch model.Chief, e model.Errands) finding {
	today := fmt.Sprintf("%d of %d today", e.Today.Count, e.Today.Cap)
	if to := model.ErrandsGoTo(ch.Harness); to != "" {
		today += "; " + to
	}
	switch {
	case e.Off != "" && ch.Running:
		return finding{verdict: warn, topic: "errands", text: "off: " + e.Off}
	case e.Off != "":
		return finding{verdict: pass, topic: "errands", text: "off: " + e.Off}
	case e.Paused != "":
		return finding{verdict: warn, topic: "errands", text: "paused: " + e.Paused + "; " + today}
	case e.Refused != "":
		return finding{verdict: warn, topic: "errands", text: "the last one was refused: " + e.Refused + "; the next one due tries again; " + today}
	}
	return finding{verdict: pass, topic: "errands", text: "on: " + today}
}

// Bounds on the hosts line, which fits the daemon's cut of a finding
// (model.MaxFindingRunes), so that cut never falls inside a host's words or
// takes the command that ends the line.
const (
	// maxHostRunes bounds what the line says of each host down.
	maxHostRunes = 300
	// maxHostsNamed bounds the hosts down it names; it counts the rest.
	maxHostsNamed = 4
)

// checkHosts says, where the daemon runs, whether each host config.yaml
// names is connected, and of each that isn't its state and why; then each
// harness of those connected that attn runs only where config.yaml says so.
// Nothing with none.
func checkHosts(ctx context.Context, c *client.Client, running bool) []finding {
	if !running {
		return nil
	}
	held, err := c.Hosts(ctx)
	if err != nil {
		return []finding{{verdict: warn, topic: "hosts", text: "the daemon didn't say: " + err.Error()}}
	}
	var up []string
	var down []model.Host
	var optional []finding
	for _, h := range held.Hosts {
		switch {
		case h.Kind == model.HostKindLocal:
		case h.State == model.HostConnected:
			up = append(up, h.Name+" connected")
			for _, hh := range h.Harnesses {
				if known, _ := config.HarnessOf(hh.ID); !known.Always {
					f := h.HarnessFinding(hh)
					optional = append(optional, finding{verdict: verdictOf[f.Verdict], topic: f.Topic, text: h.Name + ": " + f.Text})
				}
			}
		default:
			down = append(down, h)
		}
	}
	switch {
	case len(down) > 0:
		return append([]finding{{verdict: warn, topic: "hosts", text: hostsDown(down)}}, optional...)
	case len(up) == 0:
		return nil
	}
	return append([]finding{{verdict: pass, topic: "hosts", text: strings.Join(up, "; ")}}, optional...)
}

// hostsDown names the hosts down, up to maxHostsNamed, each with its state
// and why cut to its share of the line, then the command that says more.
func hostsDown(down []model.Host) string {
	tail := "; attn doctor --host <name> says more of each"
	if len(down) == 1 {
		tail = "; attn doctor --host " + down[0].Name + " says more"
	}
	named := down[:min(len(down), maxHostsNamed)]
	if rest := len(down) - len(named); rest > 0 {
		tail = fmt.Sprintf("; and %d more not connected", rest) + tail
	}
	share := min(maxHostRunes, (model.MaxFindingRunes-utf8.RuneCountInString(tail))/len(named)-len("; "))
	words := make([]string, 0, len(named))
	for _, h := range named {
		words = append(words, textutil.Clean(hostDown(h), share))
	}
	return strings.Join(words, "; ") + tail
}

// hostDown says how a host that isn't connected is, and why.
func hostDown(h model.Host) string {
	words := h.Name + " " + h.StateWords()
	switch {
	case h.State == model.HostUpgrading && h.Upgrade != nil:
		words += ": upgrading attn there to " + h.Upgrade.To + ": " + h.Upgrade.Step
	case h.Why != "":
		words += ": " + h.Why
	}
	return words
}
