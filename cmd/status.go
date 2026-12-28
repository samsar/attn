package cmd

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/state"
)

func newStatusCmd(d deps) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show whether the daemon runs, and whether attn can trust what it shows",
		Long: `Show the daemon's pid, version, binary and home, whether attn can trust what it shows,
how the Claude poll is going, attn.db's size, backups and writes, how
Claude's hooks are reaching it, where your usage numbers come from, and a
line per harness the daemon runs, with its executable and version. With
--json, the status as GET /v1/status answers it, its harnesses among it.
It never starts the daemon: it exits 1 when none is running.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			h, err := home.Resolve()
			if err != nil {
				return err
			}
			// Liveness is the daemon's lock, which probing never creates.
			held, pid, err := daemon.ProbeLock(h.PIDFile())
			if err != nil {
				return err
			}
			if !held {
				fmt.Fprintf(d.stdout, "attn daemon: not running (home %s)\n", h.Path)
				return exitCode(exitFailure)
			}
			c := d.newClient(h.Socket())
			if _, err := c.Healthz(ctx); err != nil {
				fmt.Fprintln(d.stdout, &daemon.NotAnsweringError{PID: pid})
				return exitCode(exitFailure)
			}
			st, err := c.Status(ctx)
			if err != nil {
				return err
			}
			if asJSON {
				return printJSON(d.stdout, st)
			}
			return printStatus(d.stdout, h, st, d.now())
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the status as JSON")
	return cmd
}

func printStatus(w io.Writer, h home.Home, st model.Status, now time.Time) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	dm := st.Daemon
	fmt.Fprintf(tw, "daemon\tpid %d · version %s · up %s\n", dm.PID, dm.Version, model.FormatSince(now.Sub(dm.StartedAt)))
	if dm.Executable != nil && dm.Executable.Path != "" {
		fmt.Fprintf(tw, "binary\t%s\n", dm.Executable.Path)
	}
	fmt.Fprintf(tw, "home\t%s\n", dm.Home)
	fmt.Fprintf(tw, "socket\t%s\n", dm.Socket)
	fmt.Fprintf(tw, "log\t%s\n", h.DaemonLog())
	fmt.Fprintf(tw, "trust\t%s %s\n", trustGlyph(st.Trust.Level), st.Trust.Summary)
	fmt.Fprintf(tw, "poll\t%s\n", pollLine(st))
	fmt.Fprintf(tw, "db\t%s\n", storeLine(st.Store, now))
	harnesses := runningHarnesses(st)
	missing := slices.Collect(func(yield func(string) bool) {
		for _, hs := range harnesses {
			if absent(hs) && !yield(hs.Name) {
				return
			}
		}
	})
	if !slices.ContainsFunc(harnesses, func(hs model.HarnessStatus) bool { return hs.ID == state.HarnessClaude && hs.Missing }) {
		// Claude's own.
		fmt.Fprintf(tw, "hooks\t%s\n", hooksLine(st.Hooks, now))
		fmt.Fprintf(tw, "usage\t%s\n", usageLine(st.Usage, now))
	}
	if st.Tokens != nil {
		fmt.Fprintf(tw, "tokens\t%s\n", tokensLine(*st.Tokens, now))
	}
	fmt.Fprintf(tw, "keys\t%s\n", keysLine(st.Config, now))
	for _, hs := range harnesses {
		if !absent(hs) {
			fmt.Fprintf(tw, "%s\t%s\n", hs.ID, harnessLine(hs, st.Claude, now))
		}
	}
	if len(missing) > 0 {
		fmt.Fprintf(tw, "not found\t%s\n", strings.Join(missing, ", "))
	}
	for _, c := range st.Clients {
		fmt.Fprintf(tw, "client\t%s\n", clientLine(c, now))
	}
	return tw.Flush()
}

// clientLine says which client of another build than the daemon's is
// running and what to do: "an attn mcp of an older build is running (as
// chief, 2 minutes ago): restart its session". The chief's desk reloads
// itself; a stale attn is an old board or hooks running another attn on
// PATH (attn doctor's path line names it).
func clientLine(c model.ClientBuild, now time.Time) string {
	who := "a " + c.Client
	switch c.Client {
	case "attn-mcp":
		who = "an attn mcp"
	case "attn":
		who = "an attn"
	}
	build := "another build (" + c.Version + ")"
	if c.Older {
		build = "an older build"
	}
	when := model.FormatSince(now.Sub(c.LastRequest)) + " ago"
	if c.Actor != "" {
		when = "as " + c.Actor + ", " + when
	}
	todo := "restart its session"
	switch {
	case c.Actor == "chief":
		todo = "the desk reloads onto this build at its next safe point"
	case c.Client == "attn":
		todo = "a board open since the build, or another attn on your PATH, which Claude's hooks run"
	}
	return fmt.Sprintf("%s of %s is running (%s): %s", who, build, when, todo)
}

// absent reports whether hs has nothing to say but that it isn't found: one whose
// hooks are in, or whose sessions report, is there though the daemon can't find its CLI.
func absent(hs model.HarnessStatus) bool {
	r := hs.Hooks.Reporting
	return hs.Missing && !hs.Hooks.Installed && (r == nil || *r == model.Reporting{})
}

// runningHarnesses is the harnesses the daemon lists; Claude alone for an
// older daemon that lists none.
func runningHarnesses(st model.Status) []model.HarnessStatus {
	if len(st.Harnesses) > 0 {
		return st.Harnesses
	}
	return []model.HarnessStatus{{ID: state.HarnessClaude, Path: st.Claude.Path, Version: st.Claude.Version}}
}

// harnessLine describes a running harness: its executable and version,
// Claude's config directory, for a harness hooked through a plugin
// (OpenCode) the plugin's state, and where the usage numbers of one that
// meters its own come from.
func harnessLine(hs model.HarnessStatus, claude model.ClaudeInfo, now time.Time) string {
	path := hs.Path
	switch {
	case path == "":
		path = "(not found yet)"
	case hs.Version != "":
		path += " (" + hs.Version + ")"
	}
	switch {
	case hs.ID == state.HarnessClaude:
		path += " · config " + claude.ConfigDir
	case hs.Hooks.Reporting != nil:
		path += " · " + pluginLine(hs, now)
	case model.HarnessFactsOf(hs.ID).Polled:
		path += " · " + polledLine(hs, now)
	}
	if hs.Usage != nil {
		path += " · " + sourceLine(usageWords(*hs.Usage, now), *hs.Usage, now)
	}
	return path
}

// pluginLine says whether attn's plugin is installed, how many servers and
// TUIs report through it, and its observations' failure while they fail.
func pluginLine(hs model.HarnessStatus, now time.Time) string {
	parts := make([]string, 0, 3)
	r := hs.Hooks.Reporting
	switch {
	case !hs.Hooks.Installed:
		parts = append(parts, "plugin not installed (attn install hooks)")
	default:
		parts = append(parts, fmt.Sprintf("plugin installed, %s and %s reporting", count(r.Servers, "server"), count(r.TUIs, "TUI")))
	}
	p := hs.Poll
	switch {
	case p.ConsecutiveFailures > 0:
		parts = append(parts, fmt.Sprintf("⚠ read failing %s: %s", count(p.ConsecutiveFailures, "time"), p.LastError))
	case !p.LastSuccessAt.IsZero():
		parts = append(parts, "read "+model.FormatSince(now.Sub(p.LastSuccessAt))+" ago")
	}
	return strings.Join(parts, " · ")
}

// polledLine says how the hooks of a harness attn sees without them (Codex,
// Antigravity) reach it, and its looks' failure while they fail.
func polledLine(hs model.HarnessStatus, now time.Time) string {
	word := model.HarnessFactsOf(hs.ID).HooksWord()
	line := word + " " + hooksLine(hs.Hooks, now)
	if w := hs.Hooks.Waiting; w != "" {
		line = word + " waiting for you: " + w
	}
	if w := hs.Hooks.Unsure; w != "" {
		line = word + " installed, but " + w
	}
	if n := hs.Poll.SkippedEntries; n > 0 {
		line += " · ⚠ " + unseenWords(n)
	}
	if p := hs.Poll; p.ConsecutiveFailures > 0 {
		line += fmt.Sprintf(" · ⚠ read failing %s: %s", count(p.ConsecutiveFailures, "time"), p.LastError)
	}
	return line
}

// unseenWords says that n of a harness's processes and sessions couldn't be
// looked at.
func unseenWords(n int) string {
	return fmt.Sprintf("attn can't see %d of its processes or sessions", n)
}

// keysLine says where the keys come from, or the first problem that keeps
// config.yaml from being used.
func keysLine(c model.ConfigFile, now time.Time) string {
	switch {
	case c.Path == "":
		return "the defaults: this daemon reads no config.yaml"
	case len(c.Problems) > 0:
		more := ""
		if n := c.ProblemCount() - 1; n > 0 {
			more = fmt.Sprintf(" (and %d more)", n)
		}
		return fmt.Sprintf("⚠ %s has problems, so attn keeps the keys and settings it last read well: %s%s; attn keys check lists them", c.Path, c.Problems[0], more)
	case !c.Exists:
		return "the defaults; " + c.Path + " changes them"
	}
	return fmt.Sprintf("%s of yours, from %s, read %s ago", count(c.Yours, "binding"), c.Path, model.FormatSince(now.Sub(c.ReadAt)))
}

// hooksLine says whether attn's hooks are installed and how their events
// are reaching the daemon.
func hooksLine(h model.Hooks, now time.Time) string {
	parts := make([]string, 0, 5)
	switch {
	case !h.Installed:
		parts = append(parts, "not installed (attn install hooks)")
	case h.Events == 0:
		parts = append(parts, "installed", "none heard yet")
	default:
		parts = append(parts, "installed")
	}
	if h.Events > 0 {
		parts = append(parts, "last heard "+model.FormatSince(now.Sub(h.LastEventAt))+" ago",
			fmt.Sprintf("%s, %d from the spool", count(h.Events, "event"), h.FromSpool))
	}
	if h.Unreadable > 0 {
		parts = append(parts, count(h.Unreadable, "spooled line")+" unreadable")
	}
	if h.Quiet > 0 {
		parts = append(parts, count(h.Quiet, "agent")+" quiet")
	}
	if h.Unmatched.Total() > 0 {
		parts = append(parts, unmatchedWords(h.Unmatched))
	}
	return strings.Join(parts, " · ")
}

// unmatchedWords says how many hook events attn couldn't link to a
// session, and why.
func unmatchedWords(u model.UnmatchedHooks) string {
	var why []string
	if u.AfterEnd > 0 {
		why = append(why, plural(u.AfterEnd, "after its session ended", "after their sessions ended"))
	}
	if u.UnknownSession > 0 {
		why = append(why, plural(u.UnknownSession, "from a session attn doesn't show", "from sessions attn doesn't show"))
	}
	if u.NoSession > 0 {
		why = append(why, fmt.Sprintf("%d naming no session", u.NoSession))
	}
	if u.NoProcess > 0 {
		why = append(why, fmt.Sprintf("%d not from a session's own process", u.NoProcess))
	}
	return fmt.Sprintf("%d unmatched: %s", u.Total(), strings.Join(why, ", "))
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// usageLine says where Claude's usage numbers come from and how reading and
// refreshing them is going.
func usageLine(src model.UsageSource, now time.Time) string {
	return sourceLine(cacheWords(src, now), src, now)
}

// usageWords describes what a harness held of its usage at the daemon's last
// read, for its own line.
func usageWords(src model.UsageSource, now time.Time) string {
	switch src.Cache {
	case model.UsageCached:
		return "usage from " + model.FormatSince(now.Sub(src.FetchedAt)) + " ago"
	case model.UsageNotCached:
		return "no usage reported yet"
	case model.UsageOtherAccount:
		return "usage held is another account's"
	case model.UsageNoAccount:
		return "no account with usage limits signed in"
	}
	if src.Error != "" {
		return "can't read its usage: " + src.Error
	}
	return "usage not read yet"
}

// sourceLine is what src held, in words, and how reading and refreshing it is
// going.
func sourceLine(held string, src model.UsageSource, now time.Time) string {
	parts := []string{held}
	if src.Error != "" && src.Cache != "" {
		parts = append(parts, "last read failed ("+src.Error+")")
	}
	if !src.RefreshedAt.IsZero() {
		ago := model.FormatSince(now.Sub(src.RefreshedAt)) + " ago"
		if src.RefreshError != "" {
			parts = append(parts, "refresh failed "+ago+" ("+src.RefreshError+")")
		} else {
			parts = append(parts, "refreshed "+ago)
		}
	}
	return strings.Join(parts, " · ")
}

// cacheWords describes what Claude's global config held of your usage at
// the daemon's last read.
func cacheWords(src model.UsageSource, now time.Time) string {
	switch src.Cache {
	case model.UsageCached:
		return fmt.Sprintf("cached in %s, fetched %s ago", src.File, model.FormatSince(now.Sub(src.FetchedAt)))
	case model.UsageNotCached:
		return "none cached in " + src.File + " yet"
	case model.UsageOtherAccount:
		return src.File + " caches another account's"
	case model.UsageNoAccount:
		return "no Claude account signed in (" + src.File + ")"
	}
	if src.Error != "" {
		return "can't read " + src.File + ": " + src.Error
	}
	return "not read yet"
}

// tokensLine reports the token reader's progress: files known, files not
// yet read to the end and what is left, its last pass, lines skipped, and the
// pass's error.
func tokensLine(t model.TokensStatus, now time.Time) string {
	if t.LastPassAt.IsZero() {
		return "no pass yet"
	}
	parts := []string{count(t.Files, "file")}
	if t.FilesBehind > 0 {
		parts = append(parts, fmt.Sprintf("%d behind (%s left)", t.FilesBehind, formatBytes(t.BytesBehind)))
	} else {
		parts = append(parts, "all read")
	}
	parts = append(parts, fmt.Sprintf("last pass %s ago, took %s", model.FormatSince(now.Sub(t.LastPassAt)),
		(time.Duration(t.LastPassMS)*time.Millisecond).String()))
	if t.SkippedLines > 0 {
		parts = append(parts, count(int(t.SkippedLines), "line")+" skipped (too long, or not understood)")
	}
	switch {
	case t.LastError != "" && t.ErrorSession != "":
		parts = append(parts, fmt.Sprintf("last error (conversation %s): %s", t.ErrorSession, t.LastError))
	case t.LastError != "":
		parts = append(parts, "last error: "+t.LastError)
	}
	return strings.Join(parts, " · ")
}

func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// storeLine is attn.db's size, its last backup, and what fails.
func storeLine(s model.StoreInfo, now time.Time) string {
	parts := []string{formatBytes(s.SizeBytes)}
	if s.LastBackupAt.IsZero() {
		parts = append(parts, "no backup yet")
	} else {
		parts = append(parts, "backed up "+model.FormatSince(now.Sub(s.LastBackupAt))+" ago")
	}
	if s.BackupError != "" {
		parts = append(parts, "backup failing ("+s.BackupError+")")
	}
	if s.WriteError != "" {
		parts = append(parts, "can't save since "+s.FailingSince.Local().Format(time.TimeOnly)+" ("+s.WriteError+")")
	}
	return strings.Join(parts, " · ")
}

// formatBytes is n in the largest binary unit it fills, to a tenth.
func formatBytes(n int64) string {
	const unit = 1 << 10
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	size, prefix := float64(n)/unit, "KMGT"
	for size >= unit && len(prefix) > 1 {
		size, prefix = size/unit, prefix[1:]
	}
	return fmt.Sprintf("%.1f %ciB", size, prefix[0])
}

func pollLine(st model.Status) string {
	p := st.Poll
	parts := []string{"every " + (time.Duration(p.IntervalMS) * time.Millisecond).String()}
	if p.AgeMS != nil {
		parts = append(parts, "last success "+model.FormatSince(time.Duration(*p.AgeMS)*time.Millisecond)+" ago")
	} else {
		parts = append(parts, "no success yet")
	}
	parts = append(parts, "took "+(time.Duration(p.DurationMS)*time.Millisecond).String())
	if p.LastError != "" {
		parts = append(parts, fmt.Sprintf("failing %d× (%s)", p.ConsecutiveFailures, p.LastError))
	}
	watchers := "watchers"
	if st.Watchers == 1 {
		watchers = "watcher"
	}
	parts = append(parts, fmt.Sprintf("%d %s", st.Watchers, watchers))
	return strings.Join(parts, " · ")
}
