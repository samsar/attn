package state

import (
	"cmp"
	"slices"

	"github.com/samsar/attn/internal/model"
)

// Attention tiers, most urgent first (see docs/architecture.md). The board
// shows tiers up to tierPaused; /v1/agents lists the rest after them. Tiers
// up to tierTurnDone make up the Needs you column.
const (
	tierBlocking = iota // needs you: approval, question, dialog
	// tierUnknown sits in Needs you just below the blocking reasons: a quiet
	// agent may well be waiting on you, and one attn can't vouch for belongs
	// where you look first.
	tierUnknown
	tierError    // needs you: error, exited
	tierTurnDone // needs you: turn done
	tierRunning
	tierWaiting
	tierPaused
	tierDone
	tierDropped
	tierEnded
)

func tier(a model.Agent) int {
	switch a.State {
	case model.StateNeedsYou:
		switch a.Because {
		case model.BecauseError, model.BecauseExited:
			return tierError
		case model.BecauseTurnDone:
			return tierTurnDone
		case model.BecauseApproval, model.BecauseQuestion, model.BecauseDialog:
		}
		return tierBlocking
	case model.StateRunning:
		return tierRunning
	case model.StateWaiting:
		return tierWaiting
	case model.StatePaused:
		return tierPaused
	case model.StateDone:
		return tierDone
	case model.StateDropped:
		return tierDropped
	case model.StateEnded:
		return tierEnded
	case model.StateUnknown:
	}
	return tierUnknown
}

// sortByAttention orders agents by tier, then by time in their state, then by
// id so the order is total. In the needs-you tiers the newest comes first,
// since what just asked for you is what you're likeliest to act on; every
// other tier puts the longest-waiting first.
func sortByAttention(agents []model.Agent) {
	slices.SortFunc(agents, func(a, b model.Agent) int {
		ta := tier(a)
		since := a.Since.Compare(b.Since)
		if ta <= tierTurnDone {
			since = -since
		}
		return cmp.Or(cmp.Compare(ta, tier(b)), since, cmp.Compare(a.ID, b.ID))
	})
}

var (
	columnNeedsYou = model.Column{
		ID: model.ColumnNeedsYou, Label: "Needs you", Glyph: model.GlyphNeedsYou, Token: model.TokenNeedsBlocking,
	}
	columnRunning = model.Column{
		ID: model.ColumnRunning, Label: "Running", Glyph: model.GlyphRunning, Token: model.TokenRunning,
	}
	columnWaiting = model.Column{
		ID: model.ColumnWaiting, Label: "Waiting", Glyph: model.GlyphWaiting, Token: model.TokenWaiting,
	}
	columnPaused = model.Column{
		ID: model.ColumnPaused, Label: "Parked", Glyph: model.GlyphPaused, Token: model.TokenPaused,
	}
)

// board groups agents, already in attention order, into the board's columns:
// Needs you (every needs-you tier and unknown), Running, Waiting and Paused.
// Done, dropped and ended agents aren't on the board. Reading the columns'
// rows in order gives back the attention order. The attention sums up what needs
// you, a short loss of sight left out.
func board(sorted []model.Agent) (model.Counts, model.Attention, []model.Column) {
	columns := []model.Column{columnNeedsYou, columnRunning, columnWaiting, columnPaused}
	index := map[model.ColumnID]int{}
	for i := range columns {
		columns[i].Rows = []model.Agent{}
		index[columns[i].ID] = i
	}
	var (
		counts    model.Counts
		attention model.Attention
	)
	for _, a := range sorted {
		var col model.ColumnID
		switch a.State {
		case model.StateNeedsYou:
			counts.NeedsYou++
			col = model.ColumnNeedsYou
		case model.StateUnknown:
			counts.Unknown++
			col = model.ColumnNeedsYou
		case model.StateRunning:
			counts.Running++
			col = model.ColumnRunning
		case model.StateWaiting:
			counts.Waiting++
			col = model.ColumnWaiting
		case model.StatePaused:
			counts.Paused++
			col = model.ColumnPaused
		case model.StateDone, model.StateDropped, model.StateEnded:
			continue
		}
		c := &columns[index[col]]
		c.Rows = append(c.Rows, a)
		counts.Total++
		attention.Of(a)
	}
	for i := range columns {
		columns[i].Count = len(columns[i].Rows)
	}
	return counts, attention, columns
}
