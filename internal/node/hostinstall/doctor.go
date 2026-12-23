package hostinstall

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/sshconn"
	"github.com/samsar/attn/internal/textutil"
)

// doctorWait bounds a host's doctor: its login shell (5 s), claude auth
// status (10 s) with OpenCode beside it (15 s), each tmux's version and git's.
const doctorWait = 30 * time.Second

// Bounds on what attn reads of a host's doctor: findings, and each one's
// words.
const (
	maxFindings     = 32
	maxFindingRunes = 300
)

// Verdicts of a host's doctor's findings, as every doctor of attn's says
// them.
const (
	VerdictPass = model.VerdictPass
	VerdictWarn = model.VerdictWarn
	VerdictFail = model.VerdictFail
)

// Topics are the topics a host's doctor's findings may have, in the order
// it says them.
var Topics = []string{"system", "machine", "shell", "tmux", "claude", "hooks", "git", "disk", "node", "opencode"}

// Finding is one of a host's doctor's findings: its verdict (VerdictPass,
// VerdictWarn or VerdictFail), its topic (one of Topics), and its words.
type Finding = model.Finding

// Diagnosis is attn node doctor --json's answer.
type Diagnosis struct {
	Findings []Finding `json:"findings"`
}

// doctorScript runs attn node doctor --json in ~/.attn, by its current
// build, its fixes naming the host as $1.
const doctorScript = `ATTN_HOME=$HOME/.attn
export ATTN_HOME
exec "$ATTN_HOME/bin/attn" node doctor --json --host "$1"`

// Doctor runs attn node doctor there, which says what the host has for
// agents, and reads its answer strictly: known verdicts and topics, each
// finding's words cleaned and cut short.
func (h *Host) Doctor(ctx context.Context) (Diagnosis, error) {
	out, err := h.Conn.Exec(ctx, sshconn.Call{Script: doctorScript, Args: []string{h.Name}, Timeout: doctorWait})
	if err != nil {
		return Diagnosis{}, err
	}
	return readDiagnosis(out)
}

// readDiagnosis reads attn node doctor --json's answer strictly.
func readDiagnosis(out []byte) (Diagnosis, error) {
	var d Diagnosis
	if err := strictJSON(out, &d); err != nil {
		return Diagnosis{}, fmt.Errorf("%w: attn node doctor says: %w", errAnswer, err)
	}
	if len(d.Findings) > maxFindings {
		return Diagnosis{}, fmt.Errorf("%w: attn node doctor says %d things", errAnswer, len(d.Findings))
	}
	for i, f := range d.Findings {
		switch {
		case f.Verdict != VerdictPass && f.Verdict != VerdictWarn && f.Verdict != VerdictFail:
			return Diagnosis{}, fmt.Errorf("%w: attn node doctor's verdict %q", errAnswer, clean(f.Verdict))
		case !slices.Contains(Topics, f.Topic):
			return Diagnosis{}, fmt.Errorf("%w: attn node doctor's topic %q", errAnswer, clean(f.Topic))
		case f.Text == "":
			return Diagnosis{}, errors.Join(errAnswer, fmt.Errorf("attn node doctor says nothing of %s", f.Topic))
		}
		d.Findings[i].Text = textutil.Clean(f.Text, maxFindingRunes)
	}
	return d, nil
}
