package cmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/node/sshconn"
	"github.com/samsar/attn/internal/node/wire"
)

// A host key that changed: ssh refuses it, and attn puts the new one in the
// old one's place in your known hosts only once you saw both and typed the
// host's name, or named the new one's fingerprint. Never by --yes.

const (
	hostKeyFlag    = "--host-key"
	replaceKeyFlag = "--replace-host-key"
	// changedMeans is what a changed key can mean, said with it.
	changedMeans = "A rebuilt machine has a new key; so does someone in between"
	// knownHostsLock names the lock held as a key is replaced: no host's name,
	// for its _.
	knownHostsLock = "known_hosts"
)

// keysTrusted are the host keys a command is told you trust, by fingerprint:
// trust, new to ssh, and replace, in the place of one that changed.
type keysTrusted struct{ trust, replace string }

func (k *keysTrusted) flags(cmd *cobra.Command) {
	cmd.Flags().StringVar(&k.trust, strings.TrimPrefix(hostKeyFlag, "--"), "", "trust the host's key, new to ssh, where its fingerprint is this one (SHA256:…)")
	k.replaceFlag(cmd)
}

func (k *keysTrusted) replaceFlag(cmd *cobra.Command) {
	cmd.Flags().StringVar(&k.replace, strings.TrimPrefix(replaceKeyFlag, "--"), "", "replace the host's key that changed, where the new one's fingerprint is this one (SHA256:…)")
}

// check checks that each one given is a fingerprint as ssh-keygen -l prints
// it.
func (k keysTrusted) check() error {
	for _, f := range k.given() {
		if !sshconn.ValidFingerprint(f.value) {
			return fmt.Errorf("%s takes a key's fingerprint as ssh-keygen -l prints it, SHA256: and 43 characters, not %q", f.flag, f.value)
		}
	}
	return nil
}

type keyFlag struct{ flag, value string }

func (k keysTrusted) given() []keyFlag {
	return slices.DeleteFunc([]keyFlag{{hostKeyFlag, k.trust}, {replaceKeyFlag, k.replace}}, func(f keyFlag) bool { return f.value == "" })
}

// String is k as the flags that gave it.
func (k keysTrusted) String() string {
	given := k.given()
	flags := make([]string, len(given))
	for i, f := range given {
		flags[i] = f.flag + " " + f.value
	}
	return strings.Join(flags, " ")
}

// forSSH says what kind of host the first of k's flags is for.
func (k keysTrusted) forSSH() string {
	if k.trust != "" {
		return hostKeyFlag + " trusts the key of a host you reach by ssh"
	}
	return replaceKeyFlag + " replaces the key of a host you reach by ssh"
}

func newHostKeyCmd(d deps) *cobra.Command {
	var keys keysTrusted
	cmd := &cobra.Command{
		Use:   "key <name>",
		Short: "Show a host's key that changed beside the one you trust, and replace it if you say so",
		Long: `Show the key a host has now beside the one you trust, where ssh refuses it
as another: a machine rebuilt under the same name has a new key, and so
does someone in between. Check the new one against the host's own
(ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub there, or what your
provider shows), then type the host's name to trust it in the old one's
place. Any other answer changes nothing. With no terminal, or in one,
--replace-host-key SHA256:… names the new key instead; nothing else
answers.

attn fetches the key with ssh, logging in nowhere, and again as it replaces
it: another than the one shown is refused. It takes that host's lines for
the old key out of the first of your known hosts files, adds the new one's
as ssh writes them, and leaves every other line as it was, with a copy of
the file as it was beside it (known_hosts.attn-<time>, the newest three).
Then the daemon dials the host at once. A key marked revoked, a host with a
certificate authority, and an old key in another file are refused, saying
where to look.

For a host attn doesn't hold yet, attn host add <name> ssh <destination>
asks the same. On the board, N in Hosts does this on a host whose key
changed, and A on an add that failed for one.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := keys.check(); err != nil {
				return err
			}
			return d.hostKey(cmd.Context(), args[0], keys.replace)
		},
	}
	keys.replaceFlag(cmd)
	return cmd
}

// hostKey has you replace the key of host name, which attn holds, where it
// changed, then has the daemon dial it. want is the fingerprint
// --replace-host-key gave.
func (d deps) hostKey(ctx context.Context, name, want string) error {
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	r, err := d.hostReach(ctx, h, name)
	if err != nil {
		return err
	}
	if r.provider != config.StaticProvider {
		return fmt.Errorf("attn host key is for a host you reach by ssh <destination>, and %s is %s's machine %s: once you know why its key changed, ssh-keygen -R <its host> removes the old one",
			name, r.provider, r.host.Machine)
	}
	dest, err := r.destination()
	if err != nil {
		return err
	}
	// attn's id is written into the home, which only config.yaml may be in.
	if err := h.Ensure(slog.Default()); err != nil {
		return err
	}
	side, err := d.host(h, name, target{dest: dest})
	if err != nil {
		return err
	}
	switch err := d.replaceKey(ctx, h, side, name, dest, want); {
	case errors.Is(err, errDeclined):
		return err
	case errors.Is(err, sshconn.ErrUnknownKey):
		return fmt.Errorf("%s: %w: attn host add %s shows it, and asks", name, err, name)
	case err != nil:
		return fmt.Errorf("%s: %w", name, err)
	}
	if err := d.dialNow(ctx, h, name); err != nil {
		return fmt.Errorf("%s: the daemon wasn't asked to dial it: %w", name, err)
	}
	return nil
}

// replaceKey has you replace the key of host name, at dest, where ssh refuses
// the one it has now as another than the one you trust. want, the new one's
// fingerprint, answers; else a terminal asks for the host's name, and without
// one it needs you, naming both keys and the flag. The key is fetched again
// as it is replaced, and another than the one shown is refused. Where a key
// you trust is the host's still, that is said, and nothing done.
func (d deps) replaceKey(ctx context.Context, h home.Home, side hostSide, name, dest, want string) error {
	change, err := side.ChangedKey(ctx)
	if err != nil {
		return err
	}
	log, closeLog := hostLog(h)
	defer closeLog()
	// Another key than the one you saw may be someone in between.
	another := func(change sshconn.KeyChange, said string) error {
		log.Warn("host key not replaced: it isn't the one shown", "host", name, "shown", said, "fetched", change.Now.String())
		return changedNeedsYou(dest, change, said)
	}
	switch {
	case len(change.Old) == 0:
		d.sayTrusted(name, dest, change)
		return nil
	case want == change.Now.Fingerprint:
	case want != "":
		return another(change, want)
	case !d.isTerminal():
		return changedNeedsYou(dest, change, "")
	default:
		if err := d.askToReplace(name, dest, change); err != nil {
			return err
		}
	}
	// One at a time, whatever the host, and only once you answered: each reads
	// the file, keeps a copy of it and prunes the others'.
	lock, err := d.lock(ctx, name, "another attn replaces a key in your known hosts", func(ctx context.Context) (*hostinstall.HostLock, error) {
		return hostinstall.Lock(ctx, h.SSHDir(), knownHostsLock)
	})
	if err != nil {
		return err
	}
	defer lock.Release()
	done, err := side.ReplaceKey(ctx, change)
	if _, other := errors.AsType[*sshconn.OtherKeyError](err); other {
		return another(done.KeyChange, change.Now.Fingerprint)
	}
	if err != nil {
		return fmt.Errorf("replacing %s's host key: %w", dest, err)
	}
	if done.Kept == "" {
		d.sayTrusted(name, dest, done.KeyChange)
		return nil
	}
	log.Info("host key replaced", "host", name, "old", keyList(done.Old), "new", done.Now.String())
	if done.Unpruned != nil {
		fmt.Fprintf(d.stdout, "%s: older copies of %s are left: %v\n", name, done.Shown, done.Unpruned)
	}
	fmt.Fprintf(d.stdout, "%s: %s's host key replaced in %s by %s; the file as it was is %s\n", name, dest, done.Shown, done.Now, done.Kept)
	return nil
}

// sayTrusted says which key you trust is host name's still, and, where ssh
// fetched another of its keys, that one, which you don't.
func (d deps) sayTrusted(name, dest string, change sshconn.KeyChange) {
	also := ""
	if change.Now.Fingerprint != change.Trusted.Fingerprint {
		also = fmt.Sprintf("; its %s is new to ssh", change.Now)
	}
	fmt.Fprintf(d.stdout, "%s: %s's host key is one you trust, %s: there is nothing to replace%s\n", name, dest, change.Trusted, also)
}

// askToReplace shows both keys, whole, a line each, and has you type the host
// as you reach it to trust the new one: anything else is errDeclined.
func (d deps) askToReplace(name, dest string, change sshconn.KeyChange) error {
	host := config.DestinationHost(dest)
	fmt.Fprintf(d.stdout, "%s: %s's host key changed\n", name, dest)
	for _, key := range change.Old {
		fmt.Fprintf(d.stdout, "  was  %s\n", key)
	}
	fmt.Fprintf(d.stdout, "  now  %s\n%s.\n%s: type %s to trust the new key: ", change.Now, changedMeans, name, host)
	answer, err := bufio.NewReader(d.stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if strings.TrimSpace(answer) != host {
		return errDeclined
	}
	return nil
}

// changedNeedsYou is a host key that changed and that you haven't said to
// trust: the old and the new, not the one you said, where you named one, and
// what replaces it. The board reads both keys from these words.
func changedNeedsYou(dest string, change sshconn.KeyChange, said string) error {
	words := fmt.Sprintf("%s's host key changed: %s, now %s", dest, keyList(change.Old), change.Now)
	if said != "" {
		words += ", not " + said + ", which you said to trust"
	}
	return fmt.Errorf("%w: %s. %s; if it is the host's, %s %s replaces it", wire.ErrNeedsYou, words, changedMeans, replaceKeyFlag, change.Now.Fingerprint)
}

// keyList is keys, as each is shown.
func keyList(keys []sshconn.HostKey) string {
	shown := make([]string, len(keys))
	for i, key := range keys {
		shown[i] = key.String()
	}
	return strings.Join(shown, ", ")
}
