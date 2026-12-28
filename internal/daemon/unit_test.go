package daemon

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/loginitem"
	"github.com/samsar/attn/internal/procutil"
)

// fakeUnit is a home's service with a systemctl that keeps what it was told,
// and says the service is enabled and runs pid once started.
func fakeUnit(t *testing.T) (u *Unit, asked *[]string) {
	t.Helper()
	runtimeDir, err := os.MkdirTemp("", "u")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(runtimeDir) })
	if err := os.Mkdir(filepath.Join(runtimeDir, "systemd"), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(runtimeDir, "systemd", "private"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	asked = &[]string{}
	enabled, pid := "", "0"
	sd := &systemd{user: "you", runtimeDir: runtimeDir, lingerDir: t.TempDir(), lookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
		run: func(_ context.Context, c procutil.Cmd) ([]byte, error) {
			line := strings.Join(append([]string{filepath.Base(c.Path)}, c.Args...), " ")
			*asked = append(*asked, line)
			switch {
			case strings.Contains(line, " enable "):
				enabled = "enabled"
			case strings.Contains(line, " start "):
				pid = "4242"
			case strings.Contains(line, " stop "):
				pid = "0"
			case strings.Contains(line, " disable --now "):
				enabled, pid = "", "0"
			case strings.Contains(line, " show "):
				return []byte("MainPID=" + pid + "\nUnitFileState=" + enabled + "\n"), nil
			}
			return nil, nil
		}}
	return &Unit{sd: sd, name: "attn-daemon.service", dir: filepath.Join(t.TempDir(), "systemd", "user")}, asked
}

var unitSpec = loginitem.Spec{Program: "/opt/an attn/100%/attn", Home: "/home/you/.attn", Log: "/home/you/.attn/logs/daemon.log",
	Dirs: []string{"/home/you/.local/bin"}, Env: []loginitem.Var{{Name: "CODEX_HOME", Value: `/a "b"`}}}

// Installing writes the service, enables it and starts it; taking it out stops
// it and leaves no file.
func TestUnit(t *testing.T) {
	u, asked := fakeUnit(t)
	ctx := t.Context()
	if err := u.Install(ctx, unitSpec); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(u.Path())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`ExecStart="/opt/an attn/100%%/attn" daemon`, `Environment="ATTN_HOME=/home/you/.attn"`, `Environment="CODEX_HOME=/a \"b\""`,
		`Environment="PATH=/home/you/.local/bin:/usr/local/sbin:`, "Restart=on-failure", "KillMode=process", "WantedBy=default.target",
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the service lacks %s:\n%s", want, b)
		}
	}
	for _, want := range []string{"systemctl --user daemon-reload", "systemctl --user enable attn-daemon.service", "systemctl --user start attn-daemon.service"} {
		if !slices.Contains(*asked, want) {
			t.Errorf("never ran %s: %q", want, *asked)
		}
	}
	if job, err := u.Status(ctx); err != nil || !job.Loaded || job.PID != 4242 {
		t.Errorf("installed: %+v, %v", job, err)
	}
	if removed, err := u.Uninstall(ctx); err != nil || !removed {
		t.Errorf("uninstall: %v, %v", removed, err)
	}
	if _, err := os.Stat(u.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("its file is still there: %v", err)
	}
	if removed, err := u.Uninstall(ctx); err != nil || removed {
		t.Errorf("uninstall of none: %v, %v", removed, err)
	}
}

// sudo, a build in a temporary place, and a machine without systemd are
// refused before anything is written.
func TestUnitRefuses(t *testing.T) {
	u, _ := fakeUnit(t)
	bySudo := *u
	bySudo.root = true
	if err := bySudo.Install(t.Context(), unitSpec); err == nil || !strings.Contains(err.Error(), "sudo") {
		t.Errorf("under sudo: %v", err)
	}
	temporary := unitSpec
	temporary.Program = "/tmp/go-build1/attn"
	if err := u.Install(t.Context(), temporary); err == nil || !strings.Contains(err.Error(), "temporary build") {
		t.Errorf("a temporary build: %v", err)
	}
	without := *u
	without.sd = &systemd{}
	if err := without.Install(t.Context(), unitSpec); !errors.Is(err, loginitem.ErrNoSession) {
		t.Errorf("without systemd: %v", err)
	}
	if _, err := os.Stat(u.dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused install made %s: %v", u.dir, err)
	}
}
