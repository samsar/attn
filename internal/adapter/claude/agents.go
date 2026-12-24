package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/textutil"
)

// ErrBadOutput: `claude agents --json` printed something other than a JSON
// array. The whole attempt fails, since nothing in it can be trusted.
var ErrBadOutput = errors.New("claude agents --json printed no JSON array")

// Caps on the strings taken from Claude, in runes.
const (
	maxTitleRunes  = 200
	maxDetailRunes = 120
	maxCwdRunes    = 1024
	maxIDRunes     = 64
)

// Entry is one session as `claude agents --json` reports it. Claude omits
// unset fields (never null), so a zero value means "not reported". Strings
// are cleaned when parsed, except RawCwd.
type Entry struct {
	PID        int    `json:"pid"`
	ID         string `json:"id"`
	Cwd        string `json:"cwd"`
	Kind       string `json:"kind"`
	SessionID  string `json:"sessionId"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	WaitingFor string `json:"waitingFor"`
	State      string `json:"state"`

	// RawCwd is the cwd exactly as Claude reported it, used only to find the
	// transcript directory Claude names after it. It is never shown.
	RawCwd string `json:"-"`
	// Needs is what a blocked background job that names no reason needs of
	// the user, from its state file (jobs.go), cleaned; "" when unknown. The
	// adapter fills it before mapping.
	Needs string `json:"-"`
}

// jobID is the shape of a background job id attn keys a run by.
var jobID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// parseEntries decodes the poll's output. The top level must be an array;
// an element that doesn't decode as an object is skipped and counted.
func parseEntries(out []byte) (entries []Entry, skipped int, err error) {
	var raw []json.RawMessage
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, 0, fmt.Errorf("%w: %w", ErrBadOutput, err)
	}
	for _, r := range raw {
		// null decodes into a struct without error, so objects are told apart by
		// their first byte; a RawMessage has no leading space.
		var e Entry
		if len(r) == 0 || r[0] != '{' || json.Unmarshal(r, &e) != nil {
			skipped++
			continue
		}
		entries = append(entries, e.cleaned())
	}
	return entries, skipped, nil
}

func (e Entry) cleaned() Entry {
	e.RawCwd = e.Cwd
	e.Cwd = textutil.Clean(e.Cwd, maxCwdRunes)
	e.ID = textutil.Clean(e.ID, maxIDRunes)
	e.Kind = textutil.Clean(e.Kind, maxIDRunes)
	e.SessionID = textutil.Clean(e.SessionID, maxIDRunes)
	e.Name = textutil.Clean(e.Name, maxTitleRunes)
	e.Status = textutil.Clean(e.Status, maxDetailRunes)
	e.WaitingFor = textutil.Clean(e.WaitingFor, maxDetailRunes)
	e.State = textutil.Clean(e.State, maxDetailRunes)
	return e
}

// shown reports whether attn shows sessions of e's kind: interactive and
// background. A kind Claude adds later is ignored until attn knows what it
// means.
func (e Entry) shown() bool {
	return e.Kind == model.KindInteractive || e.Kind == model.KindBackground
}

// errNoKey marks an entry attn can't key: no pid and no usable job id, or
// a pid whose process is gone.
var errNoKey = errors.New("entry has no usable key")

// runKey returns a stable key for e's run, and the kernel's info on its
// process. A background job is keyed by its id, which survives respawns;
// anything else by pid plus kernel start time, since pids get reused and
// Claude's startedAt lags the process start by a second or two. A dead process
// that its parent hasn't collected is gone, though Claude may list it still.
func runKey(e Entry, procInfo func(int) (platform.Proc, error)) (string, platform.Proc, error) {
	if e.Kind == model.KindBackground && jobID.MatchString(e.ID) {
		if e.PID <= 0 {
			return "bg:" + e.ID, platform.Proc{}, nil
		}
		p, err := living(e.PID, procInfo)
		if errors.Is(err, platform.ErrNoProcess) {
			return "bg:" + e.ID, platform.Proc{}, nil
		}
		return "bg:" + e.ID, p, err
	}
	if e.PID <= 0 {
		return "", platform.Proc{}, errNoKey
	}
	p, err := living(e.PID, procInfo)
	switch {
	case errors.Is(err, platform.ErrNoProcess):
		return "", platform.Proc{}, fmt.Errorf("%w: %w", errNoKey, err)
	case err != nil:
		return "", platform.Proc{}, err
	}
	return node.ProcessKey(e.PID, p.Start), p, nil
}

// living is procInfo of pid, ErrNoProcess for a dead process too.
func living(pid int, procInfo func(int) (platform.Proc, error)) (platform.Proc, error) {
	p, err := procInfo(pid)
	if err == nil && p.Dead {
		return platform.Proc{}, fmt.Errorf("pid %d has ended: %w", pid, platform.ErrNoProcess)
	}
	return p, err
}
