package model

import (
	"fmt"
	"strconv"
)

// NotExited is what attn knows of an agent's process that it ended as you
// archived the agent and that hasn't exited in the time it had, or that it
// can't tell has. Every client words it from here.
type NotExited struct {
	// PID is the harness's own process, on the agent's host, for EndIt; zero
	// where attn can't be sure which that is. attn ends nothing by it.
	PID int `json:"pid,omitempty"`
	// Unsure is why attn can't tell whether it has exited; empty where it can.
	Unsure Unsure `json:"unsure,omitempty"`
}

// Unsure is why attn can't tell whether a process it ended has exited, and so
// what it waits for.
type Unsure string

const (
	// UnsureHost: its host isn't answering.
	UnsureHost Unsure = "host_not_answering"
	// UnsureHarness: attn can't see the sessions of its harness there.
	UnsureHarness Unsure = "harness_not_seen"
	// UnsureProcess: attn's look at the process itself failed.
	UnsureProcess Unsure = "process_not_seen"
)

// EndIt is the command that ends process pid for good. It is kill -9, since
// attn's hangup has already begun the one shutdown a harness runs, which any
// gentler signal would only ask for again.
func EndIt(pid int) string { return "kill -9 " + strconv.Itoa(pid) }

// on ends a sentence on something done where a runs: " on box", or "" on this
// Mac.
func (a Agent) on() string {
	if a.Remote() {
		return " on " + a.Host
	}
	return ""
}

// unsure says what keeps attn from telling whether a's process has exited, and
// what it waits for.
func (a Agent) unsure(why Unsure) string {
	switch why {
	case UnsureHost:
		return a.Host + " isn't answering"
	case UnsureProcess:
		return "attn can't look at its process" + a.on() + " now"
	case UnsureHarness:
	}
	return "attn can't see " + HarnessWord(a.Harness) + a.on() + " now"
}

// NotExitedNews tells you that a's process, which attn ended, hasn't exited,
// and how to end it where attn knows which it is.
func (a Agent) NotExitedNews(n NotExited) string {
	return "its " + HarnessWord(a.Harness) + " hasn't exited" + a.endIt(n)
}

// NotExitedRefusal says why resume refuses a, whose process attn ended: that
// would put two on its conversation. It says how to end that process, or what
// attn waits for.
func (a Agent) NotExitedRefusal(n NotExited) string {
	ended := fmt.Sprintf("attn ended its %s as you archived it, ", HarnessWord(a.Harness))
	switch {
	case n.Unsure == UnsureHost:
		return ended + "and can't tell whether it has exited: " + a.unsure(n.Unsure) + "; resume it once it does"
	case n.Unsure != "":
		return ended + "and can't tell whether it has exited: " + a.unsure(n.Unsure) + "; resume it once it can"
	}
	return ended + "but it hasn't exited" + a.endIt(n)
}

// endIt ends a sentence saying that a's process hasn't exited with how to end
// it, or, where attn can't be sure which it is, with that.
func (a Agent) endIt(n NotExited) string {
	if n.PID == 0 {
		return "; attn can't tell which process is its own, so resume it once it has"
	}
	return "; to end it, run this in a terminal" + a.on() + ": " + EndIt(n.PID)
}

// NotExitedLeft is n beside how a left the board, in a few words.
func (a Agent) NotExitedLeft(n NotExited) string {
	its := "its " + HarnessWord(a.Harness)
	switch {
	case n.Unsure != "":
		return its + " may still run: " + a.unsure(n.Unsure)
	case n.PID == 0:
		return its + " hasn't exited"
	}
	return its + " hasn't exited: " + EndIt(n.PID) + a.on()
}
