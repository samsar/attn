package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"

	"github.com/samsar/attn/internal/textutil"
)

// What a background job needs of the user lives in its state file,
// <config>/jobs/<id>/state.json (Claude Code 2.1.304): `needs`, while its
// `tempo` is blocked. `claude agents --json` lists the job blocked whenever
// the tempo is, but says what it waits on (waitingFor) only while a dialog
// is up. Otherwise only the state says: Claude's last words read as a
// question or request, an API error, new project MCP servers to approve,
// or a handed-over session not yet sent a prompt. The state also holds the
// job's environment, so only needs and tempo are decoded, only needs is
// kept, and none of it is logged.

const (
	maxJobStateBytes = 64 << 10
	// tempoBlocked is a job's tempo while it waits on the user.
	tempoBlocked = "blocked"
)

var (
	errJobStateTooLarge  = errors.New("job state too large")
	errJobStateMalformed = errors.New("job state malformed")
)

type jobState struct {
	Needs string `json:"needs"`
	Tempo string `json:"tempo"`
}

// jobNeeds is a cached read of a job's needs: the file as it was then, and
// needs ("" when unknown).
type jobNeeds struct {
	// stamp is the file as needs was read from it; zero makes the next poll
	// reread it.
	stamp fileStamp
	needs string
}

// needs returns what blocked job id needs of the user per its state file,
// cleaned; "" when unknown (missing, unreadable, partial, too large or no
// longer blocked). The file is reread only when it changes, and a failed
// read is retried next poll; next collects the reads. Callers hold mu.
func (a *Adapter) needs(id string, next map[string]jobNeeds) string {
	if !jobID.MatchString(id) {
		return ""
	}
	path := filepath.Join(a.cfg.ConfigDir, "jobs", id, "state.json")
	j, err := readJobNeeds(path, a.jobs[id])
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return ""
	case err != nil:
		a.cfg.Log.Debug("job state unreadable", "job", id, ErrAttr(err))
	}
	next[id] = j
	return j.needs
}

// readJobNeeds reads what the job state at path says the job needs, or
// returns last while the file hasn't changed.
func readJobNeeds(path string, last jobNeeds) (jobNeeds, error) {
	f, err := openRegular(path)
	if err != nil {
		return jobNeeds{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return jobNeeds{}, err
	}
	stamp := stampOf(info)
	if stamp == last.stamp {
		return last, nil
	}
	b, err := io.ReadAll(io.LimitReader(f, maxJobStateBytes+1))
	switch {
	case err != nil:
		return jobNeeds{}, fmt.Errorf("read job state: %w", err)
	case len(b) > maxJobStateBytes:
		return jobNeeds{}, errJobStateTooLarge
	}
	// Decoder errors can quote the file, which holds the job's environment, so
	// none is passed on.
	var st jobState
	err = json.Unmarshal(b, &st)
	if _, mistyped := errors.AsType[*json.UnmarshalTypeError](err); err != nil && !mistyped {
		return jobNeeds{}, errJobStateMalformed
	}
	j := jobNeeds{stamp: stamp}
	// Any other tempo means the job moved on since it was listed.
	if st.Tempo == "" || st.Tempo == tempoBlocked {
		j.needs = textutil.Clean(st.Needs, maxDetailRunes)
	}
	return j, nil
}
