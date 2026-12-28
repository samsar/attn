package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/template"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/loginitem"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/safefile"
)

// Unit is the systemd user service that starts a home's daemon at login on
// Linux and again after a crash, as the launchd agent does on macOS. Its file
// is in ~/.config/systemd/user.
type Unit struct {
	sd   *systemd
	name string // attn-daemon.service, another home's with its hash
	dir  string
	root bool // run by sudo, whose user isn't you
}

// UnitBase begins the name of the service that runs a home's daemon.
const UnitBase = "attn-daemon"

// systemdPATH follows the harnesses' own folders in the daemon's PATH.
const systemdPATH = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/home/linuxbrew/.linuxbrew/bin"

// UnitOf is h's service on this machine. Its calls fail with
// loginitem.ErrNoSession where no systemd answers this user.
func UnitOf(h home.Home) (*Unit, error) {
	dir, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("find ~/.config/systemd/user: %w", err)
	}
	return &Unit{sd: thisSystemd(), name: homeUnit(h, UnitBase) + ".service", dir: filepath.Join(dir, ".config", "systemd", "user"),
		root: os.Geteuid() == 0 && os.Getenv("SUDO_USER") != ""}, nil
}

// By names systemd in a sentence.
func (*Unit) By() string { return "systemd" }

func (u *Unit) Label() string { return u.name }
func (u *Unit) Path() string  { return filepath.Join(u.dir, u.name) }

// answers reports whether the user's manager can be asked: systemctl is there,
// and its private socket.
func (s *systemd) answers() bool {
	if s.lookPath == nil {
		return false
	}
	if info, err := os.Stat(filepath.Join(s.runtimeDir, "systemd", "private")); err != nil || info.Mode().Type() != fs.ModeSocket {
		return false
	}
	_, err := s.lookPath("systemctl")
	return err == nil
}

// Status asks systemd about the service.
func (u *Unit) Status(ctx context.Context) (loginitem.Job, error) {
	if !u.sd.answers() {
		return loginitem.Job{}, fmt.Errorf("%w: no systemd user manager answers", loginitem.ErrNoSession)
	}
	out, err := u.sd.systemctl(ctx, "show", u.name, "-p", "UnitFileState", "-p", "MainPID", "-p", "FragmentPath")
	if err != nil {
		return loginitem.Job{}, fmt.Errorf("systemctl --user show %s: %w", u.name, err)
	}
	var job loginitem.Job
	for line := range strings.Lines(string(out)) {
		switch key, value, _ := strings.Cut(strings.TrimSpace(line), "="); key {
		case "FragmentPath":
			if err := loginitem.Ours(value, u.Path()); err != nil {
				return loginitem.Job{}, err
			}
		case "UnitFileState":
			job.Loaded = value == "enabled"
		case "MainPID":
			if job.PID, err = strconv.Atoi(value); err != nil {
				return loginitem.Job{}, fmt.Errorf("systemctl --user show %s: its pid %q: %w", u.name, value, err)
			}
		}
	}
	return job, nil
}

// Preflight refuses what Install would: sudo, which would install it for
// root, a spec systemd couldn't run for long, or no systemd that answers
// (loginitem.ErrNoSession). It changes nothing.
func (u *Unit) Preflight(ctx context.Context, spec loginitem.Spec) error {
	if u.root {
		return errors.New("install the systemd service as your own user, not with sudo: it is a user service, and attn never needs sudo")
	}
	if err := spec.Check("the systemd service"); err != nil {
		return err
	}
	_, err := u.Status(ctx)
	return err
}

// Install writes the service, enables it and starts it. A service that runs
// already is stopped first, so systemd takes the new file.
func (u *Unit) Install(ctx context.Context, spec loginitem.Spec) error {
	if err := u.Preflight(ctx, spec); err != nil {
		return err
	}
	data, err := renderUnit(spec)
	if err != nil {
		return err
	}
	job, err := u.Status(ctx)
	if err != nil {
		return err
	}
	if job.PID != 0 {
		if err := u.sd.stopUnit(ctx, u.name); err != nil {
			return fmt.Errorf("stop the old systemd service: %w", err)
		}
	}
	if err := os.MkdirAll(u.dir, 0o755); err != nil { //nolint:gosec // G301: systemd's folder is conventionally 0755, and holds no secrets
		return fmt.Errorf("make %s: %w", u.dir, err)
	}
	if _, err := safefile.Edit(u.Path(), 0o644, func(safefile.File) ([]byte, error) { return data, nil }, nil); err != nil {
		return fmt.Errorf("write the systemd service: %w", err)
	}
	for _, args := range [][]string{{"daemon-reload"}, {"enable", u.name}, {"start", u.name}} {
		if _, err := u.sd.systemctl(ctx, args...); err != nil {
			return fmt.Errorf("systemctl --user %s: %w", strings.Join(args, " "), err)
		}
	}
	return nil
}

// Kickstart has systemd start the service's daemon now, as at login. One that
// runs is left alone.
func (u *Unit) Kickstart(ctx context.Context) error {
	_, _ = u.sd.systemctl(ctx, "reset-failed", u.name) // fails for one that hasn't failed
	if _, err := u.sd.systemctl(ctx, "start", u.name); err != nil {
		return fmt.Errorf("start the systemd service's daemon: %w", err)
	}
	return nil
}

// Uninstall stops the service's daemon, disables it and removes its file.
func (u *Unit) Uninstall(ctx context.Context) (removed bool, err error) {
	job, err := u.Status(ctx)
	if err != nil {
		return false, err
	}
	_, statErr := os.Lstat(u.Path())
	there := statErr == nil
	if job.Loaded || job.PID != 0 {
		if _, err := u.sd.systemctl(ctx, "disable", "--now", u.name); err != nil {
			return false, fmt.Errorf("take out the systemd service: %w", err)
		}
	}
	if there {
		if err := os.Remove(u.Path()); err != nil {
			return job.Loaded, fmt.Errorf("remove the systemd service's file: %w", err)
		}
		if _, err := u.sd.systemctl(ctx, "daemon-reload"); err != nil {
			return true, fmt.Errorf("systemctl --user daemon-reload: %w", err)
		}
	}
	return there || job.Loaded, nil
}

// unitFile is the service: restarted when it fails, at most every 10 s, and
// left stopped once it exits 0 (told to stop, another daemon serving the home,
// or refusing to start until the cause is fixed). KillMode=process ends attn's
// daemon alone, never what it started to outlive it.
var unitFile = template.Must(template.New("unit").Funcs(template.FuncMap{"arg": unitArg, "text": unitText}).Parse(
	`# Written by attn: attn daemon install writes it, attn daemon uninstall removes it.
[Unit]
Description=attn's daemon

[Service]
ExecStart={{arg .Program}} daemon
WorkingDirectory={{text .Home}}
Environment={{arg (print "ATTN_HOME=" .Home)}}
{{- range .Env}}
Environment={{arg (print .Name "=" .Value)}}
{{- end}}
Environment={{arg (print "PATH=" .PATH)}}
StandardOutput=append:{{text .Log}}
StandardError=append:{{text .Log}}
Restart=on-failure
RestartSec=10s
TimeoutStopSec=15s
KillMode=process

[Install]
WantedBy=default.target
`))

func renderUnit(spec loginitem.Spec) ([]byte, error) {
	for _, s := range append([]string{spec.Program, spec.Home, spec.Log}, spec.Dirs...) {
		if strings.ContainsAny(s, "\n\r") {
			return nil, fmt.Errorf("a systemd service can't name %q, which has a line break", s)
		}
	}
	var b bytes.Buffer
	if err := unitFile.Execute(&b, struct {
		loginitem.Spec
		PATH string
	}{spec, spec.Path(systemdPATH)}); err != nil {
		return nil, fmt.Errorf("write the systemd service: %w", err)
	}
	return b.Bytes(), nil
}

// unitText is s where systemd reads the rest of the line: % begins a specifier.
func unitText(s string) string { return strings.ReplaceAll(s, "%", "%%") }

// unitArg is s as one quoted word.
func unitArg(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "\n", `\n`).Replace(s) + `"`
}

// Lingering is whether systemd keeps this user's services without a login,
// and who the user is, "" where there is no systemd.
func (u *Unit) Lingering() (on bool, user string) { return u.sd.lingers(), u.sd.user }

// Linger turns lingering on, which systemd may refuse without a password.
func (u *Unit) Linger(ctx context.Context) error {
	path, err := u.sd.lookPath("loginctl")
	if err != nil {
		return err
	}
	if _, err := u.sd.run(ctx, procutil.Cmd{Path: path, Args: []string{"enable-linger", "--no-ask-password"}, Env: u.sd.env,
		Timeout: systemctlWait, MaxStdout: 4 << 10, MaxStderr: 4 << 10}); err != nil {
		return fmt.Errorf("loginctl enable-linger: %w", err)
	}
	return nil
}

// DaemonTmuxScope is the scope h's tmux servers start in where a systemd
// service runs this daemon, so that stopping the service ends no agent; nil
// elsewhere.
func DaemonTmuxScope(h home.Home) *procutil.Scope {
	cgroup, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return nil
	}
	kept := keptBy(os.Getenv, cgroup)
	if kept.By != model.KeptBySystemd || !strings.HasPrefix(kept.Unit, UnitBase) {
		return nil
	}
	return TmuxScope(h, kept)
}
