package platform

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// exeLooks is how often ProcExe looks again because the process has begun to
// run another program meanwhile.
const exeLooks = 20

// ProcExe returns the path of the file pid runs, as it is now: resolved, so
// through a symlink its target, and where it was moved to since. Of a script
// it is the interpreter's. A file deleted or replaced since is ErrExeGone,
// never the path of what took its place; so is one in a container, at a path
// of its own. Another user's process is ErrNotPermitted. A gone one is
// ErrNoProcess, as is one that has ended and waits for its parent to notice. A
// path over 4095 bytes, which Linux doesn't give, is an error of no such kind.
// A kernel thread, which runs no file, is that to root and ErrNotPermitted to
// anyone else.
//
// One ErrExeGone isn't final, nor is one ErrNoProcess: a live process can read
// so while it begins to run another program, and as the first while its program
// or a folder above it is being renamed. A caller acts on either only once two
// looks in a row, some time apart, say it. The second is its next look, not a
// call straight after the first, which can fall into the same exec or rename.
// A live process whose first thread has ended reads as gone at every look, for
// as long as its others run (hasEnded).
//
// It asks the file's volume about it, so it can block for as long as that is
// stalled, as a network mount can be, and can't be cancelled. A caller needs a
// time limit of its own, and must not ask about pid again while a call about it
// is still out.
func ProcExe(pid int) (string, error) {
	runs, err := readExe(pid)
	if err != nil {
		return "", err
	}
	return exeFrom(pid, runs)
}

// exe is one reading of a process's /proc link to the file it runs: its text,
// and the file itself, to which it leads wherever that is. The text gains
// " (deleted)" once that name is removed, which can also end a real name.
type exe struct {
	path string
	file fs.FileInfo
}

func readExe(pid int) (exe, error) {
	link := procPath(pid, "exe")
	path, err := os.Readlink(link)
	if errors.Is(err, syscall.ENAMETOOLONG) {
		return exe{}, fmt.Errorf("find the file process %d runs: its path is longer than Linux gives: %w", pid, err)
	}
	if err != nil {
		return exe{}, lookErr(pid, err)
	}
	file, err := os.Stat(link)
	if err != nil {
		return exe{}, lookErr(pid, err)
	}
	return exe{path: path, file: file}, nil
}

// exeFrom is ProcExe once runs was read. That the path doesn't lead to the file
// counts only if a second reading says the same: the text and the file of one
// can be of two programs, the second begun in between, and the process can have
// ended since.
func exeFrom(pid int, runs exe) (string, error) {
	for range exeLooks {
		there, err := os.Lstat(runs.path)
		// With " (deleted)" a name can be longer than any there can be.
		if err != nil && !nothingThere(err) && !errors.Is(err, syscall.ENAMETOOLONG) {
			return "", fmt.Errorf("find the file process %d runs: %w", pid, err)
		}
		if err == nil && os.SameFile(runs.file, there) {
			return runs.path, nil
		}
		again, err := readExe(pid)
		if err != nil {
			return "", err
		}
		if again.path == runs.path && os.SameFile(again.file, runs.file) {
			return "", fmt.Errorf("find the file process %d runs: %w", pid, ErrExeGone)
		}
		runs = again
	}
	return "", fmt.Errorf("find the file process %d runs: it ran another at each of %d looks", pid, exeLooks)
}
