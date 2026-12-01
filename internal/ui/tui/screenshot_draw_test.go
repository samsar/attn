package tui

import (
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"testing"

	"github.com/charmbracelet/x/vt"
	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

// The look of a screenshot: Menlo at 42px (21pt on a 2x screen) on the
// dark background attn's dark scheme is drawn for, with a margin like a
// terminal window's.
const (
	shotFontSize = 42
	shotPadX     = 48
	shotPadY     = 52
	shotMenlo    = "/System/Library/Fonts/Menlo.ttc"
	shotSymbols  = "/System/Library/Fonts/Apple Symbols.ttf"
)

var shotBackground = hex("#0d1117")

// shotPainter draws a screen as a terminal does: Menlo for text, with
// Apple Symbols for what Menlo lacks, and block and box-drawing characters
// drawn as shapes filling their cells, so cards and rules join up.
type shotPainter struct {
	regular, bold, symbols *sfnt.Font
	faces                  map[faceKey]font.Face
	buf                    sfnt.Buffer
	ascent, cellH, cap     int
	cellW                  float64
	light, heavy           int
}

type faceKey struct {
	f    *sfnt.Font
	size float64
}

func newShotPainter(t *testing.T) *shotPainter {
	t.Helper()
	menlo, err := os.ReadFile(shotMenlo)
	if err != nil {
		t.Fatalf("screenshots draw with macOS's Menlo: %v", err)
	}
	coll, err := opentype.ParseCollection(menlo)
	if err != nil {
		t.Fatal(err)
	}
	p := &shotPainter{faces: map[faceKey]font.Face{}}
	if p.regular, err = coll.Font(0); err != nil {
		t.Fatal(err)
	}
	if p.bold, err = coll.Font(1); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(shotSymbols); err == nil {
		p.symbols, _ = opentype.Parse(b)
	}
	face := p.face(p.regular, shotFontSize)
	m := face.Metrics()
	p.ascent, p.cellH = m.Ascent.Round(), m.Ascent.Round()+m.Descent.Round()
	adv, _ := face.GlyphAdvance('M')
	p.cellW = float64(adv) / 64
	bounds, _, _ := face.GlyphBounds('H')
	p.cap = -bounds.Min.Y.Round()
	p.light = max(2, int(math.Round(p.cellW/9)))
	p.heavy = 2 * p.light
	return p
}

func (p *shotPainter) face(f *sfnt.Font, size float64) font.Face {
	k := faceKey{f, size}
	if face, ok := p.faces[k]; ok {
		return face
	}
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingNone})
	if err != nil {
		panic(err)
	}
	p.faces[k] = face
	return face
}

func (p *shotPainter) has(f *sfnt.Font, r rune) bool {
	i, err := f.GlyphIndex(&p.buf, r)
	return err == nil && i != 0
}

// paint draws screen's w×h cells, with text whose color the frame left
// unset in fg.
func (p *shotPainter) paint(screen *vt.Emulator, w, h int, fg color.Color) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, int(math.Round(2*shotPadX+float64(w)*p.cellW)), 2*shotPadY+h*p.cellH))
	draw.Draw(img, img.Bounds(), image.NewUniform(shotBackground), image.Point{}, draw.Src)
	edges := make([]int, w+1)
	for i := range edges {
		edges[i] = int(math.Round(shotPadX + float64(i)*p.cellW))
	}
	type colors struct{ fg, bg color.Color }
	colorsAt := func(x, y int) (colors, string, bool) {
		c := screen.CellAt(x, y)
		if c == nil {
			return colors{}, "", false
		}
		cs := colors{c.Style.Fg, c.Style.Bg}
		if cs.fg == nil {
			cs.fg = fg
		}
		if c.Style.Attrs&reverseAttr != 0 {
			cs.fg, cs.bg = cs.bg, cs.fg
			if cs.fg == nil {
				cs.fg = shotBackground
			}
		}
		return cs, c.Content, c.Style.Attrs&boldAttr != 0
	}
	for y := range h {
		y0 := shotPadY + y*p.cellH
		for x := range w {
			if cs, _, _ := colorsAt(x, y); cs.bg != nil {
				fill(img, image.Rect(edges[x], y0, edges[x+1], y0+p.cellH), cs.bg)
			}
		}
	}
	for y := range h {
		y0 := shotPadY + y*p.cellH
		for x := range w {
			cs, s, bold := colorsAt(x, y)
			if s == "" || s == " " {
				continue
			}
			cell := image.Rect(edges[x], y0, edges[x+1], y0+p.cellH)
			r := []rune(s)[0]
			if p.block(img, r, cell, cs.fg) || p.box(img, r, cell, cs.fg) {
				continue
			}
			p.text(img, s, r, bold, cell, cs.fg)
		}
	}
	return img
}

// Attribute bits of a vt cell's style.
const (
	boldAttr    = 1 << 0
	reverseAttr = 1 << 5
)

func (p *shotPainter) text(img *image.RGBA, s string, r rune, bold bool, cell image.Rectangle, c color.Color) {
	f := p.regular
	if bold {
		f = p.bold
	}
	x := fixed.I(cell.Min.X)
	if !p.has(f, r) && p.symbols != nil && p.has(p.symbols, r) {
		// A symbol from Apple Symbols, centred in its cell and shrunk to fit.
		f = p.symbols
		size := float64(shotFontSize)
		adv, _ := p.face(f, size).GlyphAdvance(r)
		if w := float64(adv) / 64; w > p.cellW*1.05 {
			size = math.Max(8, math.Floor(size*p.cellW/w))
			adv, _ = p.face(f, size).GlyphAdvance(r)
		}
		x = fixed.Int26_6((float64(cell.Min.X) + (p.cellW-float64(adv)/64)/2) * 64)
		d := font.Drawer{Dst: img, Src: image.NewUniform(c), Face: p.face(f, size), Dot: fixed.Point26_6{X: x, Y: fixed.I(cell.Min.Y + p.ascent)}}
		d.DrawString(s)
		return
	}
	d := font.Drawer{Dst: img, Src: image.NewUniform(c), Face: p.face(f, shotFontSize), Dot: fixed.Point26_6{X: x, Y: fixed.I(cell.Min.Y + p.ascent)}}
	d.DrawString(s)
}

// block draws the block elements attn uses (card edges, meters, the
// parked bars) as rectangles, reporting whether r was one.
func (p *shotPainter) block(img *image.RGBA, r rune, cell image.Rectangle, c color.Color) bool {
	x0, y0, x1, y1 := cell.Min.X, cell.Min.Y, cell.Max.X, cell.Max.Y
	w, h := float64(x1-x0), float64(y1-y0)
	part := func(f float64, n int) int { return int(math.Round(f * float64(n) / 8)) }
	switch {
	case r >= '▁' && r <= '█': // the lower n eighths
		fill(img, image.Rect(x0, y1-part(h, int(r-'▀')), x1, y1), c)
	case r >= '▉' && r <= '▏': // the left n eighths, ▉ seven down to ▏ one
		fill(img, image.Rect(x0, y0, x0+part(w, int('▐'-r)), y1), c)
	case r == '▀':
		fill(img, image.Rect(x0, y0, x1, y0+int(h/2)), c)
	case r == '▐':
		fill(img, image.Rect(x0+int(w/2), y0, x1, y1), c)
	case r == '▔':
		fill(img, image.Rect(x0, y0, x1, y0+part(h, 1)), c)
	case r == '▕':
		fill(img, image.Rect(x1-part(w, 1), y0, x1, y1), c)
	case r == '‖': // two bars of cap height
		base, gap, cx := y0+p.ascent, int(math.Round(w*0.16)), x0+int(w)/2
		for _, bx := range []int{cx - gap, cx + gap} {
			fill(img, image.Rect(bx-p.light/2, base-p.cap, bx-p.light/2+p.light, base), c)
		}
	default:
		return false
	}
	return true
}

// box draws the box-drawing characters attn uses as lines through the
// cell's centre, light or heavy, with rounded corners as quarter circles,
// reporting whether r was one.
func (p *shotPainter) box(img *image.RGBA, r rune, cell image.Rectangle, c color.Color) bool {
	lines := map[rune]struct {
		arms  string
		heavy bool
	}{
		'─': {"lr", false}, '━': {"lr", true}, '│': {"ud", false}, '┃': {"ud", true},
		'┌': {"rd", false}, '┐': {"ld", false}, '└': {"ur", false}, '┘': {"ul", false},
		'├': {"udr", false}, '┤': {"udl", false}, '┬': {"lrd", false}, '┴': {"lru", false}, '┼': {"udlr", false},
	}
	rounded := map[rune]string{'╭': "rd", '╮': "ld", '╯': "ul", '╰': "ur"}
	x0, y0, x1, y1 := cell.Min.X, cell.Min.Y, cell.Max.X, cell.Max.Y
	cx, cy := (x0+x1)/2, (y0+y1)/2
	if l, ok := lines[r]; ok {
		t := p.light
		if l.heavy {
			t = p.heavy
		}
		h0, v0 := cy-t/2, cx-t/2
		has := func(a byte) bool { return containsByte(l.arms, a) }
		vertical := has('u') || has('d')
		if has('l') {
			end := cx + 1
			if vertical {
				end = v0 + t
			}
			fill(img, image.Rect(x0, h0, end, h0+t), c)
		}
		if has('r') {
			start := cx
			if vertical {
				start = v0
			}
			fill(img, image.Rect(start, h0, x1, h0+t), c)
		}
		if has('u') {
			fill(img, image.Rect(v0, y0, v0+t, h0+t), c)
		}
		if has('d') {
			fill(img, image.Rect(v0, h0, v0+t, y1), c)
		}
		return true
	}
	arms, ok := rounded[r]
	if !ok {
		return false
	}
	t := float64(p.light)
	lx, ly := float64(cx-p.light/2)+t/2, float64(cy-p.light/2)+t/2 // the lines' centres
	radius := float64(x1-x0) / 2
	ox, oy := lx-radius, ly-radius
	if containsByte(arms, 'r') {
		ox = lx + radius
	}
	if containsByte(arms, 'd') {
		oy = ly + radius
	}
	on := func(sx, sy float64) bool {
		switch {
		case containsByte(arms, 'd') && sy >= oy && math.Abs(sx-lx) <= t/2,
			containsByte(arms, 'u') && sy <= oy && math.Abs(sx-lx) <= t/2,
			containsByte(arms, 'r') && sx >= ox && math.Abs(sy-ly) <= t/2,
			containsByte(arms, 'l') && sx <= ox && math.Abs(sy-ly) <= t/2:
			return true
		}
		if (containsByte(arms, 'r') && sx > ox) || (containsByte(arms, 'l') && sx < ox) ||
			(containsByte(arms, 'd') && sy > oy) || (containsByte(arms, 'u') && sy < oy) {
			return false
		}
		return math.Abs(math.Hypot(sx-ox, sy-oy)-radius) <= t/2
	}
	// Antialiased: each pixel covered by the share of 4×4 samples on the line.
	for py := y0; py < y1; py++ {
		for px := x0; px < x1; px++ {
			n := 0
			for i := range 4 {
				for j := range 4 {
					if on(float64(px)+(float64(i)+0.5)/4, float64(py)+(float64(j)+0.5)/4) {
						n++
					}
				}
			}
			if n > 0 {
				blend(img, px, py, c, float64(n)/16)
			}
		}
	}
	return true
}

func containsByte(s string, b byte) bool {
	for i := range len(s) {
		if s[i] == b {
			return true
		}
	}
	return false
}

func fill(img *image.RGBA, r image.Rectangle, c color.Color) {
	draw.Draw(img, r, image.NewUniform(c), image.Point{}, draw.Src)
}

// blend lays c over the pixel at x, y with coverage a.
func blend(img *image.RGBA, x, y int, c color.Color, a float64) {
	r, g, b, _ := c.RGBA()
	under := img.RGBAAt(x, y)
	mix := func(over uint32, base uint8) uint8 {
		return uint8(math.Round(float64(over>>8)*a + float64(base)*(1-a)))
	}
	img.SetRGBA(x, y, color.RGBA{mix(r, under.R), mix(g, under.G), mix(b, under.B), 255})
}

// writePNG writes img to path, compressed hard: it goes in the repository.
func writePNG(t *testing.T, path string, img image.Image) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(f, img); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}
