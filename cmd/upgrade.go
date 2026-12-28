package cmd

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/setup"
	"github.com/samsar/attn/internal/version"
	"github.com/samsar/attn/scripts"
)

const (
	// releasesWait bounds asking GitHub which release is the newest.
	releasesWait = 10 * time.Second
	// brewFormula is attn's in Homebrew.
	brewFormula = "samsar/tap/attn"
	// releasesVar names another place to take attn's releases from, as install.sh
	// reads it too.
	releasesVar = "ATTN_RELEASES"
)

// upgradeAnswer is attn upgrade --check --json.
type upgradeAnswer struct {
	Version string `json:"version"`
	// Newest is the newest version known, "" where attn can't tell.
	Newest string `json:"newest,omitempty"`
	Newer  bool   `json:"newer"`
	// Upgrade is the command that upgrades this attn.
	Upgrade string `json:"upgrade,omitempty"`
}

func newUpgradeCmd(d deps) *cobra.Command {
	var (
		check, asJSON bool
		daily         string
	)
	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "Upgrade attn",
		Long: `Bring the newest attn, the way this one was installed: by attn's install
script, which checks what it downloads, or by Homebrew. Where another package
manager installed attn, it says the command that upgrades it. The daemon and
an open board move to the new attn by themselves, and your agents run on.

--check only says whether there is a newer one. Where Homebrew installed attn
it reads Homebrew's own copy of the formula, over no network, as of the last
brew update; elsewhere it asks GitHub. --daily on has attn ask GitHub once a
day while a board is open, and say so there; attn never upgrades by itself.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			from := d.installedBy()
			switch {
			case daily != "":
				return d.setDaily(from, daily)
			case check:
				return d.checkUpgrade(cmd.Context(), from, asJSON)
			case asJSON:
				return usageError{errors.New("--json goes with --check")}
			}
			return d.upgrade(cmd.Context(), from)
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "say whether there is a newer attn, and change nothing")
	cmd.Flags().BoolVar(&asJSON, "json", false, "with --check, print JSON")
	cmd.Flags().StringVar(&daily, "daily", "", "on or off: ask GitHub once a day whether there is a newer attn")
	return cmd
}

func (d deps) setDaily(from origin, daily string) error {
	if daily != "on" && daily != "off" {
		return usageError{fmt.Errorf("--daily takes on or off, not %q", daily)}
	}
	on := daily == "on"
	if on && (from.kind == byBrew || from.kind == byPackage) {
		return fmt.Errorf("nothing to ask GitHub for: %s upgrades attn here", from.upgrade)
	}
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		return err
	}
	if err := setup.Change(h, func(a *setup.Answers) { a.Daily = on }); err != nil {
		return err
	}
	if on {
		fmt.Fprintln(d.stdout, "attn: it asks GitHub once a day, while a board is open, whether there is a newer attn, and says so on the board")
		return nil
	}
	fmt.Fprintln(d.stdout, "attn: it no longer looks for new versions")
	return nil
}

func (d deps) checkUpgrade(ctx context.Context, from origin, asJSON bool) error {
	newest, err := d.newest(ctx, from)
	if err != nil {
		return err
	}
	a := upgradeAnswer{Version: version.Version, Newest: newest, Newer: version.Newer(newest, version.Version), Upgrade: from.upgrade}
	if asJSON {
		return printJSON(d.stdout, a)
	}
	switch {
	case newest == "":
		fmt.Fprintf(d.stdout, "attn %s: %s knows whether there is a newer one\n", a.Version, cmp.Or(from.upgrade, "nothing here"))
	case a.Newer:
		fmt.Fprintf(d.stdout, "attn %s is out; this is %s. To upgrade: %s\n", newest, a.Version, cmp.Or(from.upgrade, "build it again, or install a release"))
	case !version.IsRelease():
		fmt.Fprintf(d.stdout, "the newest release is %s; this attn is a build of its own, %s\n", newest, a.Version)
	default:
		fmt.Fprintf(d.stdout, "attn %s is the newest\n", a.Version)
	}
	return nil
}

// newest is the newest version of attn there is for one that came here by from,
// "" where only a package manager could tell.
func (d deps) newest(ctx context.Context, from origin) (string, error) {
	switch from.kind {
	case byBrew:
		return brewVersion(from.file)
	case byPackage:
		return "", nil
	case byScript, byHand:
	}
	return newestRelease(ctx, d.releases())
}

func (d deps) releases() string {
	return strings.TrimSuffix(cmp.Or(d.getenv(releasesVar), model.RepoURL+"/releases"), "/")
}

// newestRelease is the newest release at releases, read from where its address
// of the newest leads.
func newestRelease(ctx context.Context, releases string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, releasesWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, releases+"/latest", http.NoBody)
	if err != nil {
		return "", fmt.Errorf("ask for the newest attn: %w", err)
	}
	req.Header.Set("User-Agent", "attn")
	c := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		return "", fmt.Errorf("ask for the newest attn: %w", err)
	}
	defer resp.Body.Close()
	tag := path.Base(resp.Header.Get("Location"))
	if !version.Newer(tag, "v0.0.0") {
		return "", fmt.Errorf("ask for the newest attn: %s/latest answered %s, and names no version", releases, resp.Status)
	}
	return tag, nil
}

// formulaVersion is a formula's version line.
var formulaVersion = regexp.MustCompile(`(?m)^\s*version "([^"]+)"`)

// brewPlaces are where Homebrew keeps its taps, below its prefix.
var brewPlaces = []string{"Library/Taps", "Homebrew/Library/Taps"}

// brewVersion is the version of attn's formula in Homebrew's own copy of the tap,
// for the attn whose file, in the Cellar, is file; "" where it has none.
func brewVersion(file string) (string, error) {
	prefix, _, _ := strings.Cut(file, "/Cellar/")
	for _, place := range brewPlaces {
		tap := filepath.Join(prefix, place, "samsar", "homebrew-tap")
		for _, name := range []string{"Formula/attn.rb", "attn.rb"} {
			b, err := os.ReadFile(filepath.Join(tap, name))
			if err != nil {
				continue
			}
			if m := formulaVersion.FindSubmatch(b); m != nil {
				return version.Tag(string(m[1])), nil
			}
			return "", fmt.Errorf("%s names no version", filepath.Join(tap, name))
		}
	}
	return "", nil
}

// upgrade brings the newest attn the way from brought this one.
func (d deps) upgrade(ctx context.Context, from origin) error {
	before := d.versionAt(ctx)
	var err error
	switch from.kind {
	case byBrew:
		prefix, _, _ := strings.Cut(from.file, "/Cellar/")
		err = d.runShown(ctx, []string{filepath.Join(prefix, "bin", "brew"), "upgrade", brewFormula}, nil)
	case byScript:
		err = d.runShown(ctx, []string{"/bin/sh", "-s"}, scripts.Install, "ATTN_UPGRADING=1")
	case byPackage:
		return fmt.Errorf("a package manager installed attn here: %s upgrades it", from.upgrade)
	case byHand:
		return errors.New("this attn was built or copied here by hand: build it again, or remove it and install a release (samsar.dev/attn)")
	}
	if err != nil {
		return fmt.Errorf("upgrade attn: %w", err)
	}
	switch after := d.versionAt(ctx); after {
	case "", before:
		fmt.Fprintf(d.stdout, "\nattn %s is the newest there is.\n", cmp.Or(before, version.Version))
	default:
		fmt.Fprintf(d.stdout, "\nattn is now %s. The daemon and an open board move to it by themselves.\n", after)
	}
	return nil
}

// versionAt is the version of the attn at this one's path now, "" where it
// doesn't say.
func (d deps) versionAt(ctx context.Context) string {
	self, err := d.self()
	if err != nil {
		return ""
	}
	out, err := d.runCLI(ctx, procutil.Cmd{Path: self.Path, Args: []string{"--version"}, Env: d.environ(), Timeout: releasesWait, MaxStdout: 4 << 10, MaxStderr: 4 << 10})
	if err != nil {
		return ""
	}
	words := strings.Fields(string(out))
	if len(words) < 2 {
		return ""
	}
	return words[1]
}

// runShown runs argv with env added to environ, its output shown to you, fed
// stdin, or your terminal for nil.
func runShown(stdout, stderr io.Writer, environ func() []string) func(ctx context.Context, argv []string, stdin []byte, env ...string) error {
	return func(ctx context.Context, argv []string, stdin []byte, env ...string) error {
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: attn's own argv, run without a shell
		cmd.Env = append(environ(), env...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, stdout, stderr
		if stdin != nil {
			cmd.Stdin = bytes.NewReader(stdin)
		}
		// As ctrl-c would: brew puts back what it was at.
		cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
		cmd.WaitDelay = releasesWait
		return cmd.Run()
	}
}

// ── What the board says of versions ─────────────────────────────────────

// askEvery is how often GitHub is asked, where you had attn ask daily.
const askEvery = 24 * time.Hour

// newerAttn is a newer attn than this one, for the board to say: read from
// Homebrew's copy of the formula, or, where you had attn ask GitHub daily, as it
// last answered, asked again once a day; "" for none known.
func (s settingUp) newerAttn(ctx context.Context, a setup.Answers) string {
	from := s.d.installedBy()
	newest := ""
	switch {
	case !version.IsRelease():
	case from.kind == byBrew:
		newest, _ = brewVersion(from.file) // unread, there is nothing to say
	case from.kind == byPackage || !a.Daily:
	case s.d.now().Sub(a.LookedAt) < askEvery:
		newest = a.Newest
	default:
		found, err := newestRelease(ctx, s.d.releases())
		if err == nil {
			newest = found
		}
		// A look that failed waits its day too: nothing hangs on it.
		_ = setup.Change(s.h, func(a *setup.Answers) {
			a.LookedAt = s.d.now()
			if err == nil {
				a.Newest = found
			}
		})
	}
	if !version.Newer(newest, version.Version) {
		return ""
	}
	return newest
}
