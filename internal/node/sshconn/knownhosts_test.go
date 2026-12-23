package sshconn

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/node/wire"
)

// aHost is a host as a fake ssh tells of it: -G answers with its known hosts
// files, and a fetch writes the line of the key asked for by
// HostKeyAlgorithms, else its first, as ssh does: its name plain, or hashed
// where it hashes them and HashKnownHosts=no isn't given.
type aHost struct {
	dir, name             string
	known, known2, system string
	hashes                bool
	// also is a line another program adds to known as ssh fetches the key
	// hashed.
	also string
	// asksFor has ssh refuse the host as one whose key changed, whatever it
	// knows, as HostKeyAlgorithms in your config can.
	asksFor bool
}

func newHost(t *testing.T, name string) *aHost {
	t.Helper()
	dir := t.TempDir()
	return &aHost{dir: dir, name: name, known: filepath.Join(dir, "known_hosts"), known2: filepath.Join(dir, "known_hosts2"), system: filepath.Join(dir, "ssh_known_hosts")}
}

// has gives the host keys, each a known hosts line's type and key, its first
// the one ssh prefers.
func (h *aHost) has(t *testing.T, keys ...string) {
	t.Helper()
	for i, key := range keys {
		typ, _, _ := strings.Cut(key, " ")
		file := filepath.Join(h.dir, typ)
		put(t, file, h.name+" "+key+"\n")
		put(t, file+".hashed", h.name+" "+key+"\n")
		sshKeygen(t, h.dir, "-H", "-f", file+".hashed")
		if i == 0 {
			put(t, filepath.Join(h.dir, "first"), typ)
		}
	}
}

func (h *aHost) conn(t *testing.T) *Conn {
	t.Helper()
	hash := map[bool]string{true: "yes", false: "no"}[h.hashes]
	script := `#!/bin/sh
if [ "$1" = -G ]; then
	printf 'user dev\nhashknownhosts ` + hash + `\nglobalknownhostsfile ` + h.system + `\nuserknownhostsfile ` + h.known + " " + h.known2 + `\n'
	exit 0
fi
echo fetched >> '` + h.dir + `/fetches'
kh= type=$(cat '` + h.dir + `/first') hashed=` + hash + `
for a in "$@"; do case $a in
	UserKnownHostsFile=*) kh=${a#UserKnownHostsFile=} ;;
	HashKnownHosts=no) hashed=no ;;
	HostKeyAlgorithms=rsa-sha2-512,rsa-sha2-256) type=ssh-rsa ;;
	HostKeyAlgorithms=*) type=${a#HostKeyAlgorithms=} ;;
esac; done
from='` + h.dir + `'/$type
if [ $hashed = yes ]; then from=$from.hashed; printf '%s' '` + h.also + `' >> '` + h.known + `'; fi
if [ ! -f "$from" ]; then
	echo "Unable to negotiate with 192.0.2.7 port 22: no matching host key type found. Their offer: ssh-ed25519" >&2
	exit 255
fi
if [ -n "$kh" ]; then cat "$from" >> "$kh"; fi
echo 'dev@vm.example: Permission denied (publickey).' >&2
exit 255
`
	if h.asksFor {
		script = strings.Replace(script, "from=", `if [ -z "$kh" ]; then
	printf 'Offending RSA key in `+h.known+`:1\nHost key for vm.example has changed and you have requested strict checking.\nHost key verification failed.\n' >&2
	exit 255
fi
from=`, 1)
	}
	path := filepath.Join(h.dir, "ssh")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return New(Options{Destination: "dev@vm.example", ControlDir: filepath.Join(h.dir, "s"), SSH: path, Env: []string{"HOME=" + h.dir, "PATH=/usr/bin:/bin"}})
}

// fetches is how many times ssh reached the host.
func (h *aHost) fetches(t *testing.T) int {
	t.Helper()
	return strings.Count(read(t, filepath.Join(h.dir, "fetches")), "\n")
}

func put(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// copies is the copies of the file at path, as it was, beside it.
func copies(t *testing.T, path string) []string {
	t.Helper()
	found, err := filepath.Glob(path + ".attn-*")
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// A host key that changed, replaced: the host's lines for the keys it no
// longer has are gone, one that names others too keeps those, the new key's
// line is last, and every other line is as it was, byte for byte.
func TestReplaceKey(t *testing.T) {
	dir := t.TempDir()
	now, nowFP := keygen(t, dir, "ed25519")
	ecdsa, ecdsaFP := keygen(t, dir, "ecdsa")
	rsa, _ := keygen(t, dir, "rsa")
	wasDir, wasRSADir := t.TempDir(), t.TempDir()
	was, wasFP := keygen(t, wasDir, "ed25519")
	wasRSA, wasRSAFP := keygen(t, wasRSADir, "rsa")
	const vm, port = "vm.example", "[vm.example]:2222"
	for _, tc := range []struct {
		name, host    string // host is vm where empty
		before, after string
		old           []string
		trusted       string // the key said to be yours, where nothing changed
	}{
		{name: "a comment, a blank line, another host's",
			before: "# mine\n\nold.example " + was + "\nvm.example " + was + "\nbox " + rsa + "\n",
			after:  "# mine\n\nold.example " + was + "\nbox " + rsa + "\nvm.example " + now + "\n", old: []string{wasFP}},
		{name: "no newline at its end",
			before: "vm.example " + was + "\nbox " + rsa,
			after:  "box " + rsa + "\nvm.example " + now + "\n", old: []string{wasFP}},
		{name: "its line alone", before: "vm.example " + was, after: "vm.example " + now + "\n", old: []string{wasFP}},
		{name: "a comment of the line's, spaces, capitals, another's CRLF",
			before: "box  " + rsa + "\r\n  VM.example\t" + was + " me@mac, 2020\n",
			after:  "box  " + rsa + "\r\nvm.example " + now + "\n", old: []string{wasFP}},
		{name: "several names on a line",
			before: "gw.example,vm.example,192.0.2.7 " + was + " rack 2\n",
			after:  "gw.example,192.0.2.7 " + was + " rack 2\nvm.example " + now + "\n", old: []string{wasFP}},
		{name: "another port", host: port,
			before: "vm.example " + was + "\n[vm.example]:2222 " + was + "\n",
			after:  "vm.example " + was + "\n[vm.example]:2222 " + now + "\n", old: []string{wasFP}},
		{name: "a HostKeyAlias", host: "rack-7",
			before: "vm.example " + was + "\nrack-7 " + was + "\n",
			after:  "vm.example " + was + "\nrack-7 " + now + "\n", old: []string{wasFP}},
		{name: "a type it has still, one it has another key of, one it has none of",
			before: "vm.example " + ecdsa + "\nvm.example " + was + "\nvm.example " + wasRSA + "\n",
			after:  "vm.example " + ecdsa + "\nvm.example " + now + "\n", old: []string{wasFP, wasRSAFP}},
		{name: "a type ssh asks for no more, let be",
			before: "vm.example ssh-dss AAAAB3NzaC1kc3M=\nvm.example " + was + "\n",
			after:  "vm.example ssh-dss AAAAB3NzaC1kc3M=\nvm.example " + now + "\n", old: []string{wasFP}},
		{name: "a line twice, a key marked revoked",
			before: "vm.example " + was + "\n@revoked * " + wasRSA + "\nvm.example " + was + "\n",
			after:  "@revoked * " + wasRSA + "\nvm.example " + now + "\n", old: []string{wasFP}},
		{name: "one it has besides the old",
			before: "vm.example " + was + "\nvm.example " + now + "\n",
			after:  "vm.example " + was + "\nvm.example " + now + "\n", trusted: nowFP},
		{name: "another type, which it has",
			before: "vm.example " + ecdsa + "\n", after: "vm.example " + ecdsa + "\n", trusted: ecdsaFP},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t, vm)
			if tc.host != "" {
				h.name = tc.host
			}
			h.has(t, now, ecdsa)
			put(t, h.known, tc.before)
			c := h.conn(t)
			change, err := c.ChangedKey(t.Context())
			old := make([]string, 0, len(change.Old))
			for _, k := range change.Old {
				old = append(old, k.Fingerprint)
			}
			if err != nil || change.Now.Fingerprint != nowFP || change.Trusted.Fingerprint != tc.trusted || !slices.Equal(old, tc.old) || read(t, h.known) != tc.before {
				t.Fatalf("the change: %+v, %v; the old keys %q, want %q", change, err, old, tc.old)
			}
			done, err := c.ReplaceKey(t.Context(), change)
			if got := read(t, h.known); err != nil || got != tc.after {
				t.Errorf("replaced: %v\n got %q\nwant %q", err, got, tc.after)
			}
			kept := copies(t, h.known)
			if tc.old == nil {
				if len(kept) != 0 || done.Shown != "" || done.Kept != "" {
					t.Errorf("nothing changed: %+v, copies %q", done, kept)
				}
				return
			}
			if len(kept) != 1 || read(t, kept[0]) != tc.before || done.Shown != "~/known_hosts" || done.Kept != "~/"+filepath.Base(kept[0]) {
				t.Errorf("the copy: %q, said %q, %q", kept, done.Shown, done.Kept)
			} else if info, err := os.Stat(kept[0]); err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("the copy's mode: %v, %v", info.Mode(), err)
			}
			// The same change made good on twice, as from two terminals.
			if again, err := c.ReplaceKey(t.Context(), change); err != nil || len(again.Old) != 0 || again.Trusted.Fingerprint != nowFP || again.Kept != "" || read(t, h.known) != tc.after {
				t.Errorf("replaced again: %+v, %v", again, err)
			}
		})
	}
}

// Hashed lines are found and taken out by what they stand for, another
// host's with the same key kept, the new line hashed as ssh writes it where
// your config has it hash them, and what another program wrote meanwhile
// stays.
func TestReplaceKeyHashed(t *testing.T) {
	now, _ := keygen(t, t.TempDir(), "ed25519")
	was, wasFP := keygen(t, t.TempDir(), "ed25519")
	h := newHost(t, "vm.example")
	h.hashes, h.also = true, "new.example "+was+"\n"
	h.has(t, now)
	put(t, h.known, "old.example "+was+"\nvm.example "+was+"\n")
	sshKeygen(t, h.dir, "-H", "-f", h.known)
	lines := strings.SplitAfter(read(t, h.known), "\n")
	change, err := h.conn(t).ChangedKey(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	done, err := h.conn(t).ReplaceKey(t.Context(), change)
	if err != nil || len(done.Old) != 1 || done.Old[0].Fingerprint != wasFP {
		t.Fatalf("replaced: %+v, %v", done, err)
	}
	want := lines[0] + h.also + read(t, filepath.Join(h.dir, "ssh-ed25519.hashed"))
	if got := read(t, h.known); got != want || !strings.HasPrefix(done.Now.Lines[0], "|1|") {
		t.Errorf("the file:\n got %q\nwant %q", got, want)
	}
	h.also = ""
	if again, err := h.conn(t).ReplaceKey(t.Context(), change); err != nil || again.Kept != "" || read(t, h.known) != want {
		t.Errorf("replaced again: %+v, %v", again, err)
	}
}

// A host known only by a key of a type attn can't ask for isn't said to have
// a key you trust, nor to be new to ssh.
func TestAKeyAttnCantAskFor(t *testing.T) {
	now, nowFP := keygen(t, t.TempDir(), "ed25519")
	h := newHost(t, "vm.example")
	c := h.conn(t)
	held := heldLine{hosts: "vm.example", keyType: "ssh-next", key: "AAAA", file: h.known, n: 3}
	_, still, err := c.gone(t.Context(), HostKey{Lines: []string{"vm.example " + now}, Type: "ED25519", Fingerprint: nowFP}, []heldLine{held})
	want := "dev@vm.example has ED25519 " + nowFP + ", which isn't a key you trust, and attn can't ask it for the one that is, SSH-NEXT at ~/known_hosts:3: take that line out by hand"
	if !errors.Is(err, wire.ErrNeedsYou) || errors.Is(err, ErrUnknownKey) || !strings.Contains(err.Error(), want) || still.Fingerprint != "" {
		t.Errorf("%+v, %v\nwant %s", still, err, want)
	}
}

// The host is reached once a look, once more for each other type held, and
// once as the key is replaced.
func TestReplaceKeyFetches(t *testing.T) {
	now, _ := keygen(t, t.TempDir(), "ed25519")
	var held strings.Builder
	for _, typ := range []string{"ed25519", "ecdsa", "rsa"} {
		was, _ := keygen(t, t.TempDir(), typ)
		held.WriteString("vm.example " + was + "\n")
	}
	h := newHost(t, "vm.example")
	h.hashes = true
	h.has(t, now)
	put(t, h.known, held.String())
	c := h.conn(t)
	change, err := c.ChangedKey(t.Context())
	if err != nil || len(change.Old) != 3 || h.fetches(t) != 3 {
		t.Fatalf("a look: %d fetches, %+v, %v", h.fetches(t), change, err)
	}
	if _, err := c.ReplaceKey(t.Context(), change); err != nil || h.fetches(t) != 4 {
		t.Errorf("replaced: %d fetches, %v", h.fetches(t), err)
	}
}

// Where the key you trust is the host's still and ssh refuses it all the
// same, as your config has it ask for another type, nothing is said to be
// fine: the words name both keys, and what has ssh ask for the one it knows.
func TestAKeyOfAnotherTypeAskedFor(t *testing.T) {
	now, nowFP := keygen(t, t.TempDir(), "ed25519")
	rsa, rsaFP := keygen(t, t.TempDir(), "rsa")
	h := newHost(t, "vm.example")
	h.asksFor = true
	h.has(t, now, rsa)
	put(t, h.known, "vm.example "+rsa+"\n")
	_, err := h.conn(t).ChangedKey(t.Context())
	want := "needs you: ssh knows dev@vm.example by RSA " + rsaFP + ", which is its key still, but HostKeyAlgorithms in your ssh config has ssh ask for its ED25519 " + nowFP +
		", which you don't trust: without HostKeyAlgorithms for it, ssh asks for the key it knows"
	if !errors.Is(err, wire.ErrNeedsYou) || err.Error() != want {
		t.Errorf("%v\nwant %s", err, want)
	}
}

// A symlinked file is written through to its target, the copy beside the
// link; the newest three copies are kept, and nothing else of that name is
// touched.
func TestReplaceKeyThroughASymlink(t *testing.T) {
	now, _ := keygen(t, t.TempDir(), "ed25519")
	was, _ := keygen(t, t.TempDir(), "ed25519")
	h := newHost(t, "vm.example")
	h.has(t, now)
	target := filepath.Join(t.TempDir(), "hosts")
	put(t, target, "vm.example "+was+"\n")
	if err := os.Symlink(target, h.known); err != nil {
		t.Fatal(err)
	}
	mine := []string{h.known + ".attn-20250101-000000.000", h.known + ".attn-20260101-000000.000", h.known + ".attn-20260102-000000.000", h.known + ".attn-notes"}
	for _, path := range mine {
		put(t, path, "older\n")
	}
	c := h.conn(t)
	change, err := c.ChangedKey(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if done, err := c.ReplaceKey(t.Context(), change); err != nil || done.Unpruned != nil {
		t.Fatal(err, done.Unpruned)
	}
	if to, err := os.Readlink(h.known); err != nil || to != target || read(t, target) != "vm.example "+now+"\n" {
		t.Errorf("the link: %q, %v; its target %q", to, err, read(t, target))
	}
	left := copies(t, h.known)
	if len(left) != 4 || slices.Contains(left, mine[0]) || !slices.Contains(left, mine[1]) || !slices.Contains(left, mine[2]) || !slices.Contains(left, mine[3]) {
		t.Errorf("the copies left: %q", left)
	}
}

// The copy just made is kept though others are named later, as after the
// clock went back; and an edit that fails leaves the copies there were.
func TestTheCopiesKept(t *testing.T) {
	was, _ := keygen(t, t.TempDir(), "ed25519")
	old := "vm.example " + was + "\n"
	line, _ := parseKnown(old)
	replace := func(file string) (string, error) {
		return replaceLines(file, []heldLine{{knownLine: line, file: file, text: strings.TrimSpace(old), n: 1}}, []string{"vm.example"}, []string{"vm.example new"})
	}
	setUp := func(t *testing.T) (file string, later []string) {
		file = filepath.Join(t.TempDir(), "known_hosts")
		put(t, file, old)
		for _, at := range []string{"29990101-000000.000", "29990102-000000.000", "29990103-000000.000"} {
			later = append(later, file+copyMark+at)
			put(t, file+copyMark+at, "later\n")
		}
		return file, later
	}

	file, later := setUp(t)
	kept, err := replace(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := dropCopies(file, kept); err != nil {
		t.Fatal(err)
	}
	if got := copies(t, file); !slices.Equal(got, []string{kept, later[1], later[2]}) || read(t, kept) != old {
		t.Errorf("the copies: %q, want %s and the newest two others", got, kept)
	}

	file, later = setUp(t)
	target := filepath.Join(t.TempDir(), "sealed", "hosts")
	if err := os.Mkdir(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Rename(file, target), os.Symlink(target, file), os.Chmod(filepath.Dir(target), 0o500)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(target), 0o700) })
	if kept, err := replace(file); err == nil || kept != "" {
		t.Fatalf("a folder that can't be written: kept %q, %v", kept, err)
	}
	if got := copies(t, file); !slices.Equal(got, later) || read(t, target) != old {
		t.Errorf("an edit that failed left the copies %q, want %q", got, later)
	}
}

// Two copies kept in one millisecond are two files.
func TestCopiesKeptAtOnce(t *testing.T) {
	file := filepath.Join(t.TempDir(), "known_hosts")
	for range 5 {
		if _, err := keepCopy(file, []byte("as it was\n")); err != nil {
			t.Fatal(err)
		}
	}
	if got := copies(t, file); len(got) != 5 {
		t.Errorf("the copies: %q", got)
	}
}

// The key fetched as it is replaced is the one you were shown, else nothing
// is written, and the change as it is now is said.
func TestReplaceKeyAnother(t *testing.T) {
	now, nowFP := keygen(t, t.TempDir(), "ed25519")
	was, wasFP := keygen(t, t.TempDir(), "ed25519")
	shown := "SHA256:" + strings.Repeat("A", 43)
	h := newHost(t, "vm.example")
	h.has(t, now)
	put(t, h.known, "vm.example "+was+"\n")
	change, err := h.conn(t).ChangedKey(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	change.Now.Fingerprint = shown
	done, err := h.conn(t).ReplaceKey(t.Context(), change)
	var other *OtherKeyError
	if !errors.As(err, &other) || other.Want != shown || other.Key.Fingerprint != nowFP || len(done.Old) != 1 || done.Old[0].Fingerprint != wasFP {
		t.Errorf("another key than shown: %+v, %v", done, err)
	}
	if got := read(t, h.known); got != "vm.example "+was+"\n" || len(copies(t, h.known)) != 0 {
		t.Errorf("the file: %q, copies %q", got, copies(t, h.known))
	}
}

// What attn replaces no key for is refused, naming the line where there is
// one, and nothing is written; a host ssh knows no key for isn't one that
// changed.
func TestNoKeyReplaced(t *testing.T) {
	now, _ := keygen(t, t.TempDir(), "ed25519")
	was, _ := keygen(t, t.TempDir(), "ed25519")
	old := "vm.example " + was + "\n"
	for name, tc := range map[string]struct {
		known, known2, system string
		readOnly              bool
		want                  string
		unknown               bool
	}{
		"revoked":                  {known: old + "@revoked * " + now + "\n", want: "host key is marked revoked (@revoked in a known hosts file, or RevokedHostKeys)"},
		"an authority's":           {known: old, system: "@cert-authority *.example " + was + "\n", want: "a certificate authority vouches for dev@vm.example's host key"},
		"in your second":           {known: "# none\n", known2: "box " + was + "\n" + old, want: "the old one is at ~/known_hosts2:2, a file attn doesn't write: take it out by hand"},
		"in the system's":          {known: old, system: old, want: "the old one is at ~/ssh_known_hosts:1, a file attn doesn't write"},
		"by a pattern":             {known: "*.example " + was + "\n", want: "the old one is at ~/known_hosts:1, a line that names hosts by a pattern (*.example), so it may stand for others too"},
		"yours to read only":       {known: old, readOnly: true, want: "the old one is at ~/known_hosts:1, a file you can't write"},
		"by one ssh reads no more": {known: "vm.example ssh-dss AAAAB3NzaC1kc3M=\n", want: "ssh knows no key for dev@vm.example yet", unknown: true},
		"known by no key":          {known: "box " + was + "\n", want: "ssh knows no key for dev@vm.example yet", unknown: true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHost(t, "vm.example")
			h.has(t, now)
			put(t, h.known, tc.known)
			put(t, h.known2, tc.known2)
			put(t, h.system, tc.system)
			if tc.readOnly {
				if err := os.Chmod(h.known, 0o400); err != nil {
					t.Fatal(err)
				}
			}
			c := h.conn(t)
			_, err := c.ChangedKey(t.Context())
			if !errors.Is(err, wire.ErrNeedsYou) || !strings.Contains(err.Error(), tc.want) || errors.Is(err, ErrUnknownKey) != tc.unknown {
				t.Errorf("the change: %v\nwant %s", err, tc.want)
			}
			if read(t, h.known) != tc.known || read(t, h.known2) != tc.known2 || read(t, h.system) != tc.system || len(copies(t, h.known)) != 0 {
				t.Error("a file was written")
			}
		})
	}
}

// A key new to ssh for one host is said to be another's where your known
// hosts files, or the system's, hold it for one: its names, the first two and
// how many more, or that they are hashed. A marked line is no trust.
func TestTheKeyOfOthers(t *testing.T) {
	now, _ := keygen(t, t.TempDir(), "ed25519")
	was, _ := keygen(t, t.TempDir(), "ed25519")
	hashed := func(names ...string) string {
		dir := t.TempDir()
		file := filepath.Join(dir, "known")
		var lines strings.Builder
		for _, name := range names {
			lines.WriteString(name + " " + now + "\n")
		}
		put(t, file, lines.String())
		sshKeygen(t, dir, "-H", "-f", file)
		return read(t, file)
	}
	for name, tc := range map[string]struct{ known, system, want string }{
		"nobody's":             {known: "old.example " + was + "\n", want: ""},
		"no files":             {},
		"one":                  {known: "old.example " + now + "\n", want: "the key you trust for old.example"},
		"two":                  {known: "old.example,192.0.2.7 " + now + "\n", want: "the key you trust for old.example and 192.0.2.7"},
		"more, one twice":      {known: "a," + "b " + now + "\nc " + now + "\na " + now + "\n", system: "d " + now + "\n", want: "the key you trust for a, b and 2 more"},
		"one, others hashed":   {known: "a " + now + "\n" + hashed("b", "c"), want: "the key you trust for a and 2 more"},
		"hashed":               {known: hashed("b"), want: "the key of a host you trust already (its name is hashed)"},
		"several hashed":       {known: hashed("b", "c"), want: "the key of hosts you trust already (their names are hashed)"},
		"revoked, authority's": {known: "@revoked a " + now + "\n@cert-authority b " + now + "\n#c " + now + "\n", want: ""},
		"a pattern":            {known: "*.lan,!x.lan " + now + "\n", want: "the key you trust for *.lan"},
		"what isn't text":      {known: "a\x1b[2Jb " + now + "\n", want: "the key you trust for a[2Jb"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHost(t, "vm.example")
			h.has(t, now)
			if tc.known != "" {
				put(t, h.known, tc.known)
			}
			if tc.system != "" {
				put(t, h.system, tc.system)
			}
			key, err := h.conn(t).FetchKey(t.Context())
			if err != nil || key.Also.Words() != tc.want {
				t.Errorf("%q, %v; want %q", key.Also.Words(), err, tc.want)
			}
		})
	}
}
