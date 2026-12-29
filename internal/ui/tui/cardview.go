package tui

import "github.com/samsar/attn/internal/model"

// cardLabelWidth is the width of a card field's label: "where it stands" and a
// space.
const cardLabelWidth = 16

// titleOwner is who owns a's title when you gave none: its harness
// (Claude, OpenCode).
func (m Model) titleOwner(a model.Agent) string {
	return m.harnessWord(a) + "'s"
}
