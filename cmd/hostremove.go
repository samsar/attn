package cmd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/safefile"
	"github.com/samsar/attn/internal/textutil"
)

func newHostRemoveCmd(d deps) *cobra.Command {
	var yes, forget bool
	cmd := &cobra.Command{
		Use:   "remove <name>",
		Short: "Take attn off a host, and the host out of config.yaml",
		Long: `Take attn off an ssh host and the host off this Mac: its node stops,
lingering goes off if attn turned it on, the hooks attn put in Claude's
settings there come out, and its plugin in OpenCode, ~/.attn there is
removed, and the host leaves config.yaml, attn's ssh master for it closed
and the daemon restarted. Claude's and OpenCode's files there stay, and so
do the sessions of the agents that leave the board. It refuses while
attn's tmux there holds a session. It asks first (--yes answers yes).
--forget takes the host off this Mac alone, for one attn can't reach,
saying what stays there. An exec host only leaves config.yaml, as attn
put nothing there. Run again, it finishes a removal cut off.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return d.removeHost(cmd.Context(), args[0], yes, forget)
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "remove it without asking")
	cmd.Flags().BoolVar(&forget, "forget", false, "take it off this Mac alone, leaving what attn put there")
	return cmd
}

// removeHost takes attn off host name, then the host off this Mac.
func (d deps) removeHost(ctx context.Context, name string, yes, forget bool) error {
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	data, file, err := configIn(h)
	if err != nil {
		return err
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
		if err := d.confirm(fmt.Sprintf("attn host remove %s --forget takes %s off this Mac alone: what attn put there stays (~/.attn, its node, lingering if attn turned it on). Forget %s?",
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
		return d.unhold(ctx, h, name, side, lock, "; anything of attn's there stays (~/.attn, its node): attn host add "+name+" ssh "+dest+" puts this Mac back")
	}
	probe, err := side.Probe(ctx)
	if err != nil {
		return fmt.Errorf("%s: looking at the host: %w (attn host remove %s --forget takes it off this Mac alone)", name, err, name)
	}
	switch {
	case probe.Sessions > 0:
		return fmt.Errorf("%w: attn's tmux on %s holds %s: end them there (tmux -S ~/.attn/tmux/sock kill-server), then remove %s",
			hostinstall.ErrRefused, name, plural(probe.Sessions, "session", "sessions"), name)
	case probe.Unlisted:
		return fmt.Errorf("%w: %s", hostinstall.ErrRefused, hostinstall.UnlistedWords(name))
	}
	if err := d.confirm(removeQuestion(ctx, c, name, probe), yes, "attn host remove"); err != nil {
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

// hooksIn is where rec says attn put its hooks on a host: Claude's settings,
// its plugin's folder in OpenCode.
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
// stays.
func removeQuestion(ctx context.Context, c *client.Client, name string, probe hostinstall.Probe) string {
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
	agents := "No agent there is on the board."
	if list, err := c.Agents(ctx); err == nil {
		n := 0
		for _, a := range list.Agents {
			if a.Host == name {
				n++
			}
		}
		switch {
		case n == 1:
			agents = "1 agent there leaves the board, its session running on."
		case n > 1:
			agents = fmt.Sprintf("%d agents there leave the board, their sessions running on.", n)
		}
	}
	return fmt.Sprintf("attn host remove %s takes off %s: %s. %s files there stay, and the node's lines in the journal. %s Remove %s?",
		name, name, strings.Join(goes, "; "), whoseFiles(), agents, name)
}

// whoseFiles names each harness attn runs on hosts, as whose files a removal
// leaves: Claude's and OpenCode's.
func whoseFiles() string {
	whose := make([]string, 0, len(config.Known))
	for _, k := range config.Known {
		if model.HarnessFactsOf(k.ID).OnHosts() {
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

// unhold takes host name out of config.yaml and restarts the daemon,
// then closes attn's master for it (side, nil for an exec host) and
// removes its lock, saying so. The daemon goes first: until it stops, it
// may dial the host again, opening a master that would outlive it.
func (d deps) unhold(ctx context.Context, h home.Home, name string, side hostSide, lock *hostinstall.HostLock, did string) error {
	if _, err := safefile.Edit(h.Config(), 0o600, func(f safefile.File) ([]byte, error) {
		return config.EditHosts(f.Data, name, nil)
	}, nil); err != nil {
		return fmt.Errorf("%s: taking it out of config.yaml: %w", name, err)
	}
	if _, err := d.restartDaemon(ctx, h); err != nil {
		return fmt.Errorf("%s: restarting the daemon: %w", name, err)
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
	fmt.Fprintf(d.stdout, "%s: out of config.yaml; restarted the daemon%s\n", name, did)
	return nil
}

// finishRemove restarts a daemon that holds a host config.yaml no longer
// names, as a removal cut off before its restart leaves it.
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
		return model.Host{}, fmt.Errorf("%s is this Mac, which attn always holds", name)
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

// dropHeld restarts the daemon, which holds host name though config.yaml
// no longer names it, then says so, and did.
func (d deps) dropHeld(ctx context.Context, h home.Home, name, did string) error {
	if _, err := d.restartDaemon(ctx, h); err != nil {
		return fmt.Errorf("%s: restarting the daemon: %w", name, err)
	}
	fmt.Fprintf(d.stdout, "%s: out of config.yaml already; restarted the daemon%s\n", name, did)
	return nil
}
