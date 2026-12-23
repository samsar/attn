package sshconn

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/safefile"
	"github.com/samsar/attn/internal/textutil"
)

// Your known hosts files hold the keys you trust. They say, of a key new to
// ssh, which other hosts you trust it for already, as ssh's own question
// does; and, of one that changed, which key it was: KeyChange shows both, and
// ReplaceKey puts the new one in place of the old, once you said so. Only the
// first of your files is ever written, whole and by this alone, with a copy
// of it as it was beside it.

const (
	// keygenPath is the ssh-keygen attn runs, the system's, as Path is.
	keygenPath = "/usr/bin/ssh-keygen"
	// keptCopies is how many copies of a known hosts file as it was are kept.
	keptCopies = 3
	// copyMark is between a file's name and when a copy of it was made,
	// copyTime says how.
	copyMark = ".attn-"
	copyTime = "20060102-150405.000" // UTC, so that names sort by age
	// maxHostRunes is as much of a name in a known hosts file as is shown.
	maxHostRunes = 64

	markRevoked   = "@revoked"
	markAuthority = "@cert-authority"
)

// Elsewhere is where else you trust a host's key: the names your known hosts
// files hold it for, and how many more they hold hashed, which nobody can
// read.
type Elsewhere struct {
	Names  []string
	Hashed int
}

// Words says so of a key: the key you trust for old.example, or "" where you
// trust it for no other host.
func (e Elsewhere) Words() string {
	shown := e.Names[:min(len(e.Names), 2)]
	more := len(e.Names) - len(shown) + e.Hashed
	switch {
	case len(e.Names) == 0 && e.Hashed == 0:
		return ""
	case len(e.Names) == 0 && e.Hashed == 1:
		return "the key of a host you trust already (its name is hashed)"
	case len(e.Names) == 0:
		return "the key of hosts you trust already (their names are hashed)"
	case more > 0:
		return fmt.Sprintf("the key you trust for %s and %d more", strings.Join(shown, ", "), more)
	}
	return "the key you trust for " + strings.Join(shown, " and ")
}

// elsewhere is the hosts files hold key for. A file that can't be read is
// skipped, as ssh does.
func elsewhere(key HostKey, files knownFiles) Elsewhere {
	fetched, _ := parseKnown(key.Lines[0])
	var out Elsewhere
	for _, file := range files.all() {
		b, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for line := range strings.Lines(string(b)) {
			known, ok := parseKnown(line)
			if !ok || known.marker != "" || known.key != fetched.key {
				continue
			}
			if known.hashed() {
				out.Hashed++
				continue
			}
			for _, name := range known.names() {
				if name = textutil.Clean(name, maxHostRunes); name != "" && !strings.HasPrefix(name, "!") && !slices.Contains(out.Names, name) {
					out.Names = append(out.Names, name)
				}
			}
		}
	}
	return out
}

// knownFiles are the files ssh looks a host's key up in: yours, the first
// the one it adds to, then the system's.
type knownFiles struct{ yours, system []string }

func (f knownFiles) all() []string { return slices.Concat(f.yours, f.system) }

// knownFiles are the host's, as resolved, what ssh -G says of it, names them.
func (c *Conn) knownFiles(resolved string) knownFiles {
	named := func(key string) []string {
		return slices.DeleteFunc(splitFiles(option(resolved, key), c.home()), func(f string) bool { return !filepath.IsAbs(f) })
	}
	return knownFiles{yours: named("userknownhostsfile"), system: named("globalknownhostsfile")}
}

// knownLine is a line of a known hosts file: its marker (@revoked,
// @cert-authority), "" for a key you trust; its hosts as it writes them, by
// name, by pattern or hashed; and the key, its type first.
type knownLine struct{ marker, hosts, keyType, key string }

// parseKnown reads line; ok is false for one that holds no key.
func parseKnown(line string) (known knownLine, ok bool) {
	fields := strings.Fields(line)
	if len(fields) > 0 && strings.HasPrefix(fields[0], "@") {
		known.marker, fields = fields[0], fields[1:]
	}
	if len(fields) < 3 || strings.HasPrefix(fields[0], "#") {
		return knownLine{}, false
	}
	known.hosts, known.keyType, known.key = fields[0], fields[1], fields[2]
	return known, true
}

func (k knownLine) names() []string { return strings.Split(k.hosts, ",") }

// hashed reports whether k's one host is hashed, and byPattern whether any
// is a pattern, which may stand for other hosts.
func (k knownLine) hashed() bool    { return strings.HasPrefix(k.hosts, "|") }
func (k knownLine) byPattern() bool { return !k.hashed() && strings.ContainsAny(k.hosts, "*?!") }

// hostKey is the type and fingerprint of k's key, as ssh-keygen -l says them:
// SHA256: and the unpadded base64 of the SHA-256 of the key as it is sent. A
// key that isn't of the type k says is refused.
func (k knownLine) hostKey() (typ, fp string, err error) {
	blob, err := base64.StdEncoding.DecodeString(k.key)
	if err != nil || len(blob) < 4 {
		return "", "", errors.New("a host key attn can't read")
	}
	n := binary.BigEndian.Uint32(blob)
	if int64(n) > int64(len(blob)-4) || string(blob[4:4+n]) != k.keyType {
		return "", "", fmt.Errorf("a host key that isn't the %s it says", textutil.Clean(k.keyType, maxHostRunes))
	}
	sum := sha256.Sum256(blob)
	return keyType(k.keyType), "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]), nil
}

// KeyChange is how the key a host has now, as ssh fetched it, stands with
// your known hosts files. Old is the keys they hold for the host that it no
// longer has. With none, nothing changed, and Trusted is the one they hold
// that is its key still: Now, or one of another type, Now being a key of the
// host's that they don't hold.
type KeyChange struct {
	Now     HostKey
	Old     []HostKey
	Trusted HostKey

	// What ReplaceKey makes good on it with: the files ssh looks in, the
	// names it knows the host by, and the lines that hold the old keys.
	files knownFiles
	names []string
	lines []heldLine
}

// Replaced is a host key that changed, replaced: the change, the file its new
// line is in, and the copy of it as it was, your home written ~. Both are ""
// where a key you trust was the host's by then, and nothing was written.
// Unpruned is why older copies than the newest few are there still.
type Replaced struct {
	KeyChange
	Shown, Kept string
	Unpruned    error
}

// heldLine is a line your known hosts files hold for the host: the file, the
// line's number there and its text, as it is but for the newline.
type heldLine struct {
	knownLine
	file, text string
	n          int
}

// ChangedKey fetches the host's key, logging in nowhere, and finds what your
// known hosts files hold for it instead. It fails, needing you, where
// ReplaceKey couldn't replace it: a key marked revoked, a host whose keys a
// certificate authority vouches for, an old key anywhere but in the first of
// your files, where ssh adds keys, or on a line that names hosts by a
// pattern, and a file you can't write; and where the key you trust is the
// host's still, but your ssh config has ssh ask for another. One ssh knows no
// key for is ErrUnknownKey.
func (c *Conn) ChangedKey(ctx context.Context) (KeyChange, error) {
	resolved, err := c.resolved(ctx)
	if err != nil {
		return KeyChange{}, err
	}
	// ssh writes the host's name as it looks it up, HostKeyAlias and Port
	// applied, where it needn't hash it.
	now, err := c.fetch(ctx, "HashKnownHosts=no")
	if err != nil {
		return KeyChange{}, err
	}
	change := KeyChange{Now: now, files: c.knownFiles(resolved)}
	for _, line := range now.Lines {
		known, _ := parseKnown(line)
		change.names = append(change.names, known.names()...)
	}
	held, err := c.held(ctx, change.files, change.names)
	if err != nil {
		return KeyChange{}, err
	}
	if change.lines, change.Trusted, err = c.gone(ctx, now, held); err != nil {
		return KeyChange{}, err
	}
	for _, l := range change.lines {
		if err := c.cantTakeOut(l, change.files); err != nil {
			return KeyChange{}, err
		}
		typ, fp, err := l.hostKey()
		if err != nil {
			return KeyChange{}, fmt.Errorf("%s holds %w", c.at(l), err)
		}
		if !slices.ContainsFunc(change.Old, func(k HostKey) bool { return k.Fingerprint == fp }) {
			change.Old = append(change.Old, HostKey{Type: typ, Fingerprint: fp})
		}
	}
	return change, nil
}

// foundLine is ssh-keygen -F's word on a line it found, the line itself
// after it: # Host vm.example found: line 3 REVOKED.
var foundLine = regexp.MustCompile(`^# Host .+ found: line ([0-9]+)`)

// held is every line of files for one of names, as ssh-keygen -F finds them,
// hashed ones and patterns included. A file that isn't there, or that you
// can't read, holds none, as for ssh.
func (c *Conn) held(ctx context.Context, files knownFiles, names []string) ([]heldLine, error) {
	var out []heldLine
	for _, file := range files.all() {
		if unix.Access(file, unix.R_OK) != nil {
			continue
		}
		for _, name := range names {
			found, code, words, err := c.run(ctx, []string{keygenPath, "-F", name, "-f", file}, nil, controlWait)
			switch {
			case err != nil:
				return nil, fmt.Errorf("ssh-keygen -F: %w", err)
			case code > 1: // 1 is none found
				return nil, fmt.Errorf("ssh-keygen -F in %s: exit status %d: %s", c.tilde(file), code, textutil.Clean(words, 200))
			}
			lines := strings.Split(string(found), "\n")
			for i, line := range lines[:len(lines)-1] {
				said := foundLine.FindStringSubmatch(line)
				if said == nil {
					continue
				}
				n, err := strconv.Atoi(said[1])
				known, ok := parseKnown(lines[i+1])
				if err != nil || !ok {
					return nil, fmt.Errorf("ssh-keygen -F says a line of %s attn can't read", c.tilde(file))
				}
				if !slices.ContainsFunc(out, func(l heldLine) bool { return l.file == file && l.n == n }) {
					out = append(out, heldLine{knownLine: known, file: file, text: lines[i+1], n: n})
				}
			}
		}
	}
	return out, nil
}

// trusts reports whether l is of a key you trust, rather than marked.
func (l heldLine) trusts() bool { return l.marker == "" }

// holds reports whether one of held is key, trusted.
func holds(held []heldLine, key HostKey) bool {
	return slices.ContainsFunc(held, func(l heldLine) bool { return l.trusts() && l.key == key.line().key })
}

// gone is the lines of held whose key the host no longer has, now being the
// one ssh fetched, or, with none, the key they hold that it has still. A key
// of another type may be one it has besides, so it is asked for one of that
// type; a type attn can't ask for is let be.
func (c *Conn) gone(ctx context.Context, now HostKey, held []heldLine) (old []heldLine, still HostKey, err error) {
	fetched := now.line()
	switch {
	case slices.ContainsFunc(held, func(l heldLine) bool { return l.marker == markAuthority }):
		return nil, HostKey{}, fmt.Errorf("%w: a certificate authority vouches for %s's host key (%s in your known hosts files), so attn replaces none: see to it by hand",
			wire.ErrNeedsYou, c.shown(), markAuthority)
	case slices.ContainsFunc(held, func(l heldLine) bool { return l.marker == markRevoked && l.key == fetched.key }):
		return nil, HostKey{}, c.revokedKey()
	case !slices.ContainsFunc(held, heldLine.trusts):
		return nil, HostKey{}, typed{fmt.Errorf("%w: ssh knows no key for %s yet", wire.ErrNeedsYou, c.shown()), []error{ErrUnknownKey}}
	case holds(held, now):
		return nil, now, nil
	}
	has := map[string]HostKey{fetched.keyType: now} // by type, the zero one for none
	var unasked heldLine
	for _, l := range held {
		if !l.trusts() {
			continue
		}
		key, asked := has[l.keyType]
		if !asked {
			algorithms := hostKeyAlgorithms(l.keyType)
			if algorithms == "" {
				unasked = l
				continue
			}
			// ssh says that it has none of that type at INFO alone.
			key, err = c.fetch(ctx, "HostKeyAlgorithms="+algorithms, "LogLevel=INFO")
			if err != nil && !errors.Is(err, errNoSuchKey) {
				return nil, HostKey{}, err
			}
			has[l.keyType] = key
		}
		if key.line().key == l.key {
			still = key
		} else {
			old = append(old, l)
		}
	}
	switch {
	case len(old) > 0:
		return old, HostKey{}, nil
	case still.Fingerprint == "":
		return nil, HostKey{}, fmt.Errorf("%w: %s has %s, which isn't a key you trust, and attn can't ask it for the one that is, %s at %s: take that line out by hand once you know why it changed",
			wire.ErrNeedsYou, c.shown(), now, keyType(unasked.keyType), c.at(unasked))
	}
	return nil, still, c.asksForAnother(ctx, still, now)
}

// asksForAnother fails, needing you, where ssh refuses the host though still,
// a key you trust, is its own: your ssh config names the types of key it asks
// for, so it is shown now, and doesn't look for the one it knows.
func (c *Conn) asksForAnother(ctx context.Context, still, now HostKey) error {
	_, code, words, err := c.run(ctx, c.keyArgv("BatchMode=yes", "StrictHostKeyChecking=yes"), nil, fetchWait)
	if err != nil {
		return err
	}
	if !errors.Is(c.inWords(code, words, nil), wire.ErrKeyChanged) {
		return nil
	}
	return fmt.Errorf("%w: ssh knows %s by %s, which is its key still, but HostKeyAlgorithms in your ssh config has ssh ask for its %s, which you don't trust: without HostKeyAlgorithms for it, ssh asks for the key it knows",
		wire.ErrNeedsYou, c.shown(), still, now)
}

// hostKeyAlgorithms is what HostKeyAlgorithms asks a host for its key of type
// keyType with, as a known hosts file names it; "" for one ssh asks for no
// more, or that attn doesn't know.
func hostKeyAlgorithms(keyType string) string {
	switch keyType {
	case "ssh-rsa":
		return "rsa-sha2-512,rsa-sha2-256"
	case "ssh-ed25519", "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521",
		"ssh-mldsa44-ed25519@openssh.com", "sk-ssh-ed25519@openssh.com", "sk-ecdsa-sha2-nistp256@openssh.com":
		return keyType
	}
	return ""
}

// cantTakeOut says why attn takes l, a line with an old key of the host's,
// out of no file, for you to do by hand; nil where it can.
func (c *Conn) cantTakeOut(l heldLine, files knownFiles) error {
	why := ""
	switch {
	case len(files.yours) == 0 || l.file != files.yours[0]:
		why = "a file attn doesn't write"
	case l.byPattern():
		why = "a line that names hosts by a pattern (" + textutil.Clean(l.hosts, maxHostRunes) + "), so it may stand for others too"
	case !writable(l.file):
		why = "a file you can't write"
	default:
		return nil
	}
	return fmt.Errorf("%w: %s's host key changed, and the old one is at %s, %s: take it out by hand once you know why it changed", wire.ErrNeedsYou, c.shown(), c.at(l), why)
}

// at is where l is: its file, your home written ~, and its line.
func (c *Conn) at(l heldLine) string { return fmt.Sprintf("%s:%d", c.tilde(l.file), l.n) }

// writable reports whether file can be replaced, a copy of it beside it: you
// can write it, its folder and, where it is a symlink, its target's.
func writable(file string) bool {
	target, err := filepath.EvalSymlinks(file)
	return err == nil && !slices.ContainsFunc([]string{file, filepath.Dir(file), filepath.Dir(target)}, func(path string) bool {
		return unix.Access(path, unix.W_OK) != nil
	})
}

// ReplaceKey makes good on change, as ChangedKey found it and you were shown:
// it fetches the host's key again and, where it is still change.Now, takes the
// keys the host no longer has out of the first of your known hosts files and
// adds the new one's lines as ssh writes them. Every other line stays byte for
// byte, a copy of the file as it was is kept beside it (0600, the newest
// three), and the file is replaced whole, only while it is as it was read.
// Another key is an *OtherKeyError, with the change as it is now, and nothing
// is written; nor is it where the key is one you trust by now.
func (c *Conn) ReplaceKey(ctx context.Context, change KeyChange) (Replaced, error) {
	if len(change.lines) == 0 {
		return Replaced{KeyChange: change}, nil
	}
	want := change.Now.Fingerprint
	now, err := c.fetch(ctx)
	if err != nil {
		return Replaced{}, err
	}
	trusted := Replaced{Now: now, Trusted: now}
	held, err := c.held(ctx, change.files, change.names)
	switch {
	case err != nil:
		return Replaced{}, err
	case holds(held, now):
		return trusted, nil
	}
	change.Now = now
	out := Replaced{KeyChange: change}
	if now.Fingerprint != want {
		return out, &OtherKeyError{Key: now, Want: want}
	}
	file := change.lines[0].file // the first of yours, as every one is (cantTakeOut)
	kept, err := replaceLines(file, change.lines, change.names, now.Lines)
	switch {
	case err != nil:
		return out, err
	case kept == "":
		return trusted, nil
	}
	out.Shown, out.Kept, out.Unpruned = c.tilde(file), c.tilde(kept), dropCopies(file, kept)
	return out, nil
}

// tilde is path with your home written ~.
func (c *Conn) tilde(path string) string { return textutil.Tilde(path, c.home()) }

// replaceLines takes names off the lines old of file, a known hosts file, and
// adds lines at its end, keeping a copy of it as it was, whose path it
// returns, "" where the file came to need no change.
func replaceLines(file string, old []heldLine, names, lines []string) (kept string, err error) {
	dropCopy := func() error {
		if kept == "" {
			return nil
		}
		path := kept
		kept = ""
		return os.Remove(path)
	}
	wrote, err := safefile.Edit(file, 0o600, func(f safefile.File) ([]byte, error) {
		return editKnown(string(f.Data), old, names, lines), nil
	}, func(f safefile.File) error {
		// Something wrote the file since the copy the last try made.
		if err := dropCopy(); err != nil {
			return err
		}
		path, err := keepCopy(file, f.Data)
		if err != nil {
			return err
		}
		kept = path
		return nil
	})
	if err != nil {
		err = fmt.Errorf("replace the key in %s: %w", file, err)
	}
	if !wrote {
		err = errors.Join(err, dropCopy())
	}
	return kept, err
}

// editKnown is data, a known hosts file, with names taken off each line whose
// text is one of old, a line that names no other host gone whole, and lines
// at its end, each ending in a newline, but for those it holds already. Every
// other line is as it was.
func editKnown(data string, old []heldLine, names, lines []string) []byte {
	var out strings.Builder
	add, found := slices.Clone(lines), false
	for line := range strings.Lines(data) {
		text := strings.TrimSuffix(line, "\n")
		add = slices.DeleteFunc(add, func(l string) bool { return l == text })
		if i := slices.IndexFunc(old, func(l heldLine) bool { return l.text == text }); i >= 0 {
			found = true
			others := old[i].others(names)
			if others == "" {
				continue
			}
			line = strings.Replace(line, old[i].hosts, others, 1)
		}
		out.WriteString(line)
	}
	if !found && len(add) == 0 {
		return []byte(data)
	}
	if s := out.String(); s != "" && !strings.HasSuffix(s, "\n") {
		out.WriteString("\n")
	}
	for _, line := range add {
		out.WriteString(line + "\n")
	}
	return []byte(out.String())
}

// others is k's hosts less names, as a line writes them, "" for none left.
func (k knownLine) others(names []string) string {
	if k.hashed() {
		return ""
	}
	return strings.Join(slices.DeleteFunc(k.names(), func(host string) bool {
		return host == "" || slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(name, host) })
	}), ",")
}

// keepCopy writes data, file as it is, beside it, 0600, and returns where.
func keepCopy(file string, data []byte) (string, error) {
	var f *os.File
	path, err := "", fs.ErrExist
	// Another attn may keep one in the same millisecond.
	for at := time.Now().UTC(); errors.Is(err, fs.ErrExist); at = at.Add(time.Millisecond) {
		path = file + copyMark + at.Format(copyTime)
		f, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	}
	if err != nil {
		return "", fmt.Errorf("keep a copy of %s as it was: %w", file, err)
	}
	_, werr := f.Write(data)
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		return "", errors.Join(fmt.Errorf("keep a copy of %s as it was: %w", file, err), os.Remove(path))
	}
	return path, nil
}

// dropCopies removes the copies of file as it was but for kept, the one just
// made whatever the clock says, and the newest of the others.
func dropCopies(file, kept string) error {
	entries, err := os.ReadDir(filepath.Dir(file))
	if err != nil {
		return fmt.Errorf("look for the copies of %s: %w", file, err)
	}
	var others []string
	for _, e := range entries {
		made, ok := strings.CutPrefix(e.Name(), filepath.Base(file)+copyMark)
		if _, err := time.Parse(copyTime, made); ok && err == nil && e.Name() != filepath.Base(kept) {
			others = append(others, e.Name())
		}
	}
	slices.SortFunc(others, func(a, b string) int { return cmp.Compare(b, a) }) // newest first
	for _, name := range others[min(len(others), keptCopies-1):] {
		// One gone already was another attn's to remove too.
		if err := os.Remove(filepath.Join(filepath.Dir(file), name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove an old copy of %s: %w", file, err)
		}
	}
	return nil
}
