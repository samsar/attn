package terminal

import (
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"syscall"
)

// How what the board lent its terminal to ended, in words.

// sshFailed is the status ssh exits with for a failure of its own, rather
// than that of what it ran.
const sshFailed = 255

// interrupted is the status of a command left with ctrl+c: a shell's for
// SIGINT, and attn's own.
const interrupted = 130

// exitOf is the status err says a command exited with; -1 for one that a
// signal ended, or that never ran.
func exitOf(err error) int {
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return exit.ExitCode()
	}
	return -1
}

// signalOf is the signal that ended the command err is of, if one did.
func signalOf(err error) (syscall.Signal, bool) {
	exit, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		return 0, false
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	return status.Signal(), ok && status.Signaled()
}

// left reports whether err is how a sign-in or a login ends that you left
// with ctrl+c, or at its prompt: one that failed otherwise exits with another
// status, or says why.
func left(err error) bool {
	sig, signaled := signalOf(err)
	code := exitOf(err)
	return signaled && sig == syscall.SIGINT || code == 1 || code == interrupted
}

// ended says how a command that said nothing of why ended with err.
func ended(err error) string {
	if sig, ok := signalOf(err); ok {
		return fmt.Sprintf("it was ended by a signal (%s)", sig)
	}
	if code := exitOf(err); code >= 0 {
		return fmt.Sprintf("it ended with exit status %d", code)
	}
	return "it didn't start: " + err.Error()
}

// sshReasons are why ssh fails, by a word of its own last line.
var sshReasons = []struct {
	said *regexp.Regexp
	why  string // of a host, %s
}{
	{regexp.MustCompile(`(?i)host key|identification has changed`), "ssh won't take %s's host key, new to it or changed"},
	{regexp.MustCompile(`(?i)too many authentication failures`),
		"ssh offers %[1]s more keys than it allows: set IdentitiesOnly yes for it in your ssh config, or attn host login %[1]s --no-keys asks you"},
	{regexp.MustCompile(`(?i)permission denied`), "ssh can't log in to %[1]s by itself: attn host login %[1]s asks you"},
	{regexp.MustCompile(`(?i)could not resolve`), "ssh couldn't reach %s: no such address"},
	{regexp.MustCompile(`(?i)connection refused`), "ssh couldn't reach %s: the connection was refused"},
	{regexp.MustCompile(`(?i)no route to host|network is (unreachable|down)|host is down`), "ssh couldn't reach %s: no way there from this network"},
	{regexp.MustCompile(`(?i)timed out`), "ssh couldn't reach %s: it didn't answer in time"},
	{regexp.MustCompile(`(?i)timeout, server|broken pipe|closed|reset|disconnect`), "ssh lost its connection to %s"},
}

// sshWhy is why ssh to host failed, said its last line. It names the host as
// attn does, and repeats nothing ssh said: ssh names the host by its
// destination, or the address that stands for, and a provider's machine's
// is never shown, as it may hold a credential.
func sshWhy(host, said string) string {
	for _, r := range sshReasons {
		if r.said.MatchString(said) {
			return fmt.Sprintf(r.why, host)
		}
	}
	return fmt.Sprintf("ssh to %s failed: attn doctor --host %s looks into it", host, host)
}
