package mcpserver

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/version"
)

// The doctor tool: what attn doctor finds as the daemon runs it (GET
// /v1/doctor), or a host as the daemon holds it (GET /v1/hosts), asking the
// host nothing. Every string reads the person's home as ~, and holds no
// host's ssh destination or home, nor an address ssh's own words name.

// maxDoctorAnswer bounds the doctor tool's structured content.
const maxDoctorAnswer = 12_000

const doctorDescription = "What attn doctor finds, as the attn daemon ran it at most 10 s before: attn on PATH, Claude's hooks, the harnesses, claude and whether it is signed in, OpenCode where it is on, the daemon and the hook events reaching it, config.yaml, tmux and attn's tmux server, the chief of staff (running, off, or why it can't start, and its shift change), its errands (off, on or paused, and why) and each host, each finding with its verdict (pass, warn or fail), its topic and its words, which say how to fix what isn't right. With host, that host as attn holds it: its connection and why, its node's build and how it is kept, its tmux, each harness's version, sign-in and hooks, an upgrade, and the last gap in its log. Use it to say why something didn't happen or isn't working. It changes nothing."

type doctorIn struct {
	Host string `json:"host,omitempty" jsonschema:"a host's name in config.yaml, for that host as attn holds it; this Mac's findings unless given"`
}

func (doctorIn) constrain(s *jsonschema.Schema) {
	s.Properties["host"].MinLength, s.Properties["host"].MaxLength = new(1), new(32)
}

type doctorOut struct {
	Host     string       `json:"host,omitempty" jsonschema:"the host asked for"`
	Findings []findingOut `json:"findings" jsonschema:"in the order attn doctor says them"`
	RanAt    time.Time    `json:"ran_at,omitzero" jsonschema:"when the daemon ran attn doctor; absent for a host, which is what the daemon holds now"`
	More     int          `json:"more,omitempty" jsonschema:"findings left out to fit"`
	Note     string       `json:"note" jsonschema:"where the findings come from, and what else checks"`
}

type findingOut struct {
	Verdict string `json:"verdict" jsonschema:"pass; warn: attn works, with less than it could; fail: something attn needs is broken"`
	Topic   string `json:"topic"`
	Text    string `json:"text"`
}

// macNote ends the doctor tool's answer for this Mac.
const macNote = "Run by the attn daemon, in its environment: attn doctor in a terminal like this session's also checks that terminal's PATH; a host's own checks (its login shell, tmux, Claude, git, disk) are attn doctor --host <name>, over ssh."

// hostNotes end a host's answer by its kind, saying what attn doctor
// --host does for it: for an ssh host, it runs attn node doctor there over
// attn's connection; an exec host it has no such connection to, so its
// own checks are attn node doctor, run there. hostNote ends any other
// kind's, saying only what attn doctor --host does for every host.
var hostNotes = map[model.HostKind]string{
	model.HostKindSSH:  "What the attn daemon holds of the host, asking it nothing: attn doctor --host %s also runs the host's own checks there (its login shell, tmux, Claude, git, disk), over ssh.",
	model.HostKindExec: "What the attn daemon holds of the host, asking it nothing. Its own checks (its login shell, tmux, Claude, git, disk) are attn node doctor, run in its home where its node runs: for an exec host, attn doctor --host %s runs none there.",
}

const hostNote = "What the attn daemon holds of the host, asking it nothing: attn doctor --host %s says how this Mac reaches it."

func (t tools) doctor(ctx context.Context, in doctorIn) (string, doctorOut, error) {
	held, err := t.r.Hosts(ctx)
	if err != nil {
		return "", doctorOut{}, err
	}
	s := scrubber{home: t.home, hosts: held.Hosts}
	var out doctorOut
	if in.Host != "" {
		if out, err = hostFindings(held.Hosts, in.Host); err != nil {
			return "", doctorOut{}, err
		}
	} else {
		d, err := t.r.Doctor(ctx)
		if err != nil {
			return "", doctorOut{}, err
		}
		out = doctorOut{RanAt: d.RanAt, Note: macNote, Findings: make([]findingOut, 0, len(d.Findings))}
		for _, f := range d.Findings {
			out.Findings = append(out.Findings, findingOut{Verdict: f.Verdict, Topic: f.Topic, Text: f.Text})
		}
	}
	for i, f := range out.Findings {
		out.Findings[i] = findingOut{Verdict: clean(f.Verdict), Topic: clean(f.Topic), Text: s.scrub(f.Text)}
	}
	if err := fit(&out, maxDoctorAnswer, out.drop); err != nil {
		return "", doctorOut{}, err
	}
	return t.doctorText(out), out, nil
}

// hostFindings is host name as attn doctor --host says it on this Mac, from
// what the daemon holds of it, without its ssh destination or home.
func hostFindings(hosts []model.Host, name string) (doctorOut, error) {
	i := slices.IndexFunc(hosts, func(h model.Host) bool { return h.Name == name && h.Kind != model.HostKindLocal })
	if i < 0 {
		return doctorOut{}, noHost(hosts, name)
	}
	h := hosts[i]
	h.SSH, h.Home = "", ""
	var found []model.Finding
	found = append(found, h.ReachFindings(version.Version, version.Commit)...)
	if h.Tmux != nil {
		verdict := model.VerdictPass
		if !h.Tmux.Starts {
			verdict = model.VerdictWarn
		}
		found = append(found, model.Finding{Verdict: verdict, Topic: "tmux", Text: h.Tmux.Words()})
	}
	for _, hh := range h.Harnesses {
		found = append(found, harnessFinding(h, hh))
	}
	if u := h.Upgrade; u != nil {
		text := "upgrading attn there to " + u.To + ": " + u.Step
		if u.Failed != "" {
			text = "upgrading attn there to " + u.To + " failed (" + u.Step + "): " + u.Failed + "; attn tries again 10 minutes later"
		}
		found = append(found, model.Finding{Verdict: model.VerdictWarn, Topic: "upgrade", Text: text})
	}
	note, ok := hostNotes[h.Kind]
	if !ok {
		note = hostNote
	}
	out := doctorOut{Host: clean(name), Note: fmt.Sprintf(note, clean(name)), Findings: make([]findingOut, 0, len(found))}
	for _, f := range found {
		out.Findings = append(out.Findings, findingOut{Verdict: f.Verdict, Topic: f.Topic, Text: f.Text})
	}
	return out, nil
}

// harnessFinding is a host's harness: its version and sign-in, and whether
// attn's hooks run there; signed out fails, no hooks warns.
func harnessFinding(h model.Host, hh model.HostHarness) model.Finding {
	text, verdict := hh.Words(h.Name), model.VerdictPass
	switch {
	case hh.Hooks:
		text += " · attn's hooks there"
	case h.Kind == model.HostKindExec:
		text, verdict = text+" · attn's hooks not there: attn install hooks, run there in its node's home, puts them there", model.VerdictWarn
	default:
		text, verdict = text+" · attn's hooks not there: attn host add "+h.Name+" --hooks puts them there", model.VerdictWarn
	}
	if hh.SignedIn != nil && !*hh.SignedIn {
		verdict = model.VerdictFail
	}
	return model.Finding{Verdict: verdict, Topic: hh.ID, Text: text}
}

// noHost is the error for a host attn doesn't hold, naming those it does.
func noHost(hosts []model.Host, name string) error {
	if name == model.HostLocal {
		return fmt.Errorf("%s is this Mac: doctor with no host gives its findings", model.HostLocal)
	}
	var names []string
	for _, h := range hosts {
		if h.Kind != model.HostKindLocal {
			names = append(names, clean(h.Name))
		}
	}
	if len(names) == 0 {
		return fmt.Errorf("attn holds no host %s, nor any other: config.yaml names none", clean(name))
	}
	return fmt.Errorf("attn holds no host %s; it holds %s", clean(name), strings.Join(names, ", "))
}

// drop leaves out the last finding, counting it in more; false once none is
// left.
func (d *doctorOut) drop() bool {
	if len(d.Findings) == 0 {
		return false
	}
	d.Findings, d.More = d.Findings[:len(d.Findings)-1], d.More+1
	return true
}

// glyphs are the verdicts as attn doctor prints them.
var glyphs = map[string]string{model.VerdictPass: "✓", model.VerdictWarn: "!", model.VerdictFail: "✗"}

// doctorText is the findings as attn doctor prints them, then the note.
func (t tools) doctorText(d doctorOut) string {
	var b strings.Builder
	switch {
	case d.Host != "":
		fmt.Fprintf(&b, "%s, as attn holds it:\n", d.Host)
	case !d.RanAt.IsZero():
		fmt.Fprintf(&b, "attn doctor, as the daemon ran it %s ago:\n", t.since(d.RanAt))
	}
	width := 0
	for _, f := range d.Findings {
		width = max(width, len([]rune(f.Topic)))
	}
	for _, f := range d.Findings {
		fmt.Fprintf(&b, "%s %-*s  %s\n", glyphs[f.Verdict], width, f.Topic, f.Text)
	}
	if d.More > 0 {
		fmt.Fprintf(&b, "(%d more findings left out to fit)\n", d.More)
	}
	return b.String() + d.Note + "\n"
}
