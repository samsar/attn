package hostinstall

import (
	"strings"
	"testing"
)

// A host's doctor is read strictly: known verdicts and topics, nothing
// more, each finding's words cleaned of control characters and cut to 300
// runes.
func TestNodeDoctorJSON(t *testing.T) {
	long := strings.Repeat("a ", 400)
	got, err := readDiagnosis([]byte(`{"findings":[{"verdict":"pass","topic":"tmux","text":"tmux 3.8 at /usr/local/bin/tmux\u001b[31m"},` +
		`{"verdict":"fail","topic":"claude","text":"` + long + `"}]}`))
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
		if _, err := readDiagnosis([]byte(answer)); err == nil {
			t.Errorf("%s: read", name)
		}
	}
}
