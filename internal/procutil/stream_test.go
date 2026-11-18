package procutil

import (
	"bufio"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A command is the stream: its stdin comes back on its stdout. Closing
// the stream kills it and its whole group; a command Close killed gives
// no reason for ending.
func TestStream(t *testing.T) {
	s, err := StartStream([]string{"/bin/sh", "-c", "sleep 60 & echo $!; exec cat"}, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewReader(s)
	line, err := lines.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	child, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("the child's pid: %q", line)
	}
	if _, err := io.WriteString(s, "ping\n"); err != nil {
		t.Fatal(err)
	}
	if echo, err := lines.ReadString('\n'); err != nil || echo != "ping\n" {
		t.Errorf("echoed %q, %v", echo, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if why := s.EndedBecause(); why != nil {
		t.Errorf("a command Close killed ended because %v", why)
	}
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(child, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("the command's child %d outlived the stream", child)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A command exiting by itself ends the stream, explained by its exit
// status and last stderr lines, or by its status alone when silent. The
// stream is closed as its end is read, as a session does, possibly before
// Wait reports the exit, or before the command exits at all; its status
// still shows it exited by itself.
func TestStreamEndedBecause(t *testing.T) {
	for _, c := range []struct {
		script, want string
		code         int
	}{
		{"echo starting >&2; echo 'Error response from daemon: container attn-box is not running' >&2; exit 1",
			"sh exited (exit status 1): starting · Error response from daemon: container attn-box is not running", 1},
		{"echo nope >&2; exit 3", "sh exited (exit status 3): nope", 3},
		{"exit 3", "sh exited: exit status 3", 3},
		{"echo 'attn: no route' >&2", "sh said: attn: no route", 0},
		// ssh closes its stdout as the remote command ends, and exits with
		// its status a moment later.
		{"exec 1>&-; sleep 0.3; echo 'attn: not found' >&2; exit 127", "sh exited (exit status 127): attn: not found", 127},
	} {
		s, err := StartStream([]string{"/bin/sh", "-c", c.script}, os.Environ())
		if err != nil {
			t.Fatal(err)
		}
		if b, err := io.ReadAll(s); err != nil || len(b) != 0 {
			t.Errorf("%s: read %q, %v", c.script, b, err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		why := s.EndedBecause()
		if why == nil || why.Error() != c.want {
			t.Errorf("%s: ended because %v, want %q", c.script, why, c.want)
		}
		if e, ok := errors.AsType[*Ended](why); !ok || e.Code != c.code {
			t.Errorf("%s: ended %+v, want exit code %d", c.script, why, c.code)
		}
	}
	if _, err := StartStream([]string{"/no/such/command"}, os.Environ()); err == nil || !strings.Contains(err.Error(), "run /no/such/command") {
		t.Errorf("a command that isn't there: %v", err)
	}
}
