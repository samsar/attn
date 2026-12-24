package codex

import (
	"slices"
	"strings"
	"testing"
)

func signalsOf(reports []ProgramStatus) []string {
	out := make([]string, 0, len(reports))
	for _, r := range reports {
		out = append(out, said(r.Signal()))
	}
	return out
}

const (
	saidBusy     = "running busy"
	saidDone     = "needs_you turn_done turn done"
	saidApproval = "needs_you approval permission prompt follow-up"
	saidQuestion = "needs_you question question follow-up"
)

// The recorded reports, read whole and cut anywhere.
func TestRecordedProgramStatus(t *testing.T) {
	turn := []string{saidBusy, saidDone, saidDone}
	for name, want := range map[string][]string{
		"approval":            {saidBusy, saidApproval, saidBusy, saidDone},
		"error":               {saidDone, saidBusy, "needs_you error error", saidDone, "exit"},
		"interrupted":         {saidDone, saidBusy, saidDone, "exit"},
		"turn-done":           slices.Concat([]string{saidDone}, turn, turn, []string{"exit"}),
		"question-compaction": slices.Concat([]string{saidDone}, turn, []string{saidBusy, saidQuestion}, turn, turn, []string{"exit"}),
		"startup": slices.Concat([]string{"needs_you dialog trust the folder", "", "needs_you dialog review the hooks", "", saidDone}, turn, turn, turn,
			[]string{saidBusy, saidApproval, saidBusy, saidDone}),
	} {
		raw := []byte("\x1b[?1049hhello\x1b]0;a title\x07" + fixture(t, "osc7501-0.180.0/"+name+".raw") + "\x1b[0m")
		for _, size := range []int{len(raw), 1, 7, 64} {
			var r StatusReader
			var got []string
			for chunk := range slices.Chunk(raw, size) {
				got = append(got, signalsOf(r.Read(chunk))...)
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s, %d bytes at a time: %q, want %q", name, size, got, want)
			}
		}
	}
}

func TestStatusReaderPassesOverTheRest(t *testing.T) {
	const report = "\x1b]7501;state=working:app=codex\x07"
	for name, output := range map[string]string{
		"another program's":      "\x1b]7501;state=blocked:app=other\x07" + report,
		"another program's word": "\x1b]7501;state=working\x07" + report,
		"another sequence":       "\x1b]7502;state=blocked:app=codex\x07" + report,
		"one never ended":        "\x1b]7501;state=blocked:app=codex" + strings.Repeat("x", 2*maxReport) + report,
		"one cut by the next":    "\x1b]7501;state=blocked:app=co" + report,
	} {
		var r StatusReader
		if got := signalsOf(r.Read([]byte(output))); !slices.Equal(got, []string{saidBusy}) {
			t.Errorf("%s: %q", name, got)
		}
	}
	var r StatusReader
	for range 100 {
		r.Read([]byte("\x1b]7501;" + strings.Repeat("x", 100)))
	}
	r.Read([]byte(strings.Repeat("y", 100*maxReport)))
	if len(r.held) > maxReport+len(reportStart) {
		t.Errorf("%d bytes held", len(r.held))
	}
}

func TestProgramStatusOfOtherStates(t *testing.T) {
	for state, want := range map[ProgramStatus]string{
		{State: "blocked", Kind: "auth"}: "needs_you dialog waiting for you follow-up",
		{State: "blocked"}:               "needs_you dialog waiting for you follow-up",
		{State: "dreaming"}:              "",
	} {
		if got := said(state.Signal()); got != want {
			t.Errorf("%+v: %q, want %q", state, got, want)
		}
	}
}
