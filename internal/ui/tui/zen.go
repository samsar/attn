package tui

import (
	"context"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// The zen view (docs/ui.md) shows the least each screen can; full shows
// everything, and the zen key (ctrl+z by default) toggles between them on any
// screen. Overlays look the same in both. The choice is config.yaml's view:,
// which the daemon serves with the keys and saves as it saves the theme.

// nearLimit is the usage percent at which zen shows the usage line.
const nearLimit = 80

// zen reports whether the screens show the zen view, counting a switch the
// daemon hasn't confirmed yet.
func (m Model) zen() bool {
	v := m.view
	if m.savingView != "" {
		v = m.savingView
	}
	return v != model.ViewFull
}

// takeView takes the view the daemon serves. An older daemon serves none,
// leaving the view local to this board; an unknown view shows as zen.
func (m *Model) takeView(served model.View) {
	m.viewServed = served != ""
	switch {
	case served == "":
	case served.Known():
		m.view = served
	default:
		m.view = model.ViewZen
	}
}

// switchView switches view at once and has the daemon save it to
// config.yaml; without a daemon that serves views, the switch stays local.
func (m Model) switchView() (tea.Model, tea.Cmd) {
	next := model.ViewZen
	if m.zen() {
		next = model.ViewFull
	}
	if !m.viewServed {
		m.view = next
		m.track()
		return m, nil
	}
	m.savingView = next
	m.track()
	change := model.KeyChange{View: next}
	ctx, api := m.ctx, m.api
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		km, err := api.ChangeKeys(ctx, change)
		return settingSavedMsg{change: change, keys: km, err: err}
	}
}

// lineView is the view for tmux's status line in a split the board moves an
// agent into, matching the screens.
func (m Model) lineView() model.View {
	if m.zen() {
		return model.ViewZen
	}
	return model.ViewFull
}

// zenLabel is what the zen key does, as the palette and key hints say it. No
// screen says "zen".
func (m Model) zenLabel() string {
	if m.zen() {
		return "Show more"
	}
	return "Show less"
}

// zenHint is the status bar's rightmost key hint: the zen key and what it
// does, or none when it's unbound.
func (m Model) zenHint() string {
	return m.pal.keyHints(m.keys.pair(keys.Zen, strings.ToLower(m.zenLabel()))...)
}

// showsUsage reports whether the app bar shows the usage line: always in full,
// and in zen only while some window it would show is at nearLimit or more.
func (m Model) showsUsage() bool {
	if !m.zen() {
		return true
	}
	for _, a := range m.usage.Accounts {
		for _, w := range m.shownLimit(a).Windows {
			if pct, ok := w.Percent(); ok && pct >= nearLimit {
				return true
			}
		}
	}
	return false
}
