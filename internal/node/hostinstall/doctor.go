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

// doctorWait bounds a host's doctor: its login shell (5 s), each harness
// beside the others (15 s), each tmux's version and git's.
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

// Topics are the topics a host's doctor's findings may have without being
// asked for more, in the order it says them. A harness it was asked of beside
// Claude and OpenCode comes after them, its id the topic.
var Topics = []string{"system", "machine", "shell", "tmux", "claude", "hooks", "git", "disk", "node", "opencode"}

// Finding is one of a host's doctor's findings: its verdict (VerdictPass,
// VerdictWarn or VerdictFail), its topic (one of Topics, or a harness's id),
// and its words.
type Finding = model.Finding

// Diagnosis is attn node doctor --json's answer.
type Diagnosis struct {
	Findings []Finding `json:"findings"`
}

// doctorScript runs attn node doctor --json in ~/.attn, by its current
// build, with its arguments: the host its fixes name, and the harnesses to
// speak of beside those it always does.
const doctorScript = `ATTN_HOME=$HOME/.attn
export ATTN_HOME
exec "$ATTN_HOME/bin/attn" node doctor --json "$@"`

// usageExit is attn's exit status for arguments it doesn't take.
const usageExit = 2

// Doctor runs attn node doctor there, which says what the host has for
// agents, and for those of the harnesses with names too, and reads its answer
// strictly: known verdicts and topics, each finding's words cleaned and cut
// short. An attn there that doesn't know one of with, or takes no such
// question, still says the rest; a finding of that harness's then says so.
func (h *Host) Doctor(ctx context.Context, with []string) (Diagnosis, error) {
	d, err := h.doctor(ctx, with)
	if exit, ok := errors.AsType[*sshconn.ExitError](err); ok && exit.Code == usageExit && len(with) > 0 {
		d, err = h.doctor(ctx, nil)
	}
	if err != nil {
		return Diagnosis{}, err
	}
	for _, id := range with {
		if !slices.ContainsFunc(d.Findings, func(f Finding) bool { return f.Topic == id }) {
			d.Findings = append(d.Findings, Finding{Verdict: VerdictWarn, Topic: id,
				Text: KnowsNothingOf(h.Name, id)})
		}
	}
	return d, nil
}

// KnowsNothingOf says that the attn on host is a build that doesn't know
// harness, and what updates it.
func KnowsNothingOf(host, harness string) string {
	return "attn there is another build, which knows nothing of " + model.HarnessWord(harness) + ": attn host add " + host + " again puts this machine's there"
}

// doctor asks attn node doctor there once.
func (h *Host) doctor(ctx context.Context, with []string) (Diagnosis, error) {
	args := append(make([]string, 0, 2+2*len(with)), "--host", h.Name)
	for _, id := range with {
		args = append(args, "--with", id)
	}
	out, err := h.Conn.Exec(ctx, sshconn.Call{Script: doctorScript, Args: args, Timeout: doctorWait})
	if err != nil {
		return Diagnosis{}, err
	}
	return readDiagnosis(out, with)
}

// readDiagnosis reads attn node doctor --json's answer strictly, as one asked
// of the harnesses with names.
func readDiagnosis(out []byte, with []string) (Diagnosis, error) {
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
		case !slices.Contains(Topics, f.Topic) && !slices.Contains(with, f.Topic):
			return Diagnosis{}, fmt.Errorf("%w: attn node doctor's topic %q", errAnswer, clean(f.Topic))
		case f.Text == "":
			return Diagnosis{}, errors.Join(errAnswer, fmt.Errorf("attn node doctor says nothing of %s", f.Topic))
		}
		d.Findings[i].Text = textutil.Clean(f.Text, maxFindingRunes)
	}
	return d, nil
}
