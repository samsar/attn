package tui

import "testing"

// Enter and o on an agent on another host only toast where it runs: no
// terminal is asked and nothing is marked read.
func TestEnterOnAnAgentOnAnotherHost(t *testing.T) {
	for _, key := range []string{"enter", "o"} {
		t.Run(key, func(t *testing.T) {
			f := loadFixture(t, "mixed")
			f.Board.Columns[0].Rows[0].Host = "box\x1b[31m"
			m, api, term := enterModel(t, f, 120, 32)
			m, cmd := pressCmd(t, m, key)
			if cmd != nil || m.opening != nil || len(term.refs) != 0 || len(api.acts) != 0 {
				t.Errorf("%s: cmd %v, opening %v, asked %+v, acts %+v", key, cmd != nil, m.opening, term.refs, api.acts)
			}
			want := "“M5 weekly digest” runs on box[31m: entering an agent on another host comes later"
			if len(m.toasts) != 1 || m.toasts[0].kind != toastInfo || m.toasts[0].text != want {
				t.Errorf("toasts %+v\nwant %q", m.toasts, want)
			}
		})
	}
}
