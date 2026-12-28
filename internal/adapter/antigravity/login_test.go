package antigravity

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

// onHost is an adapter as a host's node has it, for a user whose home is yours, and which
// finds agy on the login shell's PATH alone.
func onHost(yours string, more ...func(*Config)) *Adapter {
	cfg := Config{
		OS: "linux", OnHost: true, Home: filepath.Join(yours, homeName),
		LookPath: func(string) (string, error) { return "", errors.New("none") },
	}
	for _, change := range more {
		change(&cfg)
	}
	return New(cfg)
}

// known has a know the version of the agy at bin, so that it isn't run to say it.
func known(t *testing.T, a *Adapter, bin, version string) {
	t.Helper()
	info, err := os.Stat(bin)
	if err != nil {
		t.Fatal(err)
	}
	a.versions.last = versionRead{file: info, version: version, at: time.Now(), wait: time.Hour}
}

// On a host agy is the login shell's, as that was last read, so one installed or moved
// since the node started is found, and one that has gone isn't installed. On this Mac it
// stays the one it was.
func TestAgyOfTheLoginShell(t *testing.T) {
	first, yours := standIn(t)
	second, _ := standIn(t)
	a := onHost(yours)
	if _, err := a.Launch(node.RunSpec{}); a.Path() != "" || !errors.Is(err, node.ErrNotInstalled) {
		t.Errorf("before any: %q, %v", a.Path(), err)
	}
	for _, bin := range []string{first, second} {
		a.Login([]string{"HOME=" + yours, "PATH=/none:" + filepath.Dir(bin)})
		if got := a.Path(); got != bin {
			t.Errorf("found %q, want %q", got, bin)
		}
		known(t, a, bin, "1.6.4")
		if cmd, err := a.Launch(node.RunSpec{Env: []string{"HOME=" + yours}}); err != nil || len(cmd.Argv) == 0 || cmd.Argv[0] != bin {
			t.Errorf("starts %q, %v", cmd.Argv, err)
		}
	}
	a.Login([]string{"PATH=/none"})
	if _, err := a.Launch(node.RunSpec{}); a.Path() != "" || !errors.Is(err, node.ErrNotInstalled) {
		t.Errorf("taken away: %q, %v", a.Path(), err)
	}

	gone := onHost(yours, func(c *Config) { c.Bin = first + "-gone" })
	if _, err := gone.Launch(node.RunSpec{}); !errors.Is(err, node.ErrNotInstalled) {
		t.Errorf("set to one that has gone: %v", err)
	}

	mac := New(Config{LookPath: func(string) (string, error) { return second, nil }})
	if mac.Login([]string{"PATH=" + filepath.Dir(first)}); mac.Path() != second {
		t.Errorf("on this machine: %q", mac.Path())
	}
}

// What a host's node refuses to start says what to do there, within the 200 characters
// that a host's words are cut to, and nothing of this Mac's settings.
func TestAHostsRefusals(t *testing.T) {
	bin, yours := standIn(t)
	long := "/home/dev/" + strings.Repeat("a-long-folder-name/", 10)
	for _, tt := range []struct{ name, version, home, want string }{
		{"an old agy", "1.6.2", yours, "attn starts agy 1.6.3 or later, and "},
		{"another home", "1.6.4", long, "leave HOME in the login shell there as your account has it"},
	} {
		a := onHost(yours)
		a.Login([]string{"PATH=" + filepath.Dir(bin)})
		known(t, a, bin, tt.version)
		_, err := a.Launch(node.RunSpec{Env: []string{"HOME=" + tt.home}})
		if !errors.Is(err, node.ErrCantStart) || errors.Is(err, node.ErrNotInstalled) || !strings.Contains(textutil.Clean(err.Error(), 200), tt.want) {
			t.Errorf("%s: %v, want %q", tt.name, err, tt.want)
		}
		if strings.Contains(err.Error(), "config.yaml") || strings.Contains(err.Error(), "daemon") {
			t.Errorf("%s: it names what is on the Mac: %v", tt.name, err)
		}
	}
}
