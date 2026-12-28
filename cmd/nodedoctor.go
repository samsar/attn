package cmd

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/runtime/tmux"
	"github.com/samsar/attn/internal/shellenv"
)

// What a host needs for agents: Claude asks for 4 GB of memory, and attn
// warns below 1 GiB free in the home.
const (
	enoughMemory = 4 << 30
	enoughDisk   = 1 << 30
	// toolWait bounds asking git its version.
	toolWait = 5 * time.Second
	// harnessWait bounds all that is asked of a harness, each beside the others,
	// so that a slow one never costs the Mac the rest of what the doctor says.
	harnessWait = 15 * time.Second
)

func newNodeDoctorCmd(d deps) *cobra.Command {
	var (
		asJSON bool
		host   string
		with   []string
	)
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check what this host has for agents (attn doctor --host runs it)",
		Long: `Check what this host has for the agents attn starts here, in your login
shell's environment, as they start in it: the system, its CPUs and memory
(Claude asks for 4 GB), the login shell, each tmux on its PATH with its
version and the one attn uses (3.5 or later, else attn's own; replies
need 3.7), Claude and whether it is signed in, attn's hooks in its
settings, git, free space in your home, how systemd keeps the node, and
OpenCode, where it is there: its version, the accounts connected in it,
and attn's plugin in its config. --with adds another harness, by its id:
where it is, whether it is signed in, and how attn's hooks stand in it;
one attn here doesn't know is passed over. attn doctor --host runs it over
ssh; --host names the host as the Mac does, for the commands it says to
run there. --json answers in JSON. It changes nothing outside attn's home,
where it unpacks attn's own tmux if the host needs it, but that Antigravity,
asked whether it is signed in, notes in its own home where a keyring didn't
answer, and then passes it over for about an hour. It refuses on a Mac
and in a daemon's home.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if host != "" && !config.ValidHostName(host) {
				return fmt.Errorf("--host takes a host's name as config.yaml gives it, not %q", host)
			}
			h, err := home.Resolve()
			if err != nil {
				return err
			}
			if err := checkNodeHome(h, runtime.GOOS); err != nil {
				return err
			}
			findings := lookAtHost(cmd.Context(), h, host, with).findings()
			if asJSON {
				return json.NewEncoder(d.stdout).Encode(diagnosisOf(findings))
			}
			if err := printFindings(d.stdout, findings); err != nil {
				return err
			}
			if slices.ContainsFunc(findings, func(f finding) bool { return f.verdict == fail }) {
				return exitCode(exitFailure)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "answer in JSON, as attn doctor --host reads it")
	cmd.Flags().StringVar(&host, "host", "", "this host's name on the Mac, for the commands it says to run")
	cmd.Flags().StringArrayVar(&with, "with", nil, "another harness to check, by its `id`")
	return cmd
}

// checkNodeHome refuses a node's doctor on a Mac, whose attn doctor is the
// daemon's, and in a daemon's home.
func checkNodeHome(h home.Home, goos string) error {
	if goos == "darwin" {
		return errors.New("on a Mac, attn doctor checks attn: attn node doctor is a host's")
	}
	if _, err := os.Stat(h.DB()); err == nil {
		return fmt.Errorf("%s is a daemon's home (attn.db): attn doctor checks it", h.Path)
	}
	return nil
}

// hostLook is what attn node doctor read of the host it runs on: the login
// shell, how long it took, and its environment and PATH (else why not),
// with this process's own PATH beside; the machine; each tmux on the
// login PATH; Claude, where it is, its version and sign-in; its settings;
// git; free space in the home; how systemd keeps the node; OpenCode; and
// Codex, where it is asked of.
type hostLook struct {
	host, shell, userHome string
	env                   []string
	envErr                error
	took                  time.Duration
	path, ownPath         string

	cpus     int
	memory   int64
	free     uint64
	freeErr  error
	tmux     []tmux.Candidate
	claude   string
	version  string
	auth     harness.Auth
	authErr  error
	settings string
	doc      []byte
	docErr   error
	git      string
	gitErr   error
	keeping  daemon.Keeping
	opencode openCodeLook
	codex    codexLook
	// with are the harnesses it was asked of beside those a doctor always says
	// (hostinstall.OwnFields), and others those of them attn has no checks for.
	with   []string
	others []otherLook
}

// openCodeLook is OpenCode on the host: whether attn runs its agents here,
// which it does where it installed itself; where it is ("" where it isn't) and
// its version; the accounts connected in it; and attn's plugin, the home's,
// in its config folder.
type openCodeLook struct {
	installed     bool
	path, version string
	versionErr    error
	accounts      harness.Accounts
	accountsErr   error
	plugins       string
	plugin        opencode.PluginState
	pluginErr     error
}

// lookAtHost reads what this host has for agents, host being its name on
// the Mac, and with the harnesses it is asked of beside Claude and OpenCode.
func lookAtHost(ctx context.Context, h home.Home, host string, with []string) hostLook {
	l := hostLook{host: host, with: with, ownPath: os.Getenv("PATH"), cpus: runtime.NumCPU(), keeping: daemon.KeepingOf(ctx, h)}
	var in loginShell
	in.userHome, in.noHome = os.UserHomeDir()
	l.userHome = in.userHome
	began := time.Now()
	l.shell, l.envErr = shellenv.Shell(ctx, procutil.Run, os.Environ(), shellenv.UserName())
	if l.envErr == nil {
		l.env, l.envErr = daemon.HostLoginEnv(ctx)
	}
	l.took = time.Since(began)
	l.path = cmp.Or(lookupEnvIn(l.env, "PATH"), l.ownPath)
	l.memory = memTotal()
	l.free, l.freeErr = freeSpace(l.userHome)
	if in.noHome != nil {
		l.freeErr = in.noHome
	}
	in.path, in.env = l.path, l.env
	if in.env == nil {
		in.env = os.Environ()
	}
	var others []harness.Kind
	var looking sync.WaitGroup
	for _, k := range adapter.Kinds {
		look := harnessChecks[k.ID].look
		switch {
		case !asked(with, k.ID):
		case look != nil:
			looking.Go(func() {
				ctx, cancel := context.WithTimeout(ctx, harnessWait)
				defer cancel()
				look(ctx, h, in, &l)
			})
		default:
			others = append(others, k)
		}
	}
	l.others = make([]otherLook, len(others))
	for i, k := range others {
		looking.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, harnessWait)
			defer cancel()
			l.others[i] = lookAtOther(ctx, h, in, k)
		})
	}
	l.tmux = tmux.New(h.Tmux(), tmux.Options{Env: l.env, Homebrew: []string{},
		LookPaths: func(file string) []string { return tmux.OnPath(l.path, file) }}).Candidates(ctx)
	if found := tmux.OnPath(l.path, "git"); len(found) > 0 {
		out, err := procutil.Run(ctx, procutil.Cmd{Path: found[0], Args: []string{"--version"}, Env: l.env, Timeout: toolWait, MaxStdout: 4 << 10, MaxStderr: 4 << 10})
		l.git, l.gitErr = strings.TrimSpace(strings.TrimPrefix(string(out), "git version ")), err
	}
	looking.Wait()
	return l
}

// findings is what the host has for agents, in Topics' order.
func (l hostLook) findings() []finding {
	out := []finding{
		{verdict: pass, topic: "system", text: runtime.GOOS + "/" + runtime.GOARCH},
		l.machineFinding(),
		l.shellFinding(),
	}
	out = append(out, l.tmuxFindings()...)
	out = append(out, l.gitFinding(), l.diskFinding(), l.nodeFinding())
	return inOrder(append(out, l.harnessFindings()...), hostinstall.Topics)
}

// openCodeFinding says what an OpenCode agent finds here. That none is
// installed, no account is connected or attn's plugin isn't in it yet is
// nothing to fix: it blocks no agent of Claude's, and one of OpenCode's
// starts all the same.
func (l hostLook) openCodeFinding() finding {
	o := l.opencode
	where := "opencode " + o.version + " at " + o.path
	switch {
	case o.path == "":
		return finding{verdict: pass, topic: "opencode", text: "not on the login PATH: " + model.HarnessSite(opencode.ID) + " says how to install it, for its agents here"}
	case !o.installed:
		return finding{verdict: pass, topic: "opencode", text: "at " + o.path + "; attn runs its agents only on a host it installed itself on, as attn host add does"}
	case o.versionErr != nil:
		where = fmt.Sprintf("%s, which didn't say its version (%v)", o.path, o.versionErr)
	case !opencode.V2(o.version):
		return finding{verdict: warn, topic: "opencode", text: where + " isn't OpenCode 2, which attn supports alone: upgrade it"}
	}
	v, accounts := pass, model.HostAccounts{Count: o.accounts.Count, To: o.accounts.To}.Words()
	switch {
	case o.accountsErr != nil:
		v, accounts = warn, "attn can't tell what it has connected: "+harness.WhyUnknown(o.accountsErr)
	case !o.accounts.Models:
		v, accounts = warn, fmt.Sprintf("%s, and no model to run: %s connects one", accounts, l.fix("attn host signin", "--harness opencode"))
	}
	plugin := "attn's plugin in it"
	switch {
	case o.pluginErr != nil:
		v, plugin = warn, fmt.Sprintf("attn can't read its plugins: %v", o.pluginErr)
	case o.plugin == opencode.PluginAbsent:
		plugin = "attn's plugin goes in as an agent starts"
	case o.plugin == opencode.PluginForeign:
		v, plugin = warn, o.plugins+" holds files attn didn't write, which attn leaves alone: no agent of it starts until they are moved away"
	case o.plugin == opencode.PluginOther:
		v, plugin = warn, fmt.Sprintf("another attn's plugin in %s: %s writes this one's where that was attn's own", o.plugins, l.fix("attn host add", "--hooks"))
	case o.plugin == opencode.PluginCurrent:
	}
	return finding{verdict: v, topic: "opencode", text: where + "; " + accounts + "; " + plugin}
}

// fix is command for this host, as the Mac names it: attn host signin box.
func (l hostLook) fix(command, flag string) string {
	words := []string{command, cmp.Or(l.host, "<host>")}
	if flag != "" {
		words = append(words, flag)
	}
	return strings.Join(words, " ")
}

func (l hostLook) machineFinding() finding {
	cpus := count(l.cpus, "CPU")
	switch {
	case l.memory == 0:
		return finding{verdict: warn, topic: "machine", text: cpus + "; its memory can't be read"}
	case l.memory < enoughMemory:
		return finding{verdict: warn, topic: "machine", text: fmt.Sprintf("%s and %s of memory, where Claude asks for 4 GB", cpus, gigabytes(float64(l.memory)))}
	}
	return finding{verdict: pass, topic: "machine", text: fmt.Sprintf("%s and %s of memory", cpus, gigabytes(float64(l.memory)))}
}

func (l hostLook) shellFinding() finding {
	if l.envErr != nil {
		return finding{verdict: fail, topic: "shell", text: fmt.Sprintf("can't read the login shell's environment, which agents here start in: %v", l.envErr)}
	}
	return finding{verdict: pass, topic: "shell", text: fmt.Sprintf("%s (%s), its environment read in %.1f s, which agents here start in", filepath.Base(l.shell), l.shell, l.took.Seconds())}
}

// tmuxFindings names each tmux on the login PATH, and attn's own where none
// of them will do: the one attn uses, and whether replies work with it; one
// too old; or, where none runs, what to put on the login PATH.
func (l hostLook) tmuxFindings() []finding {
	used := slices.IndexFunc(l.tmux, func(c tmux.Candidate) bool { return c.Why == "" })
	var out []finding
	if used < 0 && !slices.ContainsFunc(l.tmux, func(c tmux.Candidate) bool { return c.Own == "" }) {
		out = append(out, finding{verdict: fail, topic: "tmux", text: "none on the login PATH: install tmux 3.5 or later there (3.7 or later for replies)"})
	}
	for i, c := range l.tmux {
		switch {
		case i == used && c.Own != "":
			out = append(out, finding{verdict: pass, topic: "tmux", text: fmt.Sprintf("tmux %s, attn's own: %s; attn starts agents with it, replies included", c.Version, c.Own)})
		case c.Own != "":
			out = append(out, finding{verdict: fail, topic: "tmux", text: fmt.Sprintf("attn's own, %s, %s", c.Version, c.Why)})
		case i == used && !(tmux.Binary{Version: c.Version}).SaysPaste():
			out = append(out, finding{verdict: warn, topic: "tmux", text: fmt.Sprintf("%s, tmux %s: attn starts agents with it, but replies need 3.7 or later: put a newer tmux first on the login PATH", c.Path, c.Version)})
		case i == used:
			out = append(out, finding{verdict: pass, topic: "tmux", text: fmt.Sprintf("%s, tmux %s: attn starts agents with it, replies included", c.Path, c.Version)})
		case used < 0:
			out = append(out, finding{verdict: fail, topic: "tmux", text: fmt.Sprintf("%s: attn starts agents in tmux 3.5 or later: put one on the login PATH, which attn tries in order", c.Why)})
		default:
			out = append(out, finding{verdict: pass, topic: "tmux", text: fmt.Sprintf("%s, not used: %s", c.Path, c.Why)})
		}
	}
	return out
}

func (l hostLook) claudeFinding() finding {
	if l.claude == "" {
		return finding{verdict: fail, topic: "claude", text: "not on the login PATH: install Claude Code there (https://code.claude.com/docs/en/setup)"}
	}
	where := l.claude
	if l.version != "" {
		where = "claude " + l.version + " at " + l.claude
	}
	if len(tmux.OnPath(l.ownPath, "claude")) == 0 {
		where += " (on the login PATH alone)"
	}
	switch {
	case l.authErr != nil:
		return finding{verdict: warn, topic: "claude", text: where + "; " + cantTellSignIn(l.authErr)}
	case !l.auth.SignedIn:
		return finding{verdict: fail, topic: "claude", text: fmt.Sprintf("%s, not signed in: %s signs it in", where, l.fix("attn host signin", ""))}
	}
	return finding{verdict: pass, topic: "claude", text: where + ", " + signedInWords(l.auth)}
}

func (l hostLook) gitFinding() finding {
	switch {
	case l.git == "" && l.gitErr == nil:
		return finding{verdict: warn, topic: "git", text: "not on the login PATH: agents here can't commit"}
	case l.gitErr != nil:
		return finding{verdict: warn, topic: "git", text: fmt.Sprintf("can't ask git its version: %v", l.gitErr)}
	}
	return finding{verdict: pass, topic: "git", text: "git " + l.git}
}

func (l hostLook) diskFinding() finding {
	switch {
	case l.freeErr != nil:
		return finding{verdict: warn, topic: "disk", text: fmt.Sprintf("can't read the free space in %s: %v", cmp.Or(l.userHome, "your home"), l.freeErr)}
	case l.free < enoughDisk:
		return finding{verdict: warn, topic: "disk", text: fmt.Sprintf("%s free in %s, under 1 GB", gigabytes(float64(l.free)), l.userHome)}
	}
	return finding{verdict: pass, topic: "disk", text: fmt.Sprintf("%s free in %s", gigabytes(float64(l.free)), l.userHome)}
}

func (l hostLook) nodeFinding() finding {
	k := l.keeping
	switch {
	case !k.Systemd:
		return finding{verdict: pass, topic: "node", text: "no systemd: the node runs detached until it or the machine stops, and the Mac's next dial starts it"}
	case !k.Lingers:
		return finding{verdict: warn, topic: "node", text: fmt.Sprintf("lingering is off, so systemd keeps no node: it runs detached; sudo loginctl enable-linger %s there turns it on", k.User)}
	case !k.Keeps:
		return finding{verdict: warn, topic: "node", text: "lingering is on, but systemd's user manager doesn't answer: the node runs detached"}
	case k.Running:
		return finding{verdict: pass, topic: "node", text: "kept by systemd (" + daemon.NodeUnit + "), lingering on; attn's tmux runs in a scope of its own (" + daemon.TmuxScopes + ")"}
	}
	return finding{verdict: pass, topic: "node", text: "systemd keeps the node (lingering on); the Mac's next dial starts it as " + daemon.NodeUnit}
}

// diagnosisOf is findings as attn node doctor --json and attn doctor
// --json answer them: those with words, as printing them prints.
func diagnosisOf(findings []finding) hostinstall.Diagnosis {
	d := hostinstall.Diagnosis{Findings: make([]hostinstall.Finding, 0, len(findings))}
	for _, f := range findings {
		if f.text != "" {
			d.Findings = append(d.Findings, hostinstall.Finding{Verdict: verdictWords[f.verdict], Topic: f.topic, Text: f.text})
		}
	}
	return d
}

// verdictWords is each verdict as a host's doctor says it.
var verdictWords = map[verdict]string{pass: hostinstall.VerdictPass, warn: hostinstall.VerdictWarn, fail: hostinstall.VerdictFail}

// memTotal is the machine's memory in bytes, from /proc/meminfo; 0 where
// it can't be read.
func memTotal() int64 {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	lines := bufio.NewScanner(bytes.NewReader(b))
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) == 3 && fields[0] == "MemTotal:" && fields[2] == "kB" {
			kib, err := strconv.ParseInt(fields[1], 10, 64)
			if err == nil {
				return kib << 10
			}
		}
	}
	return 0
}

// freeSpace is the space free to this user in dir's file system.
func freeSpace(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return bytesOf(st.Bavail, st.Bsize)
}

// bytesOf is n blocks of size bytes, size's type being the system's
// (int64 on Linux, uint32 on macOS).
func bytesOf[S int64 | uint32](n uint64, size S) (uint64, error) {
	if size < 0 {
		return 0, fmt.Errorf("the file system says its blocks are %d bytes", size)
	}
	return n * uint64(size), nil
}

// gigabytes says n bytes in GiB as a person reads memory: 3.8 GB.
func gigabytes(n float64) string {
	return strconv.FormatFloat(n/(1<<30), 'f', 1, 64) + " GB"
}

// lookupEnvIn is the value of the last of env's variables named key.
func lookupEnvIn(env []string, key string) string {
	for _, kv := range slices.Backward(env) {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			return v
		}
	}
	return ""
}
