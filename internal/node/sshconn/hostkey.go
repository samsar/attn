package sshconn

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/textutil"
)

// A host key ssh doesn't know is one a person checks and trusts, as ssh's
// own yes would have them do, but in attn: FetchKey has ssh fetch it into a
// file of attn's, logging in nowhere, and TrustKey fetches it again and
// adds it to the first of your known hosts files where it is the key you
// were shown. ssh writes its line itself, as it would to your own file, so
// your config's HostKeyAlias, Port, HashKnownHosts and ProxyJump apply.

const (
	// fetchWait bounds a fetch of the host's key.
	fetchWait = 30 * time.Second
	// maxFetched is as much of the file a fetch writes as is read.
	maxFetched = 64 << 10
)

// ErrUnknownKey means ssh refused the host's key as one it doesn't know,
// not one that changed: a person can check it and trust it. A failure that
// is one is wire.ErrNeedsYou too.
var ErrUnknownKey = errors.New("ssh doesn't know the host's key")

// errNoSuchKey means the host has no key of the type asked for.
var errNoSuchKey = errors.New("the host has no key of that type")

// HostKey is a host's key as ssh fetched it: the lines ssh writes for it
// to known_hosts, the key's type as ssh-keygen -l names it (ED25519, RSA,
// ECDSA…), its fingerprint (SHA256:…), and which other hosts you trust it
// for already.
type HostKey struct {
	Lines       []string
	Type        string
	Fingerprint string
	Also        Elsewhere
}

// line is the key as its lines hold it, the zero one for no key.
func (k HostKey) line() knownLine {
	if len(k.Lines) == 0 {
		return knownLine{}
	}
	known, _ := parseKnown(k.Lines[0])
	return known
}

// String is the key as a person checks it: ED25519 SHA256:….
func (k HostKey) String() string { return k.Type + " " + k.Fingerprint }

// Trusted is a host key trusted: the key, and the file its lines went to,
// as is and as shown, your home written ~.
type Trusted struct {
	Key         HostKey
	File, Shown string
}

// OtherKeyError is a host key fetched to be trusted that isn't the one
// asked for: nothing was written.
type OtherKeyError struct {
	Key  HostKey
	Want string
}

func (e *OtherKeyError) Error() string {
	return fmt.Sprintf("the host's key is %s, not %s", e.Key, e.Want)
}

// fingerprint is a fingerprint as ssh-keygen -l prints it: SHA256: and 43
// characters of base64.
var fingerprint = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)

// ValidFingerprint reports whether s is a fingerprint as ssh-keygen -l
// prints it, SHA256:….
func ValidFingerprint(s string) bool { return fingerprint.MatchString(s) }

// plainPath is a path ssh reads as it is in an option: no space, quote, %
// or ~.
var plainPath = regexp.MustCompile(`^[A-Za-z0-9/._-]+$`)

// fetchArgv is ssh's argv to fetch the host's key into known, a file of
// attn's alone: a key it hasn't seen taken there and nowhere else. options
// come first, as ssh takes the first of an option.
func (c *Conn) fetchArgv(known string, options ...string) []string {
	return c.keyArgv(append(slices.Clone(options), "BatchMode=yes", "StrictHostKeyChecking=accept-new",
		"UserKnownHostsFile="+known, "GlobalKnownHostsFile=/dev/null")...)
}

// keyArgv is ssh's argv, with options, to go no further than the host's key:
// no way to log in offered, so it logs in nowhere, no master, as a live one
// would skip the key exchange, and nothing forwarded; your config, -F where
// Config names one, applies as to every call.
func (c *Conn) keyArgv(options ...string) []string {
	argv := []string{c.opts.SSH, "-T"}
	for _, o := range options {
		argv = append(argv, "-o", o)
	}
	argv = append(argv, "-o", "UpdateHostKeys=no",
		"-o", "PreferredAuthentications=none", "-o", "ConnectTimeout=15", "-o", "ConnectionAttempts=1",
		"-o", "ControlMaster=no", "-o", "ControlPath=none",
		"-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "ClearAllForwardings=yes",
		"-o", "PermitLocalCommand=no", "-o", "RemoteCommand=none", "-o", "RequestTTY=no", "-o", "LogLevel=ERROR")
	if c.opts.Config != "" {
		argv = append(argv, "-F", c.opts.Config)
	}
	return append(argv, "--", c.opts.Destination, "true")
}

// FetchKey has ssh fetch the host's key, logging in nowhere, and finds which
// other hosts your known hosts files hold it for.
func (c *Conn) FetchKey(ctx context.Context) (HostKey, error) {
	key, err := c.fetch(ctx)
	if err != nil {
		return HostKey{}, err
	}
	resolved, err := c.resolved(ctx)
	if err != nil {
		return HostKey{}, err
	}
	key.Also = elsewhere(key, c.knownFiles(resolved))
	return key, nil
}

// fetch has ssh fetch the host's key into a file in a folder of its own
// (0700), removed after, with options, as -o takes them, before attn's. It is
// fetched where ssh wrote a line, whatever ssh's exit; none is a failure in
// ssh's words, errNoSuchKey for a host without a key of the types asked for.
// ssh refuses only the key of a host on the way, as it takes this one's, but
// for one RevokedHostKeys names or KnownHostsCommand holds another for.
func (c *Conn) fetch(ctx context.Context, options ...string) (HostKey, error) {
	dir, err := os.MkdirTemp("", "attn-hostkey-")
	if err != nil {
		return HostKey{}, fmt.Errorf("make a folder for the host's key: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	known := filepath.Join(dir, "known_hosts")
	if !plainPath.MatchString(known) {
		return HostKey{}, fmt.Errorf("the temporary folder %s holds characters ssh would read in an option: set TMPDIR to a plain path", dir)
	}
	_, code, words, err := c.run(ctx, c.fetchArgv(known, options...), nil, fetchWait)
	if err != nil {
		return HostKey{}, err
	}
	fetched, err := readCapped(known, maxFetched)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return HostKey{}, err
	}
	if strings.Contains(words, "no matching host key type found") {
		return HostKey{}, errNoSuchKey
	}
	if len(bytes.TrimSpace(fetched)) == 0 {
		if c.opts.Shown != "" {
			words = strings.ReplaceAll(words, c.opts.Destination, c.opts.Shown)
		}
		said := textutil.OneLine(words)
		words = textutil.Clean(words, 200)
		if refusesKey(said) && strings.Contains(said, heldByCommand) {
			return HostKey{}, fmt.Errorf("%w: ssh refuses a host key on reaching %s, as KnownHostsCommand in your ssh config gives another, which attn doesn't write: %s: put that right by hand once you know why it changed", wire.ErrNeedsYou, c.shown(), words)
		}
		if refusesKey(said) && !strings.Contains(said, revokedByFile) {
			return HostKey{}, fmt.Errorf("%w: ssh refuses the key of a host on the way to %s (ProxyJump), not its own: %s: ssh to that one by hand first", wire.ErrNeedsYou, c.shown(), words)
		}
		if words == "" {
			words = fmt.Sprintf("it wrote none (exit status %d)", code)
		}
		return HostKey{}, fmt.Errorf("ssh couldn't fetch %s's host key: %s", c.shown(), words)
	}
	return readHostKey(fetched)
}

// TrustKey fetches the host's key again and, where its fingerprint is
// want, the one you were shown, appends its lines as ssh wrote them to the
// first file of your UserKnownHostsFile, as ssh -G names it, the folder made
// 0700 and the file 0600 where missing. Another key is an *OtherKeyError,
// and nothing is written.
func (c *Conn) TrustKey(ctx context.Context, want string) (Trusted, error) {
	key, err := c.FetchKey(ctx)
	if err != nil {
		return Trusted{}, err
	}
	if key.Fingerprint != want {
		return Trusted{Key: key}, &OtherKeyError{Key: key, Want: want}
	}
	file, err := c.KnownHosts(ctx)
	if err != nil {
		return Trusted{Key: key}, err
	}
	if err := appendLines(file, key.Lines); err != nil {
		return Trusted{Key: key}, err
	}
	return Trusted{Key: key, File: file, Shown: textutil.Tilde(file, c.home())}, nil
}

// KnownHosts is the file ssh adds a new key of the host's to, the first
// of its UserKnownHostsFile, as ssh -G says, connecting nowhere.
func (c *Conn) KnownHosts(ctx context.Context) (string, error) {
	out, err := c.resolved(ctx)
	if err != nil {
		return "", err
	}
	files := option(out, "userknownhostsfile")
	if files == "" {
		return "", errors.New("ssh -G names no known hosts file")
	}
	return firstKnownHosts(files, c.home())
}

// home is the home ssh's ~ stands for: the HOME it runs with, else this
// process's.
func (c *Conn) home() string {
	for _, kv := range c.opts.Env {
		if home, ok := strings.CutPrefix(kv, "HOME="); ok && home != "" {
			return home
		}
	}
	home, _ := os.UserHomeDir()
	return home
}

// splitFiles is each of the files ssh -G names for an option that takes
// several, files, which it prints with each path expanded and a space between
// them, none quoted: a path holding a space then a / or ~ can't be told from
// two, which no home's is. A ~ ssh left is home.
func splitFiles(files, home string) []string {
	files = strings.TrimSpace(files)
	var out []string
	from := 0
	for i := 1; i <= len(files); i++ {
		if i < len(files) && (files[i-1] != ' ' || files[i] != '/' && files[i] != '~') {
			continue
		}
		file := strings.TrimSpace(files[from:i])
		switch {
		case file == "~" && home != "":
			file = home
		case strings.HasPrefix(file, "~/") && home != "":
			file = filepath.Join(home, file[2:])
		}
		out, from = append(out, file), i
	}
	return out
}

// firstKnownHosts is the first of the files ssh -G names for
// UserKnownHostsFile, files (splitFiles). One ssh keeps no key in (none,
// /dev/null), or that isn't absolute, is refused.
func firstKnownHosts(files, home string) (string, error) {
	first := ""
	if all := splitFiles(files, home); len(all) > 0 {
		first = all[0]
	}
	switch {
	case first == "none" || first == os.DevNull:
		return "", fmt.Errorf("your ssh config's UserKnownHostsFile is %s, so ssh keeps no host key attn could add to", first)
	case !filepath.IsAbs(first):
		return "", fmt.Errorf("ssh's known hosts file, %q, isn't a path attn can add to", first)
	}
	return filepath.Clean(first), nil
}

// appendLines appends lines to file, each ending in a newline, after one
// where the file doesn't end in one: the folder made 0700 and the file
// 0600 where missing, the lines written at once, at its end. A file that
// isn't a regular one is refused.
func appendLines(file string, lines []string) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return fmt.Errorf("make the folder of %s: %w", file, err)
	}
	f, err := os.OpenFile(file, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s isn't a file attn can add a line to", file)
	}
	var b []byte
	if size := info.Size(); size > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, size-1); err != nil {
			return fmt.Errorf("read %s: %w", file, err)
		}
		if last[0] != '\n' {
			b = append(b, '\n')
		}
	}
	for _, line := range lines {
		b = append(append(b, line...), '\n')
	}
	if _, err := f.Write(b); err != nil {
		return fmt.Errorf("add to %s: %w", file, err)
	}
	return f.Close()
}

// readHostKey reads the lines a fetch wrote: one or more, each a host's
// key as ssh writes it to known_hosts (its hosts, plain or hashed, the
// key's type and the key), all of one key, as CheckHostIP's line for the
// address is.
func readHostKey(fetched []byte) (HostKey, error) {
	var k HostKey
	for line := range strings.SplitSeq(string(fetched), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		typ, fp, err := lineKey(line)
		if err != nil {
			return HostKey{}, err
		}
		if k.Fingerprint != "" && fp != k.Fingerprint {
			return HostKey{}, errors.New("ssh fetched two keys for the host, where attn expects one")
		}
		k.Lines, k.Type, k.Fingerprint = append(k.Lines, line), typ, fp
	}
	if len(k.Lines) == 0 {
		return HostKey{}, errors.New("ssh fetched no key for the host")
	}
	return k, nil
}

// lineKey is the type and fingerprint of the key a known_hosts line holds,
// as ssh-keygen -l says them: SHA256: and the unpadded base64 of the
// SHA-256 of the key as it is sent. A line that isn't one ssh writes, or
// whose key isn't of its type, is refused.
func lineKey(line string) (typ, fp string, err error) {
	for _, r := range line {
		if r < ' ' || r > '~' {
			return "", "", errors.New("ssh wrote a host key line attn can't read")
		}
	}
	known, ok := parseKnown(line)
	if !ok || known.marker != "" {
		return "", "", errors.New("ssh wrote a host key line attn can't read")
	}
	return known.hostKey()
}

// keyType is a key's type as ssh-keygen -l names it.
func keyType(name string) string {
	switch {
	case name == "ssh-ed25519":
		return "ED25519"
	case name == "sk-ssh-ed25519@openssh.com":
		return "ED25519-SK"
	case name == "ssh-mldsa44-ed25519@openssh.com":
		return "MLDSA44-ED25519"
	case name == "ssh-rsa":
		return "RSA"
	case strings.HasPrefix(name, "ecdsa-sha2-"):
		return "ECDSA"
	case name == "sk-ecdsa-sha2-nistp256@openssh.com":
		return "ECDSA-SK"
	case name == "ssh-dss":
		return "DSA"
	}
	return strings.ToUpper(name)
}

// readCapped reads file, at most limit bytes of it.
func readCapped(file string, limit int64) ([]byte, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("ssh fetched more than %d bytes of host keys", limit)
	}
	return b, nil
}
