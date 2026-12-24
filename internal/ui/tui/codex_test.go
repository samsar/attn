package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

const codexThread = "01b00000-0000-7000-8000-000000000054"

// codexSession makes a a thread of Codex's server that attn can't tell the
// terminal of, in folder proj-1.
func codexSession(a *model.Agent) {
	a.Harness, a.SessionID, a.PID, a.Kind = model.HarnessCodex, codexThread, 0, model.KindInteractive
	a.Cwd, a.Folder, a.Job, a.TTY, a.Terminal = "/Users/test/projects/proj-1", "proj-1", "", "", ""
}

// codexStatus lists Codex as its daemon does.
func codexStatus(f *fixture) {
	f.Status.Harnesses = append(f.Status.Harnesses, model.HarnessStatus{ID: model.HarnessCodex, Name: "Codex",
		Capabilities: []string{"hooks", "versions", "served", "hosts_alone"}})
}

// Where attn can't tell which terminal shows a thread, Enter and its view say
// so, and name no command of another harness's.
func TestEnterOnACodexThreadNoTerminalIsKnownOf(t *testing.T) {
	f := backgroundFixture(t, codexSession)
	codexStatus(&f)
	m, _, term := enterModel(t, f, 120, 32)
	m = onAgent(t, m, nightlyID)
	a, _ := m.current()
	for form, want := range map[placeForm]string{noPlace: "", shortPlace: "terminal ?", longPlace: "terminal unknown"} {
		if got := ansi.Strip(m.place(a, form)); got != want {
			t.Errorf("its card says %q, want %q", got, want)
		}
	}
	placed := a
	placed.TTY = "/dev/ttys001"
	if got := m.place(placed, longPlace); got != "" {
		t.Errorf("one whose terminal is known says %q", got)
	}
	if got := m.enterHint(a); got != "where is it" {
		t.Errorf("Enter's hint %q", got)
	}
	m, cmd := pressCmd(t, m, "enter")
	if cmd != nil {
		m = runAll(t, m, cmd)
	}
	want := "attn can't tell which terminal shows “nightly import”, which Codex's server runs: it's in proj-1"
	if got := toastTexts(m); !slices.Equal(got, []string{want}) || len(term.refs) != 0 {
		t.Errorf("toasts %q, the terminal asked %+v\nwant %q", got, term.refs, want)
	}
	if got := ansi.Strip(strings.Join(m.where(a, 120), "\n")); !strings.Contains(got, "attn can't tell") {
		t.Errorf("its view says:\n%s", got)
	}
	for _, line := range append(m.needsYou(a, 160), m.session(160)...) {
		if s := ansi.Strip(line); strings.Contains(s, "claude") || strings.Contains(s, "opencode") || strings.Contains(s, "/clear") {
			t.Errorf("another harness's words: %q", s)
		}
	}
}

func TestPickUpACodexAgent(t *testing.T) {
	f := cardFixture(t)
	codexStatus(&f)
	ended := &f.Board.Columns[0].Rows[2]
	codexSession(ended)
	ended.Activity, ended.Because = model.ActivityEnded, model.BecauseExited
	ended.Actions = slices.DeleteFunc(slices.Clone(ended.Actions), func(s string) bool { return s == model.ActionResume })
	m := press(t, boardModel(t, f, 120, 32), "j", "j", "u")
	if m.pickUp == nil || m.pickUp.ID != ended.ID {
		t.Fatalf("u: %+v", m.pickUp)
	}
	if got := pickUpText(*m.pickUp, m.harnessWord(*m.pickUp), testNow); got != "Its process has ended. attn can't start Codex here: run this in a terminal, and the same agent goes on as its conversation resumes." {
		t.Errorf("text %q", got)
	}
	if got := ansi.Strip(m.pickUpBox(*m.pickUp)); !strings.Contains(got, "codex resume "+codexThread) {
		t.Errorf("the panel:\n%s", got)
	}
	if lines := m.needsYou(*ended, 160); !strings.Contains(ansi.Strip(lines[len(lines)-1]), "resume it in its folder (codex resume)") {
		t.Errorf("the needs-you line %q", ansi.Strip(lines[len(lines)-1]))
	}
}

// A Codex that runs its own threads has a process; a thread of its server's
// is read in that server, and in its TUI where attn can tell which it is.
func TestACodexAgentsProcesses(t *testing.T) {
	f := cardFixture(t)
	codexStatus(&f)
	m := boardModel(t, f, 120, 32)
	thread := f.Board.Columns[0].Rows[2]
	codexSession(&thread)
	own := thread
	own.PID = 901
	server := &model.Process{PID: 801, StartedAt: testNow.Add(-time.Hour), ReadAt: testNow}
	tui := model.Process{PID: 901, StartedAt: testNow.Add(-time.Hour), ReadAt: testNow, Shows: 1, Server: server}
	for _, tt := range []struct {
		name string
		a    model.Agent
		p    *model.Process
		gone bool
		want []string
	}{
		{"its terminal unknown", thread, &model.Process{Server: server}, false, []string{"its TUI", "– (attn can't tell which shows it)", "shared by every Codex session"}},
		{"placed", thread, &tui, false, []string{"pid 901", "shows 1 session", "shared by every Codex session"}},
		{"its server gone", thread, nil, true, []string{"none: Codex's server, which runs it, isn't there now"}},
		{"its own process", own, &model.Process{PID: 901, StartedAt: testNow.Add(-time.Hour), ReadAt: testNow}, false, []string{"901"}},
		{"which ended", own, nil, true, []string{"none: its process has ended"}},
	} {
		m.open.process, m.open.gone = tt.p, tt.gone
		got := ansi.Strip(strings.Join(m.processLines(tt.a, 160), "\n"))
		for _, want := range tt.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s: no %q in\n%s", tt.name, want, got)
			}
		}
	}
	if got := startsNext(own); got != "/new, a resume or a fork" {
		t.Errorf("its next conversation: %q", got)
	}
}

// Nothing offers to start a Codex: attn only watches it.
func TestNothingOffersToStartCodex(t *testing.T) {
	f := cardFixture(t)
	codexStatus(&f)
	m := boardModel(t, f, 120, 32)
	if got := m.startHarnesses(model.HostLocal); slices.Contains(got, model.HarnessCodex) || !slices.Contains(got, model.HarnessClaude) {
		t.Errorf("the picker offers %q", got)
	}
	for _, row := range paletteRows(press(t, m, ":")) {
		if strings.Contains(row, "odex") {
			t.Errorf("the palette offers %q", row)
		}
	}
}
