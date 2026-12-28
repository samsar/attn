package hostinstall

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/node/sshconn"
	"github.com/samsar/attn/internal/node/wire"
)

// box is a throwaway host: a HOME of its own, reached by an ssh that runs
// the remote command under /bin/sh there (dash, in make test-linux), with
// fakes first on its PATH.
type box struct {
	home, fakes string
	conn        *sshconn.Conn
}

func newBox(t *testing.T) *box {
	t.Helper()
	b := &box{home: t.TempDir(), fakes: t.TempDir()}
	ssh := filepath.Join(b.fakes, "ssh-to-box")
	write(t, ssh, "#!/bin/sh\nwhile [ \"$1\" != -- ]; do shift; done\nshift 2\ncd \"$HOME\" && exec /bin/sh -c \"$1\"\n", 0o700)
	control, err := os.MkdirTemp("", "ssh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(control) })
	b.conn = sshconn.New(sshconn.Options{Destination: "dev@box", ControlDir: control, SSH: ssh,
		Env: []string{"HOME=" + b.home, "PATH=" + b.fakes + ":/usr/bin:/bin:/usr/sbin:/sbin", "XDG_RUNTIME_DIR=" + b.home + "/run"}})
	return b
}

func write(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

// fake puts a command on the box's PATH that records its argv in calls
// and runs body.
func (b *box) fake(t *testing.T, name, body string) (calls string) {
	t.Helper()
	calls = filepath.Join(b.fakes, name+".calls")
	write(t, filepath.Join(b.fakes, name), "#!/bin/sh\necho \"$*\" >> "+calls+"\n"+body+"\n", 0o700)
	return calls
}

func (b *box) attn() string { return filepath.Join(b.home, ".attn") }

// host is the box as attn puts itself on it, with builds in dir.
func (b *box) host(t *testing.T, builds Builds) *Host {
	t.Helper()
	return &Host{Name: "box", Conn: b.conn, Builds: builds, Attn: "c-0123456789ab", Version: "dev", Commit: "none", Log: slog.New(slog.DiscardHandler)}
}

// fakeBuilds writes a Linux build for each architecture into a folder of
// its own, each a shell script that answers attn node install with
// installed, and returns them as found.
func fakeBuilds(t *testing.T, installed string) Builds {
	t.Helper()
	dir := t.TempDir()
	for _, arch := range Arches {
		write(t, filepath.Join(dir, "attn-linux-"+arch), "#!/bin/sh\n# "+arch+"\necho \"$*\" >> \"$ATTN_HOME/install.calls\"\necho '"+installed+"'\n", 0o700)
	}
	write(t, filepath.Join(dir, "attn"), "", 0o700)
	bs, err := FindBuilds(filepath.Join(dir, "attn"))
	if err != nil || len(bs.By) != 2 {
		t.Fatalf("FindBuilds = %+v, %v", bs, err)
	}
	return bs
}

const installedJSON = `{"changed":["made it current"],"kept":{"by":"detached"},"linger":"off"}`

// The probe reads an empty home, an attn home with a node, a foreign
// ~/.attn, a symlinked one, and a daemon's, under sh.
func TestScriptsUnderSh(t *testing.T) {
	builds := fakeBuilds(t, installedJSON)
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, b *box)
		check func(t *testing.T, p Probe)
	}{
		{"an empty home", func(*testing.T, *box) {}, func(t *testing.T, p Probe) {
			if p.Attn != HomeAbsent || p.Record != nil || p.Node != "" || p.Home == "" || p.FreeKiB <= 0 || p.Sum == "" || p.UID == "" {
				t.Errorf("%+v", p)
			}
		}},
		{"an attn home", func(t *testing.T, b *box) {
			h := home.Home{Path: b.attn()}
			if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
				t.Fatal(err)
			}
			name := builds.By["amd64"].Name()
			write(t, filepath.Join(h.BuildsDir(), name, "attn"), mustRead(t, builds.By["amd64"].Path), 0o700)
			write(t, filepath.Join(h.BuildsDir(), builds.By["arm64"].Name(), "attn"), "not the build", 0o700)
			if err := os.MkdirAll(filepath.Dir(h.Bin()), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("../builds/"+name+"/attn", h.Bin()); err != nil {
				t.Fatal(err)
			}
			write(t, h.NodeIDFile(), "n-0123456789ab\n", 0o600)
			write(t, filepath.Join(h.NodeLogDir(), "log.json"), `{"format":1,"node":"n-0123456789ab","epoch":"e1","follows":"c-ba9876543210","began":"2026-11-17T10:00:00Z"}`+"\n", 0o600)
			write(t, h.NodeInstallFile(), `{"build":"`+builds.By["amd64"].Hash+`","at":"2026-11-17T10:00:00Z","by":"c-0123456789ab","linger":"theirs"}`+"\n", 0o600)
		}, func(t *testing.T, p Probe) {
			name := builds.By["amd64"].Name()
			if p.Attn != HomeAttn || p.Node != "n-0123456789ab" || p.Follows != "c-ba9876543210" || p.Current != "../builds/"+name+"/attn" ||
				p.Record == nil || p.Record.Linger != LingerTheirs || !slices.Equal(p.Has, []string{name}) || p.Daemon || p.SizeKiB <= 0 {
				t.Errorf("%+v, record %+v", p, p.Record)
			}
		}},
		{"a foreign ~/.attn", func(t *testing.T, b *box) { write(t, filepath.Join(b.attn(), "notes"), "theirs", 0o600) },
			func(t *testing.T, p Probe) {
				if p.Attn != HomeForeign {
					t.Errorf("%+v", p)
				}
			}},
		{"a symlinked ~/.attn", func(t *testing.T, b *box) {
			if err := os.Symlink(t.TempDir(), b.attn()); err != nil {
				t.Fatal(err)
			}
		}, func(t *testing.T, p Probe) {
			if p.Attn != HomeSymlink {
				t.Errorf("%+v", p)
			}
		}},
		{"a daemon's home", func(t *testing.T, b *box) {
			if err := (home.Home{Path: b.attn()}).Ensure(slog.New(slog.DiscardHandler)); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(b.attn(), "attn.db"), "", 0o600)
		}, func(t *testing.T, p Probe) {
			if p.Attn != HomeAttn || !p.Daemon {
				t.Errorf("%+v", p)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newBox(t)
			c.setup(t, b)
			p, err := b.host(t, builds).Probe(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			c.check(t, p)
		})
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A push, gzipped or not, makes ~/.attn with attn's marker, which
// internal/home takes for its own, and places the build checked, 0700;
// the probe then finds it there. A push to a home that has the build
// already keeps that one.
func TestPush(t *testing.T) {
	builds := fakeBuilds(t, installedJSON)
	b64 := builds.By["arm64"]
	for _, gz := range []bool{true, false} {
		b := newBox(t)
		h := b.host(t, builds)
		pushed, err := h.Push(t.Context(), Probe{Gzip: gz}, b64, nil)
		if err != nil || !pushed.Made || pushed.Sent == 0 {
			t.Fatalf("gzip %v: Push = %+v, %v", gz, pushed, err)
		}
		placed := filepath.Join(b.attn(), "builds", b64.Name(), "attn")
		if info, err := os.Stat(placed); err != nil || info.Mode().Perm() != 0o700 || mustRead(t, placed) != mustRead(t, b64.Path) {
			t.Errorf("gzip %v: the build placed %v, %v", gz, info, err)
		}
		if info, err := os.Stat(b.attn()); err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("~/.attn %v, %v", info, err)
		}
		if p, err := h.Probe(t.Context()); err != nil || !p.Holds(b64) {
			t.Errorf("probed after: %+v, %v", p, err)
		}
		if again, err := h.Push(t.Context(), Probe{Gzip: gz}, b64, nil); err != nil || again.Made {
			t.Errorf("a push of a build there: %+v, %v", again, err)
		}
		if leftovers, _ := filepath.Glob(filepath.Join(b.attn(), "builds", ".push-*")); len(leftovers) != 0 {
			t.Errorf("left %q", leftovers)
		}
	}
}

// The push's marker is internal/home's: the ~/.attn it makes is an attn
// home to Home.Check.
func TestTheMarkerIsTheHomes(t *testing.T) {
	b := newBox(t)
	builds := fakeBuilds(t, installedJSON)
	if _, err := b.host(t, builds).Push(t.Context(), Probe{}, builds.By["amd64"], nil); err != nil {
		t.Fatal(err)
	}
	if err := (home.Home{Path: b.attn()}).Check(); err != nil {
		t.Errorf("the pushed home: %v", err)
	}
}

// A stream cut short, or one that arrives other than it left, leaves no
// file, and no ~/.attn the push made; the next push succeeds.
func TestAPushCutShort(t *testing.T) {
	builds := fakeBuilds(t, installedJSON)
	build := builds.By["amd64"]
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	if _, err := zw.Write([]byte(mustRead(t, build.Path))); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, how string
		stdin     []byte
	}{
		{"cut short", "gz", gz.Bytes()[:gz.Len()/2]},
		{"corrupt", "raw", []byte("another build")},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newBox(t)
			_, err := b.conn.Exec(t.Context(), sshconn.Call{Script: pushScript, Args: []string{build.Name(), build.Hash, c.how}, Stdin: bytes.NewReader(c.stdin), Timeout: 10 * time.Second})
			if err == nil {
				t.Error("the push passed")
			}
			if _, err := os.Lstat(b.attn()); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("~/.attn is there: %v", err)
			}
			if _, err := b.host(t, builds).Push(t.Context(), Probe{Gzip: true}, build, nil); err != nil {
				t.Errorf("the next push: %v", err)
			}
		})
	}
	b := newBox(t)
	if err := os.MkdirAll(filepath.Join(b.attn(), "builds", build.Name()), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(b.attn(), ".attn-home"), "{\"format\":1}\n", 0o600)
	_, err := b.conn.Exec(t.Context(), sshconn.Call{Script: pushScript, Args: []string{build.Name(), build.Hash, "raw"}, Stdin: bytes.NewReader([]byte("another build")), Timeout: 10 * time.Second})
	if err == nil {
		t.Error("a corrupt push to attn's home passed")
	}
	if _, err := os.Stat(b.attn()); err != nil {
		t.Errorf("a push removed a home it didn't make: %v", err)
	}
}

// The removal refuses a home that isn't attn's, a symlink, or a daemon's;
// it stops the unit by systemctl and turns lingering off by loginctl only
// where install.json says attn turned it on; run again, it finishes.
func TestRemoval(t *testing.T) {
	builds := fakeBuilds(t, installedJSON)
	for _, c := range []struct {
		name, setup string
		refused     bool
	}{
		{"foreign", "notes", true},
		{"a daemon's", "attn.db", true},
	} {
		b := newBox(t)
		write(t, filepath.Join(b.attn(), c.setup), "", 0o600)
		if c.setup == "attn.db" {
			write(t, filepath.Join(b.attn(), ".attn-home"), "{\"format\":1}\n", 0o600)
		}
		if _, err := b.host(t, builds).Remove(t.Context()); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: %v", c.name, err)
		}
		if _, err := os.Stat(filepath.Join(b.attn(), c.setup)); err != nil {
			t.Errorf("%s: removed: %v", c.name, err)
		}
	}
	b := newBox(t)
	if err := os.Symlink(t.TempDir(), b.attn()); err != nil {
		t.Fatal(err)
	}
	if _, err := b.host(t, builds).Remove(t.Context()); !errors.Is(err, ErrRefused) {
		t.Errorf("a symlink: %v", err)
	}
	for _, linger := range []string{LingerAttn, LingerTheirs} {
		b := newBox(t)
		h := b.host(t, builds)
		if _, err := h.Push(t.Context(), Probe{}, builds.By["amd64"], nil); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(b.attn(), "node", "install.json"), `{"build":"`+builds.By["amd64"].Hash+`","at":"2026-11-17T10:00:00Z","by":"c-0123456789ab","linger":"`+linger+`"}`, 0o600)
		systemctl, loginctl := b.fake(t, "systemctl", "exit 0"), b.fake(t, "loginctl", "exit 0")
		r, err := h.Remove(t.Context())
		if err != nil || !r.Gone {
			t.Fatalf("%s: Remove = %+v, %v", linger, r, err)
		}
		if _, err := os.Lstat(b.attn()); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: ~/.attn left: %v", linger, err)
		}
		if got := mustRead(t, systemctl); got != "--user stop attn-node.service\n--user reset-failed attn-node.service\n--user stop "+HomeTmuxScopes+"\n" {
			t.Errorf("%s: systemctl %q", linger, got)
		}
		calls, err := os.ReadFile(loginctl)
		switch {
		case linger == LingerAttn && (string(calls) != "disable-linger\n" || r.Linger != "off"):
			t.Errorf("lingering attn turned on: loginctl %q, %+v", calls, r)
		case linger == LingerTheirs && !errors.Is(err, os.ErrNotExist):
			t.Errorf("lingering of theirs: loginctl %q", calls)
		}
		if again, err := h.Remove(t.Context()); err != nil || !again.Gone {
			t.Errorf("run again: %+v, %v", again, err)
		}
	}
}

// A host's answer is read strictly: an unknown key, a key twice, a value
// out of its pattern or with a control character, each refuses the whole
// answer. Its files of attn's are read as another build may have written
// them: a field this one doesn't know is passed over, and each it keeps
// is checked.
func TestProbeReadStrictly(t *testing.T) {
	const good = "os=Linux\narch=x86_64\nuid=1000\nuser=dev\nhome=/home/dev\nshell=/bin/bash\nattn=absent\ndf=/dev/sda1 100 50 4000000 2% /\nsum=sha256sum\n"
	if p, err := readProbe([]byte(good)); err != nil || p.GOArch != "amd64" || p.FreeKiB != 4000000 {
		t.Fatalf("a good probe: %+v, %v", p, err)
	}
	later := good + `install={"build":"` + strings.Repeat("a", 64) + `","at":"2026-11-17T10:00:00Z","by":"c-0123456789ab","linger":"attn","more":1}` + "\n" +
		`log={"format":1,"node":"n-0123456789ab","epoch":"e","follows":"c-ba9876543210","began":"2026-11-17T10:00:00Z","more":{"a":1}}` + "\n"
	if p, err := readProbe([]byte(later)); err != nil || p.Record == nil || p.Record.By != "c-0123456789ab" || p.Follows != "c-ba9876543210" {
		t.Errorf("files of a later build: %+v, %v", p, err)
	}
	if p, err := readProbe([]byte(strings.Replace(good, "user=dev", "user=dev@corp.example", 1))); err != nil || p.User != "dev@corp.example" {
		t.Errorf("a directory's user: %+v, %v", p, err)
	}
	third := func(part string) string {
		return good + `install={"build":"` + strings.Repeat("a", 64) + `","at":"2026-11-17T10:00:00Z","by":"c-0123456789ab","linger":"off","hooks":"attn","settings":"/s.json","harnesses":{` + part + `}}` + "\n"
	}
	p, err := readProbe([]byte(third(`"third":{"hooks":"attn","in":"/t/hooks.json"},"fourth":{"hooks":"off","in":"/f"}`)))
	if err != nil {
		t.Fatalf("other harnesses' hooks: %v", err)
	}
	if r := p.Record; r.HooksOf("third") != (HooksRecord{HooksAttn, "/t/hooks.json"}) || r.HooksOf("claude") != (HooksRecord{HooksAttn, "/s.json"}) || r.HooksOf("opencode") != (HooksRecord{}) ||
		!slices.Equal(r.Recorded(), []string{"claude", "opencode", "fourth", "third"}) {
		t.Errorf("other harnesses' hooks: %+v, recorded %q", r, r.Recorded())
	}
	for name, out := range map[string]string{
		"a harness's hooks":      third(`"third":{"hooks":"yes","in":"/t"}`),
		"where a harness's are":  third(`"third":{"hooks":"attn","in":"t"}`),
		"a harness's name":       third(`"$(reboot)":{"hooks":"attn","in":"/t"}`),
		"an unknown key":         good + "extra=1\n",
		"a key twice":            good + "os=Linux\n",
		"a value out of pattern": strings.Replace(good, "uid=1000", "uid=root", 1),
		"a control character":    strings.Replace(good, "user=dev", "user=d\x1bev", 1),
		"a user with a slash":    strings.Replace(good, "user=dev", "user=../dev", 1),
		"no equals sign":         good + "nothing\n",
		"install.json, two":      good + `install={"build":"` + strings.Repeat("a", 64) + `","at":"2026-11-17T10:00:00Z","by":"c-0123456789ab","linger":"attn"}{}` + "\n",
		"install.json's linger":  good + `install={"build":"` + strings.Repeat("a", 64) + `","at":"2026-11-17T10:00:00Z","by":"c-0123456789ab","linger":"yes"}` + "\n",
		"a follower not attn's":  good + `log={"format":1,"node":"n-0123456789ab","epoch":"e","follows":"$(reboot)","began":"2026-11-17T10:00:00Z"}` + "\n",
		"oversize":               good + "home=/" + strings.Repeat("a", maxValue) + "\n",
		"a df attn can't read":   strings.Replace(good, "df=/dev/sda1 100 50 4000000 2% /", "df=nothing", 1),
		"what the host is, left": "attn=absent\n",
	} {
		if p, err := readProbe([]byte(out)); !errors.Is(err, errAnswer) {
			t.Errorf("%s: %+v, %v", name, p, err)
		}
	}
}

// The Linux builds are the ones beside this attn's file, symlinks
// resolved; a missing one is left out, and asked for, says where make
// build writes it.
func TestTheBuildBesideThisAttn(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "bin", "attn"), "", 0o700)
	write(t, filepath.Join(dir, "bin", "attn-linux-amd64"), "a build", 0o700)
	link := filepath.Join(dir, "local", "attn")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "bin", "attn"), link); err != nil {
		t.Fatal(err)
	}
	bs, err := FindBuilds(link)
	if err != nil {
		t.Fatal(err)
	}
	b, err := bs.For("amd64")
	want, herr := wire.HashFile(filepath.Join(dir, "bin", "attn-linux-amd64"))
	if err != nil || herr != nil || b.Size != 7 || b.Hash != want || b.Path != filepath.Join(bs.Dir, "attn-linux-amd64") {
		t.Errorf("amd64: %+v, %v", b, err)
	}
	b, err = bs.For("arm64")
	if runtime.GOOS == "linux" && runtime.GOARCH == "arm64" { // this attn is one itself
		if err != nil || b.Path != filepath.Join(bs.Dir, "attn") {
			t.Errorf("arm64: %+v, %v", b, err)
		}
	} else if !errors.Is(err, ErrNoBuild) || !strings.Contains(err.Error(), "attn-linux-arm64") {
		t.Errorf("arm64: %v", err)
	}
}

// A build replaced since it was found isn't pushed: a daemon pushes only
// the file it found as it started.
func TestTheBuildFoundAtStartOnly(t *testing.T) {
	builds := fakeBuilds(t, installedJSON)
	b := builds.By["amd64"]
	if err := os.Remove(b.Path); err != nil {
		t.Fatal(err)
	}
	write(t, b.Path, "a newer build", 0o700)
	_, err := newBox(t).host(t, builds).Push(t.Context(), Probe{}, b, nil)
	if changed, ok := errors.AsType[*BuildChangedError](err); !errors.Is(err, ErrBuildChanged) || !ok || changed.Path != b.Path {
		t.Errorf("Push = %v", err)
	}
}

// A build of another commit than this attn, where both record one, is
// refused before it is pushed.
func TestAnotherCommitRefused(t *testing.T) {
	self := SelfRevision()
	builds := fakeBuilds(t, installedJSON)
	b := builds.By["amd64"]
	f, err := b.open("")
	if err != nil {
		t.Fatalf("no commit recorded: %v", err)
	}
	f.Close()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	theirs := revisionOf(exe)
	if theirs == "" || self == "" {
		t.Skip("this test binary records no commit")
	}
	other, err := findBuild(exe, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.open("0000000" + theirs[7:]); err == nil || !strings.Contains(err.Error(), "make build writes both") {
		t.Errorf("another commit: %v", err)
	}
}

// Linux on x86_64 and aarch64 is taken; another architecture, another OS,
// a ~/.attn not attn's, a daemon's home, a node another attn follows, no
// hash tool and too little room are refused, saying what to do.
func TestRefusals(t *testing.T) {
	builds := fakeBuilds(t, installedJSON)
	h := (&box{}).host(t, builds)
	ok := Probe{OS: "Linux", Arch: "x86_64", GOArch: "amd64", Attn: HomeAbsent, Sum: "sha256sum", FreeKiB: 1 << 20}
	for _, c := range []struct {
		name   string
		change func(*Probe)
		take   bool
		says   string
	}{
		{"x86_64", func(*Probe) {}, false, ""},
		{"aarch64", func(p *Probe) { p.Arch, p.GOArch = "aarch64", "arm64" }, false, ""},
		{"armv7l", func(p *Probe) { p.Arch, p.GOArch = "armv7l", "" }, false, "attn has Linux builds for x86_64 and aarch64 alone"},
		{"a Mac", func(p *Probe) { p.OS = "Darwin" }, false, "runs Darwin; attn puts itself on Linux alone"},
		{"foreign", func(p *Probe) { p.Attn = HomeForeign }, false, "isn't attn's"},
		{"a symlink", func(p *Probe) { p.Attn = HomeSymlink }, false, "is a symlink"},
		{"a daemon's", func(p *Probe) { p.Attn, p.Daemon = HomeAttn, true }, false, "an attn daemon's home"},
		{"another attn's node", func(p *Probe) { p.Attn, p.Follows = HomeAttn, "c-ba9876543210" }, false, "attn host take box"},
		{"another attn's node, taken", func(p *Probe) { p.Attn, p.Follows = HomeAttn, "c-ba9876543210" }, true, ""},
		{"a node another attn installed, its log followed by none", func(p *Probe) {
			p.Attn, p.Record = HomeAttn, &Record{By: "c-ba9876543210"}
		}, false, "another attn put there (c-ba9876543210), which no attn follows yet: attn host take box"},
		{"a node this attn installed", func(p *Probe) { p.Attn, p.Record = HomeAttn, &Record{By: "c-0123456789ab"} }, false, ""},
		{"a node this attn follows, another installed", func(p *Probe) {
			p.Attn, p.Follows, p.Record = HomeAttn, "c-0123456789ab", &Record{By: "c-ba9876543210"}
		}, false, ""},
		{"no hash tool", func(p *Probe) { p.Sum = "" }, false, "neither sha256sum nor shasum"},
		{"no room", func(p *Probe) { p.FreeKiB = 0 }, false, "less than 3 times the build"},
	} {
		p := ok
		c.change(&p)
		err := h.Refusal(p, c.take)
		if (c.says == "") != (err == nil) || (err != nil && (!errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), c.says))) {
			t.Errorf("%s: %v; want %q", c.name, err, c.says)
		}
	}
}

// failing is a connection that fails the call of one script.
type failing struct {
	Conn
	script string
}

func (f failing) Exec(ctx context.Context, call sshconn.Call) ([]byte, error) {
	if call.Script == f.script {
		return nil, errors.New("the link dropped")
	}
	return f.Conn.Exec(ctx, call)
}

// The daemon's upgrade, failing at each step in turn: a probe that fails
// leaves nothing, a push cut off leaves no build, an install that fails
// leaves the build placed but not current; each next run finishes. With
// nothing of attn's there, it says how to put attn there, once.
func TestEachStepFailing(t *testing.T) {
	builds := fakeBuilds(t, installedJSON)
	b := newBox(t)
	b.fake(t, "uname", `case $1 in -s) echo Linux ;; -m) echo x86_64 ;; esac`)
	h := b.host(t, builds)
	if err := h.Upgrade(t.Context(), func(string) {}); !errors.Is(err, wire.ErrNoAttn) || err.Error() != "attn isn't on box: attn host add box ssh dev@box puts it there" {
		t.Fatalf("an empty host: %v", err)
	}
	if _, err := h.Push(t.Context(), Probe{}, builds.By["amd64"], nil); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(b.attn(), "node", "install.json"), `{"build":"`+builds.By["amd64"].Hash+`","at":"2026-11-17T10:00:00Z","by":"c-0123456789ab","linger":"off"}`, 0o600)
	placed := filepath.Join(b.attn(), "builds", builds.By["amd64"].Name())
	for _, c := range []struct {
		script string
		placed bool
	}{{probeScript, false}, {pushScript, false}, {installScript, true}, {"", true}} {
		if c.script != installScript {
			if err := os.RemoveAll(placed); err != nil {
				t.Fatal(err)
			}
		}
		var steps []string
		h.Conn = failing{Conn: b.conn, script: c.script}
		err := h.Upgrade(t.Context(), func(s string) { steps = append(steps, s) })
		if (c.script == "") != (err == nil) {
			t.Errorf("failing %.20q: %v (steps %q)", c.script, err, steps)
		}
		if _, err := os.Stat(filepath.Join(placed, "attn")); (err == nil) != c.placed {
			t.Errorf("failing %.20q: the build placed: %v", c.script, err)
		}
		if leftovers, _ := filepath.Glob(filepath.Join(b.attn(), "builds", ".push-*")); len(leftovers) != 0 {
			t.Errorf("failing %.20q left %q", c.script, leftovers)
		}
	}
	calls := mustRead(t, filepath.Join(b.attn(), "install.calls"))
	if want := "node install --build " + builds.By["amd64"].Hash + " --attn c-0123456789ab\n"; !strings.HasSuffix(calls, want) {
		t.Errorf("attn node install ran with %q, want %q", calls, want)
	}
	var in Installed
	if err := json.Unmarshal([]byte(installedJSON), &in); err != nil || in.Kept.By != "detached" {
		t.Errorf("the install's answer %+v, %v", in, err)
	}
}

// A failed add takes away the ~/.attn it made, and only that: the home
// outside it is as it was after a first call there (under emulation, the
// emulator makes ~/.cache as anything first runs).
func TestAFailedAddLeavesNothing(t *testing.T) {
	builds := fakeBuilds(t, installedJSON)
	b := newBox(t)
	write(t, filepath.Join(b.home, "projects", "keep", "notes.txt"), "theirs", 0o600)
	h := b.host(t, builds)
	if _, err := h.Probe(t.Context()); err != nil {
		t.Fatal(err)
	}
	names := func() []string {
		entries, err := os.ReadDir(b.home)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(entries))
		for _, e := range entries {
			out = append(out, e.Name())
		}
		return out
	}
	before := names()
	pushed, err := h.Push(t.Context(), Probe{}, builds.By["amd64"], nil)
	if err != nil || !pushed.Made {
		t.Fatal(pushed, err)
	}
	if _, err := h.Remove(t.Context()); err != nil {
		t.Fatal(err)
	}
	if after := names(); !slices.Equal(after, before) || mustRead(t, filepath.Join(b.home, "projects", "keep", "notes.txt")) != "theirs" {
		t.Errorf("the home after: %q, was %q", after, before)
	}
}

// An install that leaves a node attn didn't start serving the home fails
// the daemon's upgrade, naming the kill to run, rather than having it
// upgrade again at every dial.
func TestAnUpgradeLeavingANode(t *testing.T) {
	builds := fakeBuilds(t, `{"changed":[],"kept":{"by":"detached"},"linger":"off","left":4242}`)
	b := newBox(t)
	b.fake(t, "uname", `case $1 in -s) echo Linux ;; -m) echo x86_64 ;; esac`)
	h := b.host(t, builds)
	if _, err := h.Push(t.Context(), Probe{}, builds.By["amd64"], nil); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(b.attn(), "node", "install.json"), `{"build":"`+builds.By["amd64"].Hash+`","at":"2026-11-17T10:00:00Z","by":"c-0123456789ab","linger":"off"}`, 0o600)
	if err := h.Upgrade(t.Context(), func(string) {}); err == nil || !strings.Contains(err.Error(), "kill 4242 there") {
		t.Errorf("Upgrade = %v", err)
	}
}

// tmuxAt gives the box attn's tmux at a socket, which only the test's
// fakes answer: a socket in a short folder, linked into ~/.attn/tmux,
// and, where recorded is set, tmux/binary naming it.
func (b *box) tmuxAt(t *testing.T, recorded string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "tm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ln, err := new(net.ListenConfig).Listen(t.Context(), "unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	tmuxDir := filepath.Join(b.attn(), "tmux")
	if err := os.MkdirAll(tmuxDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "s"), filepath.Join(tmuxDir, "sock")); err != nil {
		t.Fatal(err)
	}
	if recorded != "" {
		write(t, filepath.Join(tmuxDir, "binary"), recorded+"\n", 0o600)
	}
}

// The probe counts the sessions of attn's tmux with the tmux that started
// its server, as tmux/binary records it, not the first on PATH (on an
// Ubuntu 24.04 VM, /bin/tmux 3.4 beside a 3.8 that started it); without a
// record, or one gone, with the first on PATH. No server is no session; a
// server that won't list its sessions to that tmux is unlisted, not idle. The
// sessions of attn's runs it names, and not one of yours beside them.
func TestTheProbeCountsWithTheRecordedTmux(t *testing.T) {
	builds := fakeBuilds(t, installedJSON)
	for _, c := range []struct {
		name, recorded, path string
		want                 int
		runs                 []string
		unlisted             bool
	}{
		{"recorded", "newer", "exit 0", 3, []string{"r-000000000001", "r-00000000000a"}, false},
		{"no record", "", "exit 0", 0, nil, false},
		{"one of yours alone", "", `case "$*" in *list-sessions*) echo r-mine: 1 windows ;; esac`, 1, nil, false},
		{"the record's tmux gone", "/nowhere/tmux", "exit 0", 0, nil, false},
		{"no server", "", "echo no server running on /home/dev/.attn/tmux/sock >&2; exit 1", 0, nil, false},
		{"a server that won't list them", "", "echo server exited unexpectedly >&2; exit 1", 0, nil, true},
	} {
		b := newBox(t)
		if err := (home.Home{Path: b.attn()}).Ensure(slog.New(slog.DiscardHandler)); err != nil {
			t.Fatal(err)
		}
		b.fake(t, "tmux", c.path)
		newer := b.fake(t, "newer", "echo r-000000000001: 1 windows; echo mine: 2 windows; echo r-00000000000a: 1 windows")
		recorded := c.recorded
		if recorded == "newer" {
			recorded = strings.TrimSuffix(newer, ".calls")
		}
		b.tmuxAt(t, recorded)
		p, err := b.host(t, builds).Probe(t.Context())
		if err != nil || p.Sessions != c.want || !slices.Equal(p.Runs, c.runs) || p.Unlisted != c.unlisted {
			t.Errorf("%s: %d sessions, runs %q, unlisted %v, %v; want %d, %q, %v", c.name, p.Sessions, p.Runs, p.Unlisted, err, c.want, c.runs, c.unlisted)
		}
	}
}

// The removal refuses while attn's tmux holds a session, as the probe
// counts them, or runs but won't list them, removing nothing; an idle
// server, or none, is ended with the tmux that started it, every scope of
// the home's servers stopped, and the home removed.
func TestRemovalRefusesASession(t *testing.T) {
	builds := fakeBuilds(t, installedJSON)
	for _, c := range []struct {
		name, listing, refused string
	}{
		{"busy", `case "$*" in *list-sessions*) echo r-000000000001: 1 windows ;; esac`, "holds a session"},
		{"unlisted", `case "$*" in *list-sessions*) echo server exited unexpectedly >&2; exit 1 ;; esac`, "won't list its sessions"},
		{"idle", "exit 0", ""},
		{"no server", `case "$*" in *list-sessions*) echo no server running on /home/dev/.attn/tmux/sock >&2; exit 1 ;; esac`, ""},
	} {
		b := newBox(t)
		h := b.host(t, builds)
		if _, err := h.Push(t.Context(), Probe{}, builds.By["amd64"], nil); err != nil {
			t.Fatal(err)
		}
		recorded := b.fake(t, "recorded-tmux", c.listing)
		b.tmuxAt(t, strings.TrimSuffix(recorded, ".calls"))
		systemctl := b.fake(t, "systemctl", "exit 0")
		_, err := h.Remove(t.Context())
		switch {
		case c.refused != "" && (!errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), c.refused)):
			t.Errorf("%s: %v", c.name, err)
		case c.refused != "":
			if _, err := os.Stat(b.attn()); err != nil {
				t.Errorf("%s: ~/.attn removed: %v", c.name, err)
			}
			if _, err := os.Stat(systemctl); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s: systemctl ran", c.name)
			}
		case err != nil:
			t.Errorf("%s: %v", c.name, err)
		case !strings.Contains(mustRead(t, recorded), "kill-server") || !strings.Contains(mustRead(t, systemctl), "--user stop "+HomeTmuxScopes):
			t.Errorf("%s: tmux ran %q, systemctl %q", c.name, mustRead(t, recorded), mustRead(t, systemctl))
		}
	}
}

// attn node hooks' answer is read strictly, OpenCode's part with Claude's or
// without: attn, theirs or off, absolute paths, nothing else.
func TestTheHooksAnswer(t *testing.T) {
	builds := fakeBuilds(t, installedJSON)
	for _, c := range []struct {
		answer string
		want   HookedAll
		ok     bool
	}{
		{`{"changed":true,"path":"/home/dev/.claude/settings.json","backup":"/home/dev/.attn/backups/settings-1.json","hooks":"attn"}`,
			HookedAll{Changed: true, Path: "/home/dev/.claude/settings.json", Backup: "/home/dev/.attn/backups/settings-1.json", Hooks: HooksAttn}, true},
		{`{"changed":false,"path":"/home/dev/.claude/settings.json","hooks":"off","opencode":{"changed":true,"path":"/home/dev/.config/opencode/plugins/attn","hooks":"attn"}}`,
			HookedAll{Path: "/home/dev/.claude/settings.json", Hooks: HooksOff,
				OpenCode: &Hooked{Changed: true, Path: "/home/dev/.config/opencode/plugins/attn", Hooks: HooksAttn}}, true},
		{`{"changed":false,"path":"/home/dev/.claude/settings.json","hooks":"theirs"}`, HookedAll{Path: "/home/dev/.claude/settings.json", Hooks: HooksTheirs}, true},
		{`{"changed":false,"path":"/home/dev/.claude/settings.json","hooks":"off"}`, HookedAll{Path: "/home/dev/.claude/settings.json", Hooks: HooksOff}, true},
		{`{"changed":false,"path":"/s.json","hooks":"off","harnesses":{"third":{"changed":true,"path":"/t/hooks.json","hooks":"attn"}}}`,
			HookedAll{Path: "/s.json", Hooks: HooksOff, Harnesses: map[string]Hooked{"third": {Changed: true, Path: "/t/hooks.json", Hooks: HooksAttn}}}, true},
		{`{"changed":false,"path":"/s.json","hooks":"off","harnesses":{"third":{"changed":true,"path":"t","hooks":"attn"}}}`, HookedAll{}, false},
		{`{"changed":false,"path":"/s.json","hooks":"off","harnesses":{"a b":{"changed":true,"path":"/t","hooks":"attn"}}}`, HookedAll{}, false},
		{`{"changed":false,"path":"settings.json","hooks":"off"}`, HookedAll{}, false},
		{`{"changed":false,"path":"/s.json","hooks":"some"}`, HookedAll{}, false},
		{`{"changed":false,"path":"/s.json","hooks":"off","email":"x"}`, HookedAll{}, false},
		{`{"changed":false,"path":"/s.json","hooks":"off","opencode":{"changed":false,"path":"plugins","hooks":"off"}}`, HookedAll{}, false},
		{`{"changed":false,"path":"/s.json","hooks":"off","opencode":{"changed":false,"path":"/p","hooks":"off","key":"x"}}`, HookedAll{}, false},
	} {
		b := newBox(t)
		write(t, filepath.Join(b.attn(), "bin", "attn"), "#!/bin/sh\n[ \"$*\" = \"node hooks install --claude\" ] || exit 9\necho '"+c.answer+"'\n", 0o700)
		got, err := b.host(t, builds).Hooks(t.Context(), HooksInstall, []string{"claude"})
		if (err == nil) != c.ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, %v", c.answer, got, err)
		}
	}
	for asked, harnesses := range map[string][]string{
		"node hooks status --claude":              {"claude"},
		"node hooks status":                       {"claude", "opencode"},
		"node hooks status --with third":          {"claude", "opencode", "third"},
		"node hooks status --claude --with third": {"claude", "third"},
	} {
		b := newBox(t)
		write(t, filepath.Join(b.attn(), "bin", "attn"), "#!/bin/sh\n[ \"$*\" = \""+asked+"\" ] || exit 9\necho '{\"changed\":false,\"path\":\"/s.json\",\"hooks\":\"off\"}'\n", 0o700)
		if _, err := b.host(t, builds).Hooks(t.Context(), HooksStatus, harnesses); err != nil {
			t.Errorf("%v: %v; want %s asked", harnesses, err, asked)
		}
	}
}

// An uninstall that an attn from before --with refuses is asked again for the
// harnesses it knows; an install isn't, nor an uninstall that fails otherwise.
func TestHooksAskedOfAnAttnFromBeforeWith(t *testing.T) {
	builds := fakeBuilds(t, installedJSON)
	for _, c := range []struct {
		name  string
		do    HooksDo
		exit  string
		asked string
		ok    bool
	}{
		{"uninstall", HooksUninstall, "2", "node hooks uninstall --with third\nnode hooks uninstall\n", true},
		{"install", HooksInstall, "2", "node hooks install --with third\n", false},
		{"an uninstall that fails", HooksUninstall, "1", "node hooks uninstall --with third\n", false},
	} {
		b := newBox(t)
		log := filepath.Join(b.attn(), "asked")
		write(t, filepath.Join(b.attn(), "bin", "attn"), "#!/bin/sh\necho \"$*\" >> '"+log+"'\ncase \"$*\" in *--with*) exit "+c.exit+";; esac\n"+
			`echo '{"changed":true,"path":"/s.json","hooks":"off"}'`+"\n", 0o700)
		hooked, err := b.host(t, builds).Hooks(t.Context(), c.do, []string{"claude", "opencode", "third"})
		asked, readErr := os.ReadFile(log)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if (err == nil) != c.ok || hooked.Changed != c.ok || string(asked) != c.asked {
			t.Errorf("%s: %+v, %v, asked %q", c.name, hooked, err, asked)
		}
	}
}
