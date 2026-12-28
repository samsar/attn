package tui

import (
	"image/color"
	"math"
	"strings"
	"sync/atomic"

	"charm.land/lipgloss/v2"

	"github.com/samsar/attn/internal/model"
)

// palette is one color scheme: surfaces, text, and a color per status token
// (docs/ui.md). The status colors are validated for contrast and mutual
// distance.
type palette struct {
	// canvas is the terminal background the scheme sets while the board runs,
	// the one its colors were validated on; nil leaves the terminal's own (auto).
	canvas color.Color
	// Surfaces, in order of elevation, and the card outline. Floating things
	// (cards, panels, the selection) and key caps have a surface; bars are flat.
	raised, selected, keyBg, outline color.Color
	// Text. cyan marks an agent attn shows in a terminal ("attached in a tab"),
	// in a hue distinct from every state's.
	text, strong, subtle, faint, ink, accent, cyan color.Color
	// States.
	needs, turn, errored, stuck, running, waiting, paused, unknown, done, dropped, ended color.Color
	// tags are the text and background hues of categorical chips (an event's
	// source), distinct from every state's; the last is neutral.
	tags [6][2]color.Color
}

type paletteStyles struct {
	bgRaised, bgSelected, bgKeyBg string

	text, strong, strongBold, subtle, faint, outline lipgloss.Style
	accent, accentBold, stuck, errored, turn, run    lipgloss.Style
	keyCap, keyCapAccent, crumbPast                  lipgloss.Style
	faintSep                                         string
	cardBorder                                       lipgloss.Style
	status                                           map[model.Token]lipgloss.Style
}

type paletteCache struct {
	pal palette
	st  *paletteStyles
}

// lastPalette caches the compiled styles and SGR prefixes for the active
// palette without adding non-comparable pointer fields to palette itself.
var lastPalette atomic.Pointer[paletteCache]

func buildPaletteStyles(p palette) *paletteStyles {
	bgOf := func(c color.Color) string {
		seq, _, _ := strings.Cut(lipgloss.NewStyle().Background(c).Render("x"), "x")
		return seq
	}
	st := &paletteStyles{
		bgRaised:     bgOf(p.raised),
		bgSelected:   bgOf(p.selected),
		bgKeyBg:      bgOf(p.keyBg),
		text:         lipgloss.NewStyle().Foreground(p.text),
		strong:       lipgloss.NewStyle().Foreground(p.strong),
		strongBold:   lipgloss.NewStyle().Foreground(p.strong).Bold(true),
		subtle:       lipgloss.NewStyle().Foreground(p.subtle),
		faint:        lipgloss.NewStyle().Foreground(p.faint),
		outline:      lipgloss.NewStyle().Foreground(p.outline),
		accent:       lipgloss.NewStyle().Foreground(p.accent),
		accentBold:   lipgloss.NewStyle().Foreground(p.accent).Bold(true),
		stuck:        lipgloss.NewStyle().Foreground(p.stuck),
		errored:      lipgloss.NewStyle().Foreground(p.errored),
		turn:         lipgloss.NewStyle().Foreground(p.turn),
		run:          lipgloss.NewStyle().Foreground(p.running),
		keyCap:       lipgloss.NewStyle().Foreground(p.strong).Background(p.keyBg).Bold(true).Padding(0, 1),
		keyCapAccent: lipgloss.NewStyle().Foreground(p.accent).Background(p.keyBg).Bold(true).Padding(0, 1),
		crumbPast:    lipgloss.NewStyle().Foreground(p.subtle).Background(p.keyBg).Padding(0, 1),
		faintSep:     lipgloss.NewStyle().Foreground(p.faint).Render(" › "),
		cardBorder:   lipgloss.NewStyle().Border(outline).BorderForeground(p.outline),
		status:       make(map[model.Token]lipgloss.Style, 10),
	}
	for _, tok := range []model.Token{
		model.TokenNeedsBlocking, model.TokenNeedsTurn, model.TokenNeedsError,
		model.TokenRunning, model.TokenWaiting, model.TokenPaused,
		model.TokenDone, model.TokenDropped, model.TokenEnded, model.TokenUnknown,
	} {
		st.status[tok] = lipgloss.NewStyle().Foreground(p.token(tok)).Bold(boldToken(tok))
	}
	return st
}

func (p palette) styles() *paletteStyles {
	if c := lastPalette.Load(); c != nil && c.pal == p {
		return c.st
	}
	st := buildPaletteStyles(p)
	lastPalette.Store(&paletteCache{pal: p, st: st})
	return st
}

func (p palette) bgSeq(bg color.Color) string {
	st := p.styles()
	switch bg {
	case p.raised:
		return st.bgRaised
	case p.selected:
		return st.bgSelected
	case p.keyBg:
		return st.bgKeyBg
	}
	seq, _, _ := strings.Cut(lipgloss.NewStyle().Background(bg).Render("x"), "x")
	return seq
}

// The tag hues, checked to stay distinct from the state colors.
var (
	darkTags = [6][2]color.Color{
		{hex("#efb8d7"), hex("#341e2b")}, {hex("#8fd9e4"), hex("#082c31")}, {hex("#c4d29b"), hex("#242912")},
		{hex("#bdc7fc"), hex("#21253a")}, {hex("#f3bd9e"), hex("#362113")}, {hex("#c6d4e3"), hex("#232c37")},
	}
	lightTags = [6][2]color.Color{
		{hex("#843c39"), hex("#ffe4e1")}, {hex("#534b89"), hex("#eae9ff")}, {hex("#085b87"), hex("#daeefe")},
		{hex("#4a5e14"), hex("#e7efd9")}, {hex("#773e6a"), hex("#f9e4f3")}, {hex("#4a5868"), hex("#e7ecf1")},
	}
)

func hex(s string) color.Color { return lipgloss.Color(s) }

// darkPalette is the scheme until the terminal reports its background.
func darkPalette() palette {
	keyBg := hex("#2b3341")
	return palette{
		raised: hex("#1c222b"), selected: hex("#26303f"), keyBg: keyBg, outline: darkOutline(keyBg),
		text: hex("#d4d8de"), strong: hex("#f2f4f7"), subtle: hex("#8a93a0"), faint: hex("#5b636e"),
		ink: hex("#0a0a0a"), accent: hex("#b48cff"), cyan: hex("#5fd7ff"),
		needs: hex("#ffd75f"), turn: hex("#e6c46a"), errored: hex("#fe5c8e"), stuck: hex("#e78c08"),
		running: hex("#5fd787"), waiting: hex("#5fafff"), paused: hex("#8a8a8a"), unknown: hex("#8a8a8a"),
		done: hex("#6a9a6a"), dropped: hex("#7a7a7a"), ended: hex("#7a7a7a"),
		tags: darkTags,
	}
}

// lightPalette is for light terminals. Yellow can't be read on white, so
// the warm states are darker, and state always also rides on the glyph,
// the label and the column.
func lightPalette() palette {
	keyBg := hex("#e1e6ec")
	return palette{
		raised: hex("#ffffff"), selected: hex("#dfe7f3"), keyBg: keyBg, outline: lightOutline(keyBg),
		text: hex("#1f2328"), strong: hex("#0b0d10"), subtle: hex("#57606a"), faint: hex("#8c959f"),
		ink: hex("#ffffff"), accent: hex("#6f42c1"), cyan: hex("#0a6c8f"),
		needs: hex("#7b5f06"), turn: hex("#7b5f06"), errored: hex("#941862"), stuck: hex("#aa442b"),
		running: hex("#0b7643"), waiting: hex("#0860c8"), paused: hex("#7a8189"), unknown: hex("#7a8189"),
		done: hex("#3f7a4c"), dropped: hex("#7c838c"), ended: hex("#7c838c"),
		tags: lightTags,
	}
}

// The canvases the dark and light themes set: the backgrounds their colors
// were validated on.
var (
	darkCanvas  = hex("#0d1014")
	lightCanvas = hex("#f7f8fa")
)

// paletteFor is the scheme for theme. Dark and light set their canvas; auto,
// and any unknown theme, derives from the terminal's background bg and leaves
// it alone.
func paletteFor(theme model.Theme, bg background) palette {
	switch theme {
	case model.ThemeDark:
		p := darkPalette()
		p.canvas = darkCanvas
		return p
	case model.ThemeLight:
		p := lightPalette()
		p.canvas = lightCanvas
		return p
	case model.ThemeAuto:
	}
	return bg.auto()
}

// ownCanvas reports whether c is one of the board's canvases, which a
// terminal reports as its background while the board has set it.
func ownCanvas(c color.Color) bool {
	rgb := color.RGBAModel.Convert(c)
	return rgb == color.RGBAModel.Convert(darkCanvas) || rgb == color.RGBAModel.Convert(lightCanvas)
}

// autoPalette derives the surfaces from the terminal's own background, so
// cards and panels sit just above whatever theme the terminal uses. attn
// never repaints the terminal's background.
func autoPalette(bg color.Color) palette {
	if !isLight(bg) {
		p := darkPalette()
		p.raised = mix(bg, white, 0.075)
		p.selected, p.keyBg = mix(mix(bg, white, 0.11), hex("#5fafff"), 0.10), mix(bg, white, 0.13)
		p.outline = darkOutline(p.keyBg)
		return p
	}
	p := lightPalette()
	p.raised = mix(bg, white, 0.6)
	p.selected, p.keyBg = mix(mix(bg, black, 0.07), hex("#0860c8"), 0.08), mix(bg, black, 0.09)
	p.outline = lightOutline(p.keyBg)
	return p
}

// The card outline is the key-cap gray one step further from the background
// (about #3a424e in dark): dim beside text but plain as an edge, on any
// background, since auto derives the key caps from it.
func darkOutline(keyBg color.Color) color.Color  { return mix(keyBg, white, 0.07) }
func lightOutline(keyBg color.Color) color.Color { return mix(keyBg, black, 0.12) }

// token is the color of a status token; an unknown token draws as unknown.
func (p palette) token(t model.Token) color.Color {
	switch t {
	case model.TokenNeedsBlocking:
		return p.needs
	case model.TokenNeedsTurn:
		return p.turn
	case model.TokenNeedsError:
		return p.errored
	case model.TokenRunning:
		return p.running
	case model.TokenWaiting:
		return p.waiting
	case model.TokenPaused:
		return p.paused
	case model.TokenDone:
		return p.done
	case model.TokenDropped:
		return p.dropped
	case model.TokenEnded:
		return p.ended
	case model.TokenUnknown:
	}
	return p.unknown
}

// logoStop is the color of the logo's column i of n, on a gradient from the
// accent to cyan; in zen it is muted halfway to faint.
func (p palette) logoStop(i, n int, zen bool) color.Color {
	stop := p.accent
	if n > 1 {
		stop = mix(p.accent, p.cyan, float64(i)/float64(n-1))
	}
	if zen {
		return mix(stop, p.faint, 0.5)
	}
	return stop
}

// boldToken reports whether a token's glyph is bold: the states that block on
// you.
func boldToken(t model.Token) bool {
	return t == model.TokenNeedsBlocking || t == model.TokenNeedsError
}

var (
	white = color.Color(color.RGBA{255, 255, 255, 255})
	black = color.Color(color.RGBA{0, 0, 0, 255})
)

func mix(a, b color.Color, t float64) color.Color {
	ar, ag, ab, _ := a.RGBA()
	br, bg, bb, _ := b.RGBA()
	f := func(x, y uint32) uint8 { return uint8(math.Round(float64(x>>8)*(1-t) + float64(y>>8)*t)) }
	return color.RGBA{f(ar, br), f(ag, bg), f(ab, bb), 255}
}

// isLight reports whether the terminal background c is light, so auto uses
// the light palette.
func isLight(c color.Color) bool { return luminance(c) >= 0.4 }

func luminance(c color.Color) float64 {
	r, g, b, _ := c.RGBA()
	lin := func(v uint32) float64 {
		x := float64(v>>8) / 255
		if x <= 0.04045 {
			return x / 12.92
		}
		return math.Pow((x+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(r) + 0.7152*lin(g) + 0.0722*lin(b)
}
