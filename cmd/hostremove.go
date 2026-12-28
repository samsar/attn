package cmd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/safefile"
	"github.com/samsar/attn/internal/textutil"
)

func newHostRemoveCmd(d deps) *cobra.Command {
	var yes, forget bool
	var expected string
	cmd := &cobra.Command{
		Use:   "remove <name>",
		Short: "Take attn off a host, and the host out of config.yaml",
		Long: `Take attn off an ssh host and the host off this machine: its node stops,
lingering goes off if attn turned it on, the hooks attn put in Claude's
settings there come out, as do its plugin in OpenCode and Antigravity and
its hooks in Codex, ~/.attn there is removed, and the host leaves
config.yaml. The daemon releases that host and closes its ssh connection.
Each harness's own files there stay, and any agent in a terminal of yours
there runs on. It refuses while attn's tmux there holds a session, but
waits for one of an agent that attn is ending, 15 seconds at most. It asks
first (--yes answers yes).
--forget takes the host off this machine alone, for one attn can't reach,
saying what stays there. An exec host only leaves config.yaml, as attn
put nothing there. Run again, it finishes a removal cut off.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return d.removeHost(cmd.Context(), args[0], yes, forget, expected)
		},
	}
	cmd.Flags().StringVar(&expected, "ssh", "", "only remove the host if it still has this SSH destination")
	cmd.Flags().BoolVar(&yes, "yes", false, "remove it without asking")
	cmd.Flags().BoolVar(&forget, "forget", false, "take it off this machine alone, leaving what attn put there")
	return cmd
}

// removeHost takes attn off host name, then the host off this Mac.
func (d deps) removeHost(ctx context.Context, name string, yes, forget bool, expected string) error {
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	data, file, err := configIn(h)
	if err != nil {
		return err
	}
	if expected != "" && !slices.ContainsFunc(file.Hosts, func(x config.Host) bool { return x.Name == name && x.Provider == "" && x.SSH == expected }) {
		return fmt.Errorf("%s: its SSH destination changed, nothing removed", name)
	}
	at, err := d.reachIn(ctx, h, file, name)
	_, gone := errors.AsType[*noHostError](err)
	lacking, lacks := errors.AsType[*lackingError](err)
	asleep, held := errors.AsType[*notRunningError](err)
	exec := errors.Is(err, errExecHost)
	switch {
	case gone:
		return d.finishRemove(ctx, h, name)
	case (lacks || held) && !forget:
		return fmt.Errorf("%w: attn host remove %s --forget takes it out of config.yaml alone", err, name)
	case err != nil && !lacks && !exec && !held:
		return err
	}
	if _, err := config.EditHosts(data, name, nil); err != nil {
		return err
	}
	// The home is made, and its daemon running, before the host's lock or
	// attn's id is written into it.
	_, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	switch {
	case exec:
		if err := d.confirm(fmt.Sprintf("%s is an exec host: attn takes it out of config.yaml alone, as it put nothing there. Remove %s?", name, name), yes, "attn host remove"); err != nil {
			return err
		}
		return d.unhold(ctx, h, name, nil, nil, "")
	case lacks:
		host := lacking.host
		if err := d.confirm(fmt.Sprintf("%s is %s's machine %s, and this build has no provider %s: attn takes it out of config.yaml alone, and whatever attn put on that machine stays. Forget %s?",
			name, host.Provider, host.Machine, host.Provider, name), yes, "attn host remove"); err != nil {
			return err
		}
		return d.unhold(ctx, h, name, nil, nil, "; whatever attn put on "+host.Provider+"'s machine "+host.Machine+" stays")
	case held:
		if err := d.confirm(fmt.Sprintf("%s: attn takes it out of config.yaml alone, and whatever attn put on its machine stays. Forget %s?", asleep.why, name),
			yes, "attn host remove"); err != nil {
			return err
		}
		return d.unhold(ctx, h, name, nil, nil, "; whatever attn put on its machine stays")
	case forget:
		if err := d.confirm(fmt.Sprintf("attn host remove %s --forget takes %s off this machine alone: what attn put there stays (~/.attn, its node, lingering if attn turned it on). Forget %s?",
			name, name, name), yes, "attn host remove"); err != nil {
			return err
		}
	}
	lock, err := d.lockHost(ctx, h, name)
	if err != nil {
		return err
	}
	defer lock.Release()
	dest, err := at.destination()
	if err != nil {
		return err
	}
	side, err := d.host(h, name, target{dest: dest, shown: at.shown()})
	if err != nil {
		return err
	}
	if forget {
		return d.unhold(ctx, h, name, side, lock, "; anything of attn's there stays (~/.attn, its node): attn host add "+name+" ssh "+dest+" puts this machine back")
	}
	probe, err := d.probeEnded(ctx, c, side, name)
	if err != nil {
		return err
	}
	switch {
	case probe.Sessions > 0:
		return fmt.Errorf("%w: attn's tmux on %s holds %s: end them there (tmux -S ~/.attn/tmux/sock kill-server), then remove %s",
			hostinstall.ErrRefused, name, plural(probe.Sessions, "session", "sessions"), name)
	case probe.Unlisted:
		return fmt.Errorf("%w: %s", hostinstall.ErrRefused, hostinstall.UnlistedWords(name))
	}
	if err := d.confirm(removeQuestion(ctx, c, d.harnessesThere(h), name, probe), yes, "attn host remove"); err != nil {
		return err
	}
	log, closeLog := hostLog(h)
	defer closeLog()
	if len(hooksIn(probe.Record)) > 0 {
		takeHooksOut(ctx, d, side, name, *probe.Record)
	}
	r, err := side.Remove(ctx)
	if err != nil {
		log.Warn("host remove failed", "host", name, "why", textutil.Clean(err.Error(), 200))
		return fmt.Errorf("%s: removing attn there: %w", name, err)
	}
	log.Info("host removed", "host", name, "stopped", r.Stopped, "linger", r.Linger)
	return d.unhold(ctx, h, name, side, lock, removedWords(r))
}

// probeEnded looks at host name by side, once attn's tmux there holds no session
// that attn is ending, as of an agent you have just archived: a Codex takes a few
// seconds to quit. It waits while it holds those alone, for endingWithin at most.
func (d deps) probeEnded(ctx context.Context, c *client.Client, side hostSide, name string) (hostinstall.Probe, error) {
	var until time.Time // zero until it waits
	for {
		// Asked first: one that ends in between is no session of the look's.
		ending := endingOn(ctx, c, name)
		began := d.now()
		probe, err := side.Probe(ctx)
		now := d.now()
		switch {
		case err != nil:
			return probe, fmt.Errorf("%s: looking at the host: %w (attn host remove %s --forget takes it off this machine alone)", name, err, name)
		case probe.Sessions == 0, len(probe.Runs) < probe.Sessions, slices.ContainsFunc(probe.Runs, func(run string) bool { return !ending[run] }):
			return probe, nil
		case until.IsZero():
			until = now.Add(endingWithin)
			fmt.Fprintf(d.stdout, "%s: waiting for %s that attn is ending there\n", name, plural(probe.Sessions, "agent", "agents"))
		case now.Add(endingPace + now.Sub(began)).After(until): // the next look, as long as this one
			return probe, fmt.Errorf("%w: attn is ending %s in its tmux on %s still: try again in a moment", hostinstall.ErrRefused, plural(probe.Sessions, "agent", "agents"), name)
		}
		if err := d.pause(ctx, endingPace); err != nil {
			return probe, err
		}
	}
}

// endingWithin is how long it waits: a Codex has 5 s to quit before attn hangs it
// up, and what it leaves is ended in 4 s more. It looks endingPace after each look.
const (
	endingWithin = 15 * time.Second
	endingPace   = 500 * time.Millisecond
)

// endingOn is the runs on host name that attn is ending, by their ids there; none
// where the daemon doesn't say.
func endingOn(ctx context.Context, c *client.Client, name string) map[string]bool {
	left, err := c.Archived(ctx, "")
	if err != nil {
		return nil
	}
	ending := map[string]bool{}
	for _, a := range left.Agents {
		if a.Host == name && a.Left != nil && a.Left.Ending {
			ending[strings.TrimPrefix(a.RunID, node.OnHost(name, ""))] = true
		}
	}
	return ending
}

// outlivedOn is the agents of host name whose process attn ended as you archived
// them and that hasn't exited in time, by id: attn gone, it runs on. None where
// systemd keeps the node, as the removal then stops the scope that it runs in.
func outlivedOn(ctx context.Context, c *client.Client, name string) map[string]bool {
	held, err := c.Hosts(ctx)
	if err != nil || slices.ContainsFunc(held.Hosts, func(h model.Host) bool {
		return h.Name == name && h.Kept != nil && h.Kept.By == model.KeptBySystemd
	}) {
		return nil
	}
	left, err := c.Archived(ctx, "")
	if err != nil {
		return nil
	}
	outlived := map[string]bool{}
	for _, a := range left.Agents {
		if a.Host == name && a.Left != nil && a.Left.NotExited != nil && a.Left.NotExited.Unsure == "" {
			outlived[a.ID] = true
		}
	}
	return outlived
}

// hooksIn is where rec says attn put its hooks on a host: Claude's settings,
// its plugin's folder in OpenCode, Codex's hooks.json.
func hooksIn(rec *hostinstall.Record) []string {
	if rec == nil {
		return nil
	}
	var in []string
	for _, id := range rec.Recorded() {
		if one := rec.HooksOf(id); one.Hooks == hostinstall.HooksAttn {
			in = append(in, hooksPath(id, one.In))
		}
	}
	return in
}

// hooksPath is in, where harness id's hooks are, as attn names it. A harness
// this attn doesn't know, which a newer one put hooks in, is named as recorded.
func hooksPath(id, in string) string {
	if k, ok := adapter.Kinds.Get(id); ok {
		return k.Hooks.Path(in)
	}
	return in
}

// takeHooksOut takes the hooks attn put on host name, as rec says, out of the
// harnesses there, before the rest of attn goes. Where it can't, or the attn
// there doesn't know a harness a newer one put hooks in, it says what may stay,
// and the removal goes on: each hook left runs an attn that is gone, and prints
// nothing.
func takeHooksOut(ctx context.Context, d deps, side hostSide, name string, rec hostinstall.Record) {
	hooked, err := side.Hooks(ctx, hostinstall.HooksUninstall, rec.Recorded())
	if err != nil {
		fmt.Fprintf(d.stdout, "%s: attn's hooks may stay in %s (%s); without attn each does nothing: take them out there by hand\n",
			name, strings.Join(hooksIn(&rec), " and "), textutil.Clean(err.Error(), 200))
		return
	}
	for _, id := range rec.Recorded() {
		one := hooked.Of(id)
		if was := rec.HooksOf(id); one == nil && was.Hooks == hostinstall.HooksAttn {
			fmt.Fprintf(d.stdout, "%s: attn's hooks may stay in %s (attn there doesn't know %s); without attn each does nothing: take them out there by hand\n",
				name, hooksPath(id, was.In), model.HarnessWord(id))
		}
		if one == nil || !one.Changed {
			continue
		}
		if known, _ := config.HarnessOf(id); known.Always {
			fmt.Fprintf(d.stdout, "%s: attn's hooks taken out of %s\n", name, one.Path)
			continue
		}
		k, _ := adapter.Kinds.Get(id)
		fmt.Fprintf(d.stdout, "%s: attn's %s taken out of %s (%s)\n", name, model.HarnessFactsOf(k.ID).HooksWord(), model.HarnessWord(id), one.Path)
	}
}

// removeQuestion names what attn host remove takes off the host and what
// stays, cfg being the harnesses attn runs here.
func removeQuestion(ctx context.Context, c *client.Client, cfg config.Harnesses, name string, probe hostinstall.Probe) string {
	goes := []string{"its node"}
	if probe.Attn == hostinstall.HomeAttn {
		goes = append(goes, fmt.Sprintf("~/.attn (%s: the builds, the node's log)", hostinstall.Megabytes(probe.SizeKiB<<10)))
	}
	if probe.Record != nil && probe.Record.Linger == hostinstall.LingerAttn {
		goes = append(goes, "lingering, which attn turned on")
	}
	for _, in := range hooksIn(probe.Record) {
		goes = append(goes, "attn's hooks in "+in)
	}
	run, archived, ended := 0, 0, 0
	if list, err := c.Agents(ctx); err == nil {
		outlived := outlivedOn(ctx, c, name)
		for _, a := range list.Agents {
			// attn's tmux there holds no session by now (removeHost), so one it
			// held has ended, though the last look at the host may still show it.
			// Its process may have outlived it all the same.
			gone := a.Activity == model.ActivityEnded || a.RunID != "" && !outlived[a.ID]
			switch {
			case a.Host != name, gone && a.Left != nil:
			case gone:
				ended++
			case a.Left != nil:
				archived++
			default:
				run++
			}
		}
	}
	return fmt.Sprintf("attn host remove %s takes off %s: %s. %s files there stay, and the node's lines in the journal. %s Remove %s?",
		name, name, strings.Join(goes, "; "), whoseFiles(cfg, probe.Record), agentsLeft(run, archived, ended), name)
}

// agentsLeft says what becomes of the agents of a host attn leaves: run of them on
// the board and archived off it have sessions that run on, as in a terminal of
// yours, and ended are on the board with ones that don't.
func agentsLeft(run, archived, ended int) string {
	var words []string
	switch {
	case run == 0 && archived > 0:
		words = append(words, plural(archived, "archived agent there runs", "archived agents there run")+" on without attn.")
	case archived > 0:
		words = append(words, fmt.Sprintf("%d agents there run on without attn, %d of them archived.", run+archived, archived))
	case run > 0:
		words = append(words, plural(run, "agent there runs", "agents there run")+" on without attn.")
	}
	switch {
	case ended > 0:
		words = append(words, plural(ended, "agent on the board has", "agents on the board have")+" ended there already.")
	case len(words) == 0:
		words = append(words, "No agent there is on the board.")
	}
	return strings.Join(words, " ")
}

// whoseFiles names each harness whose files a removal leaves: Claude's and
// OpenCode's, and those of any other attn has on hosts that cfg turns on, or that
// rec, nil for none, holds.
func whoseFiles(cfg config.Harnesses, rec *hostinstall.Record) string {
	whose := make([]string, 0, len(config.Known))
	for _, k := range config.Known {
		if slices.Contains(hostinstall.OwnFields, k.ID) || cfg.Runs(k.ID) && model.HarnessFactsOf(k.ID).OnHosts() || rec != nil && slices.Contains(rec.Recorded(), k.ID) {
			whose = append(whose, model.HarnessWord(k.ID)+"'s")
		}
	}
	return inWords(whose)
}

// removedWords says what the removal did on the host.
func removedWords(r hostinstall.Removed) string {
	words := "; nothing of attn's left there"
	if r.Stopped {
		words = "; stopped its node" + words
	}
	switch r.Linger {
	case "off":
		words += "; lingering off, as before attn"
	case "left":
		words += "; lingering left on: sudo loginctl disable-linger there turns it off"
	}
	if r.NodeLeft != "" {
		words += "; a node attn didn't start runs on (pid " + r.NodeLeft + ")"
	}
	return words
}

// editHostConfig serializes the short read-modify-write across host
// commands. The per-host locks still cover installation and connection.
func editHostConfig(ctx context.Context, h home.Home, change func(safefile.File) ([]byte, error), before func(safefile.File) error) (bool, error) {
	lock, err := hostinstall.Lock(ctx, h.SSHDir(), ".config")
	if err != nil {
		return false, err
	}
	defer lock.Release()
	return safefile.Edit(h.Config(), 0o600, change, before)
}

// holdHost asks the daemon to pick up just this entry.
func (d deps) holdHost(ctx context.Context, h home.Home, c *client.Client, name string) (string, error) {
	return d.hostChange(ctx, h, name, "updating the host", "updated the host", c.HoldHost(ctx, name))
}

func (d deps) releaseHost(ctx context.Context, h home.Home, name string) (string, error) {
	if c, up := d.daemonUp(ctx, h); up {
		return d.hostChange(ctx, h, name, "releasing the host", "released the host", c.Unhold(ctx, name))
	}
	return d.restartForHosts(ctx, h, name)
}

// hostChange falls back to restarting only when an older daemon lacks
// the live host endpoint. A refused change is never retried as a restart.
func (d deps) hostChange(ctx context.Context, h home.Home, name, doing, done string, err error) (string, error) {
	if err == nil {
		return done, nil
	}
	if api, ok := errors.AsType[*client.APIError](err); !ok || api.Status != http.StatusNotFound {
		return "", fmt.Errorf("%s: %s: %w", name, doing, err)
	}
	return d.restartForHosts(ctx, h, name)
}

func (d deps) restartForHosts(ctx context.Context, h home.Home, name string) (string, error) {
	if _, err := d.restartDaemon(ctx, h); err != nil {
		return "", fmt.Errorf("%s: restarting the daemon: %w", name, err)
	}
	return "restarted the daemon", nil
}

// unhold takes host name out of config.yaml and releases the host,
// then closes attn's master for it (side, nil for an exec host) and
// removes its lock. Stop dialing first so no new master opens.
func (d deps) unhold(ctx context.Context, h home.Home, name string, side hostSide, lock *hostinstall.HostLock, did string) error {
	if _, err := editHostConfig(ctx, h, func(f safefile.File) ([]byte, error) {
		return config.EditHosts(f.Data, name, nil)
	}, nil); err != nil {
		return fmt.Errorf("%s: taking it out of config.yaml: %w", name, err)
	}
	action, err := d.releaseHost(ctx, h, name)
	if err != nil {
		return err
	}
	if side != nil {
		if err := side.Close(ctx); err != nil {
			return fmt.Errorf("%s: closing attn's ssh master: %w", name, err)
		}
	}
	if lock != nil {
		if err := lock.Remove(); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	fmt.Fprintf(d.stdout, "%s: out of config.yaml; %s%s\n", name, action, did)
	return nil
}

// finishRemove completes a removal interrupted after editing config.yaml.
func (d deps) finishRemove(ctx context.Context, h home.Home, name string) error {
	if _, err := d.heldHost(ctx, name); err != nil {
		return err
	}
	return d.dropHeld(ctx, h, name, "")
}

// heldHost is host name as the daemon holds it. This Mac, which it always
// holds and config.yaml never names, is none to take off.
func (d deps) heldHost(ctx context.Context, name string) (model.Host, error) {
	if name == model.HostLocal {
		return model.Host{}, fmt.Errorf("%s is this machine, which attn always holds", name)
	}
	_, c, err := d.connect(ctx)
	if err != nil {
		return model.Host{}, err
	}
	held, err := c.Hosts(ctx)
	if err != nil {
		return model.Host{}, err
	}
	i := slices.IndexFunc(held.Hosts, func(x model.Host) bool { return x.Name == name })
	if i < 0 {
		return model.Host{}, fmt.Errorf("attn holds no host %s", name)
	}
	return held.Hosts[i], nil
}

// dropHeld releases a host already absent from config.yaml.
func (d deps) dropHeld(ctx context.Context, h home.Home, name, did string) error {
	action, err := d.releaseHost(ctx, h, name)
	if err != nil {
		return err
	}
	fmt.Fprintf(d.stdout, "%s: out of config.yaml already; %s%s\n", name, action, did)
	return nil
}
