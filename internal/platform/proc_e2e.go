//go:build e2e

package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// testRun is a file of the end-to-end tests' that says what is theirs: the pid of
// the test process and when that began, in microseconds, then, a line each, the path
// of each program they made to run, or the pid of a process of theirs and when that
// began, as of a command that outlived the agent whose it was. goBuild links it into
// the attn they run (test/e2e).
var testRun string

// What the end-to-end tests build finds no process but the tests' own. Any other,
// an agent of yours or of another run's, would be on a test's board, and attn would
// ask what it was started with and which files it holds open.
func init() {
	testingAgents = true
	list = func() ([]Proc, error) {
		all, err := processes()
		if err != nil {
			return nil, err
		}
		return ofTheTests(all)
	}
}

// ofTheTests is those of all that are the tests' own: this process and the test
// process; the processes they name; what runs a program of theirs, with what is above
// it, as far as it began after the tests did; and all that these began. The program
// tells where the parents don't: attn's tmux server is nobody's child, and an agent
// there may be below a script that launched it. Only a process that began after the tests did is
// asked for its program, and none for its environment or, but under Rosetta
// (programOf), its arguments.
//
// All below one of theirs counts as theirs. So would all below a user's systemd that
// began during the tests, as at a login on Linux, and adopted something of theirs.
func ofTheTests(all []Proc) ([]Proc, error) {
	byPID := make(map[int]Proc, len(all))
	for _, p := range all {
		byPID[p.PID] = p
	}
	own := map[int]bool{os.Getpid(): true}
	if testRun != "" {
		b, err := os.ReadFile(testRun)
		if err != nil {
			return nil, fmt.Errorf("the tests that built this attn are over: %w", err)
		}
		lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
		// Another process can get the pid of one that has ended, as of tests that were
		// killed, which leave the file.
		named := func(line string) (p Proc, runs bool, err error) {
			var pid int
			var began int64
			if _, err := fmt.Sscan(line, &pid, &began); err != nil {
				return Proc{}, false, err
			}
			p, runs = byPID[pid]
			return p, runs && p.Start.Sub(time.UnixMicro(began)).Abs() <= StartSlack, nil
		}
		tests, run, err := named(lines[0])
		if err != nil {
			return nil, fmt.Errorf("read which tests built this attn: %w", err)
		}
		if !run {
			return nil, errors.New("the tests that built this attn are over")
		}
		own[tests.PID] = true
		for _, line := range lines[1:] {
			if p, runs, err := named(line); err == nil && runs { // else a program, or one that has ended
				own[p.PID] = true
			}
		}
		for _, p := range all {
			if p.Start.Before(tests.Start) {
				continue
			}
			if program := programOf(p.PID); program == "" || !slices.Contains(lines[1:], program) {
				continue
			}
			for there := true; there && !own[p.PID] && !p.Start.Before(tests.Start); p, there = byPID[p.PPID] {
				own[p.PID] = true
			}
		}
	}
	var isOwn func(pid int) bool
	isOwn = func(pid int) bool {
		if is, known := own[pid]; known {
			return is
		}
		own[pid] = false // until it is known, so that no loop is endless
		p, there := byPID[pid]
		own[pid] = there && isOwn(p.PPID)
		return own[pid]
	}
	return slices.DeleteFunc(all, func(p Proc) bool { return !isOwn(p.PID) }), nil
}

// programOf is the path of the program that pid runs, "" where it can't be told. Under
// Rosetta, as in an amd64 container on Apple silicon, the file each process runs is
// Rosetta's own, and argv[0] names the program (RunFiles).
func programOf(pid int) string {
	file, _ := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "exe")) // Linux alone has it
	if filepath.Base(file) != "rosetta" {
		path, _ := ProcExe(pid)
		return path
	}
	args, err := ProcArgs(pid)
	if err != nil || len(args) == 0 || !filepath.IsAbs(args[0]) {
		return ""
	}
	path, _ := filepath.EvalSymlinks(args[0])
	return path
}
