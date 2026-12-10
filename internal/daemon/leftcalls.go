package daemon

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/provider/exe"
)

// psWait bounds ps, which lists this user's processes for killLeftCalls.
const psWait = 5 * time.Second

// killLeftCalls kills the provider calls an attn that died left running.
// A call's process group is killed once its ctx ends, so only an attn
// killed outright leaves one: an orphan, launchd's now, of this user,
// leading its own group, whose argv is a call's. macOS shows ps -E no
// environment of its own binaries, /usr/bin/ssh among them, so a call is
// known by its argv, not a variable it carries.
func killLeftCalls(ctx context.Context, log *slog.Logger) {
	out, err := procutil.Run(ctx, procutil.Cmd{Path: "/bin/ps", Args: []string{"-U", strconv.Itoa(os.Getuid()), "-ww", "-o", "pid=,ppid=,pgid=,command="},
		Env: []string{"PATH=/usr/bin:/bin"}, Timeout: psWait, MaxStdout: 8 << 20, MaxStderr: 4 << 10})
	if err != nil {
		if ctx.Err() == nil {
			log.Warn("can't list this user's processes for provider calls left running", "err", err)
		}
		return
	}
	killed := 0
	for _, group := range leftCalls(out, exe.IsCall) {
		if err := syscall.Kill(-group, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			log.Warn("can't kill a provider call left running", "pgid", group, "err", err)
			continue
		}
		killed++
	}
	if killed > 0 {
		log.Info("killed provider calls an attn that died left running", "calls", killed)
	}
}

// leftCalls is the process groups ps's lines (pid, ppid, pgid, command)
// name that a dead attn's calls lead: each an orphan (its parent pid 1)
// leading its own group, whose command isCall says is a call.
func leftCalls(ps []byte, isCall func(command string) bool) []int {
	var groups []int
	lines := bufio.NewScanner(bytes.NewReader(ps))
	lines.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) < 4 {
			continue
		}
		pid, errPid := strconv.Atoi(fields[0])
		ppid, errPpid := strconv.Atoi(fields[1])
		pgid, errPgid := strconv.Atoi(fields[2])
		if errPid != nil || errPpid != nil || errPgid != nil || ppid != 1 || pid != pgid || pid <= 1 {
			continue
		}
		if isCall(strings.Join(fields[3:], " ")) {
			groups = append(groups, pgid)
		}
	}
	return groups
}
