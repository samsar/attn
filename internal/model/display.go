package model

// Status glyphs (docs/ui.md).
const (
	GlyphNeedsYou = "◆"
	GlyphError    = "✖"
	GlyphRunning  = "●"
	GlyphWaiting  = "◌"
	GlyphPaused   = "‖"
	GlyphUnknown  = "?"
	GlyphDone     = "✓"
	GlyphDropped  = "·"
	GlyphEnded    = "·"
)

const labelNeedsYou = "needs you"

// DisplayFor is the one place a state's glyph, label and color token are
// chosen, so every client draws a state the same way. b refines needs you.
func DisplayFor(s State, b Because) Display {
	switch s {
	case StateNeedsYou:
		return needsYouDisplay(b)
	case StateRunning:
		return Display{Glyph: GlyphRunning, Label: "running", Token: TokenRunning}
	case StateWaiting:
		return Display{Glyph: GlyphWaiting, Label: "waiting", Token: TokenWaiting}
	case StatePaused:
		return Display{Glyph: GlyphPaused, Label: "paused", Token: TokenPaused}
	case StateDone:
		return Display{Glyph: GlyphDone, Label: "done", Token: TokenDone}
	case StateDropped:
		return Display{Glyph: GlyphDropped, Label: "dropped", Token: TokenDropped}
	case StateEnded:
		return Display{Glyph: GlyphEnded, Label: "ended", Token: TokenEnded}
	case StateUnknown:
	}
	return Display{Glyph: GlyphUnknown, Label: "unknown", Token: TokenUnknown}
}

func needsYouDisplay(b Because) Display {
	switch b {
	case BecauseTurnDone:
		return Display{Glyph: GlyphNeedsYou, Label: labelNeedsYou, Token: TokenNeedsTurn}
	case BecauseError, BecauseExited:
		return Display{Glyph: GlyphError, Label: labelNeedsYou, Token: TokenNeedsError}
	case BecauseApproval, BecauseQuestion, BecauseDialog:
	}
	// A reason this build doesn't know blocks like a dialog would.
	return Display{Glyph: GlyphNeedsYou, Label: labelNeedsYou, Token: TokenNeedsBlocking}
}
