package hostinstall

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A host's doctor is read strictly: known verdicts and topics, nothing
// more, each finding's words cleaned of control characters and cut to 300
// runes.
func TestNodeDoctorJSON(t *testing.T) {
	long := strings.Repeat("a ", 400)
	got, err := readDiagnosis([]byte(`{"findings":[{"verdict":"pass","topic":"tmux","text":"tmux 3.8 at /usr/local/bin/tmux\u001b[31m"},`+
		`{"verdict":"fail","topic":"claude","text":"`+long+`"}]}`), nil)
	if err != nil || len(got.Findings) != 2 || got.Findings[0].Text != "tmux 3.8 at /usr/local/bin/tmux[31m" ||
		len([]rune(got.Findings[1].Text)) > 300 || got.Findings[1].Verdict != VerdictFail {
		t.Errorf("%+v, %v", got, err)
	}
	for name, answer := range map[string]string{
		"an unknown key":     `{"findings":[{"verdict":"pass","topic":"tmux","text":"x","email":"someone@example.com"}]}`,
		"an unknown verdict": `{"findings":[{"verdict":"ok","topic":"tmux","text":"x"}]}`,
		"an unknown topic":   `{"findings":[{"verdict":"pass","topic":"weather","text":"x"}]}`,
		"no words":           `{"findings":[{"verdict":"pass","topic":"tmux","text":""}]}`,
		"more after it":      `{"findings":[]} {}`,
		"too many":           `{"findings":[` + strings.TrimSuffix(strings.Repeat(`{"verdict":"pass","topic":"git","text":"x"},`, 33), ",") + `]}`,
	} {
		if _, err := readDiagnosis([]byte(answer), []string{"third"}); err == nil {
			t.Errorf("%s: read", name)
		}
	}
}

// A host's doctor speaks of another harness only when asked, and its finding is
// refused when it wasn't. Where the attn there knows nothing of the harness, or
// is from before it could be asked, the doctor still says the rest, and a
// finding says so of that harness.
func TestADoctorAskedOfAnotherHarness(t *testing.T) {
	builds := fakeBuilds(t, installedJSON)
	const git, third = `{"verdict":"pass","topic":"git","text":"git 2.43.0"}`, `{"verdict":"warn","topic":"third","text":"at /usr/bin/third-cli"}`
	gitHere := Finding{Verdict: VerdictPass, Topic: "git", Text: "git 2.43.0"}
	unknown := Finding{Verdict: VerdictWarn, Topic: "third", Text: "attn there is another build, which knows nothing of third: attn host add box again puts this machine's there"}
	for _, c := range []struct {
		name, attn string
		with       []string
		want       []Finding
		err        bool
	}{
		{"not asked", `[ "$*" = "node doctor --json --host box" ] || exit 9; echo '{"findings":[` + git + `]}'`, nil, []Finding{gitHere}, false},
		{"asked", `[ "$*" = "node doctor --json --host box --with third" ] || exit 9; echo '{"findings":[` + git + `,` + third + `]}'`, []string{"third"},
			[]Finding{gitHere, {Verdict: VerdictWarn, Topic: "third", Text: "at /usr/bin/third-cli"}}, false},
		{"said unasked", `echo '{"findings":[` + git + `,` + third + `]}'`, nil, nil, true},
		{"one it doesn't know", `echo '{"findings":[` + git + `]}'`, []string{"third"}, []Finding{gitHere, unknown}, false},
		{"from before it could be asked", `case "$*" in *--with*) echo "unknown flag: --with" >&2; exit 2;; esac; echo '{"findings":[` + git + `]}'`, []string{"third"},
			[]Finding{gitHere, unknown}, false},
		{"failing", `exit 1`, []string{"third"}, nil, true},
	} {
		b := newBox(t)
		write(t, filepath.Join(b.attn(), "bin", "attn"), "#!/bin/sh\n"+c.attn+"\n", 0o700)
		got, err := b.host(t, builds).Doctor(t.Context(), c.with)
		if (err != nil) != c.err || !slices.Equal(got.Findings, c.want) {
			t.Errorf("%s: %+v, %v", c.name, got, err)
		}
	}
}
