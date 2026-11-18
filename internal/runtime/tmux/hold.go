package tmux

import (
	"slices"
	"strconv"
)

// Handing the board's terminal to an agent and back must not flash the
// terminal's main screen. Each way, one program leaves the alternate screen
// before the other enters it. In terminals with synchronized updates
// (DECSET 2026: iTerm2, Ghostty) the board begins an update before it
// leaves, and tmux's first frame (drawn in one, see syncFeature) ends it.
// Coming back, the board client's detach key begins an update before tmux
// lets go, and the board's redraw ends it. tmux has no command to write to
// a client's terminal, so the key runs a shell that writes to the client's
// tty; a write from the server itself could block it on a stalled terminal.
// A busy agent's frame can still end the hold early, showing the main
// screen for a millisecond or so. Other terminals detach without the hold,
// which nothing would end there.

const (
	// heldOption names, by pid, the tmux client whose detach key begins an
	// update first: the board's attn attach --board, which execs into the
	// client.
	heldOption = "@attn_held"
	// syncFeature is the terminal feature that has tmux draw each frame in
	// a synchronized update.
	syncFeature   = "sync"
	detachKeyName = `C-\`
	// beginUpdate writes the begin-synchronized-update sequence to the
	// pressing client's tty. Output is discarded, and a failure ends in
	// success, because tmux shows a shell command's output and a failed
	// status in the pane. The error goes before the redirect that may fail:
	// a tty this account can't open by its path (an ssh session's, where
	// sshd leaves it root's) is then only a detach without the hold.
	beginUpdate = `run-shell 'printf "\\033[?2026h" 2>/dev/null > #{q:client_tty} || true'`
)

// held returns the commands that make client pid's detach key begin a
// synchronized update before detaching from run id. The binding is set
// each time so a server started by an older attn has it too; other
// clients' detach key works as before.
func held(id string, pid int) []string {
	return slices.Concat(
		[]string{"bind-key", "-n", detachKeyName, "if-shell", "-F", "#{==:#{client_pid},#{" + heldOption + "}}", beginUpdate, `\;`, "detach-client", ";"},
		[]string{"set-option", "-t", paneTarget(id), heldOption, strconv.Itoa(pid)},
	)
}
