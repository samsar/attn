package platform

import (
	"fmt"
	"io"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// A private helper keeps its /proc from its own user, as ssh-agent does and as a
// setuid program's is kept. The kernel then refuses it as it refuses another
// user's, wherever the test runs but as root.
//
// The first thread of a headless one has ended, while its others run on. It has to
// be ended here: only an init is sure to run on it.
func init() {
	helperSetup["private"] = func() error { return unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0) }
	if os.Getenv("ATTN_TEST_HELPER") != "headless" {
		return
	}
	go func() {
		if err := headless(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}()
	_, _, errno := unix.Syscall(unix.SYS_EXIT, 0, 0, 0) // this thread alone, not the process
	fmt.Fprintln(os.Stderr, "the first thread runs on:", errno)
	os.Exit(1)
}

// headless is what a headless helper does, from its first thread's end on.
func headless() error {
	for {
		ended, err := hasEnded(os.Getpid())
		if err != nil {
			return err
		}
		if ended {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := os.Stdout.WriteString(helperReady); err != nil {
		return err
	}
	_, err := io.Copy(os.Stdout, os.Stdin)
	return err
}
