package tui

import (
	"fmt"
	"image/color"
	"math"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/samsar/attn/internal/model"
)

// The meters (docs/ui.md): the app bar's usage windows and each card's
// context gauge. Every number is labeled, except where a card is too narrow
// for its context label, which is dropped before the gauge. A meter with no
// number shows –, and a number's color says how near its limit it is:
// neutral under 60%, yellow from 60%, red from 85%.

const (
	warnPercent  = 60
	alarmPercent = 85
	// fullGauge is a card's context gauge width in cells, and minGauge the
	// narrowest it shrinks to before it's dropped.
	fullGauge = 4
	minGauge  = 2
	// usageSegments is a usage meter's width in cells.
	usageSegments = 5
	// staleUsage is how old usage numbers get before the app bar shows their
	// age: twice the open board's refresh interval, so the age shows once a
	// refresh was missed, not while one is merely due.
	staleUsage = 2 * model.UsageRefreshEvery
)

// level is the color of a meter at pct.
func (m Model) level(pct int) lipgloss.Style {
	switch {
	case pct >= alarmPercent:
		return lipgloss.NewStyle().Foreground(m.pal.errored).Bold(true)
	case pct >= warnPercent:
		return lipgloss.NewStyle().Foreground(m.pal.turn)
	}
	return lipgloss.NewStyle().Foreground(m.pal.text)
}

// fill is a meter's fill color at pct: subtle below warnPercent, its
// level's from there.
func (m Model) fill(pct int) color.Color {
	if pct >= warnPercent {
		return m.level(pct).GetForeground()
	}
	return m.pal.subtle
}

// filled is how many of cells a gauge at pct fills, rounded to the nearest.
func filled(pct, cells int) int { return min(max((pct*cells+50)/100, 0), cells) }

// gauge is a thin meter of cells filled to pct.
func (m Model) gauge(pct, cells int) string {
	on := filled(pct, cells)
	return lipgloss.NewStyle().Foreground(m.fill(pct)).Render(strings.Repeat("━", on)) +
		lipgloss.NewStyle().Foreground(m.pal.keyBg).Render(strings.Repeat("━", cells-on))
}

// ── The app bar's usage ─────────────────────────────────────────────────────

// usageWindow is one of an account's windows, labeled.
type usageWindow struct {
	label string
	w     *model.UsageWindow // nil when attn has no number for it
}

// live is a as of now: a window whose reset has passed has no number, as
// the daemon also drops it at its next poll.
func (m Model) live(a model.AccountUsage) model.AccountUsage {
	for _, w := range []**model.UsageWindow{&a.FiveHour, &a.SevenDay} {
		if *w != nil && !m.now.Before((*w).ResetsAt) {
			*w = nil
		}
	}
	return a
}

// windows are a's windows, labeled, in display order.
func windows(a model.AccountUsage) []usageWindow {
	return []usageWindow{{"5h", a.FiveHour}, {"7d", a.SevenDay}}
}

// fullest is a's fullest window, if any has a number.
func fullest(a model.AccountUsage) (usageWindow, bool) {
	var top usageWindow
	for _, uw := range windows(a) {
		if uw.w != nil && (top.w == nil || uw.w.UsedPercent > top.w.UsedPercent) {
			top = uw
		}
	}
	return top, top.w != nil
}

// usageForm is how much of an account's usage the app bar shows.
type usageForm struct {
	meters  bool // each window's meter
	resets  bool // when each window past warnPercent resets
	age     bool // how old the numbers are, once stale
	fullest bool // the fullest window alone, named
}

// usageForms are an account's forms, widest first: meters go first, then
// resets, then the other windows; the age of stale numbers goes last, since
// without it they read as current.
var usageForms = []usageForm{
	{meters: true, resets: true, age: true},
	{resets: true, age: true},
	{age: true},
	{fullest: true, age: true},
	{fullest: true},
}

// Gaps on the usage line: between windows, between accounts, and before the
// count of further accounts.
const (
	windowGap  = "  "
	accountGap = "     "
	moreGap    = "   "
)

// usageLine is the accounts' usage in the widest form that fits room cells:
// every account in full; then the tightest account plus a count of the
// rest, as fully as fits, down to its fullest window and age; then without
// the count, then without the age; "" if not even the fullest window fits.
func (m Model) usageLine(room int) string {
	if len(m.usage.Accounts) == 0 {
		return ""
	}
	accounts := make([]model.AccountUsage, len(m.usage.Accounts))
	full := make([]string, len(accounts))
	for i, a := range m.usage.Accounts {
		accounts[i] = m.live(a)
		full[i] = m.accountUsage(accounts[i], usageForms[0])
	}
	top, more := tightest(accounts), ""
	if n := len(accounts) - 1; n > 0 {
		more = moreGap + lipgloss.NewStyle().Foreground(m.pal.subtle).Render(fmt.Sprintf("+%d %s", n, plural(n, "account", "accounts")))
	}
	// The count is dropped before the age.
	lines, n := []string{strings.Join(full, accountGap)}, len(usageForms)
	for _, form := range usageForms[:n-1] {
		lines = append(lines, m.accountUsage(top, form)+more)
	}
	for _, form := range usageForms[n-2:] {
		lines = append(lines, m.accountUsage(top, form))
	}
	for _, line := range lines {
		if lipgloss.Width(line) <= room {
			return line
		}
	}
	return ""
}

// tightest is the account nearest a limit: the one whose fullest window is
// fullest, the first on a tie, or the first overall if none has a number.
func tightest(accounts []model.AccountUsage) model.AccountUsage {
	top, most := accounts[0], -1.0
	for _, a := range accounts {
		if w, ok := fullest(a); ok && w.w.UsedPercent > most {
			top, most = a, w.w.UsedPercent
		}
	}
	return top
}

// accountUsage is a's usage in form: its name, then its windows labeled
// (or just the fullest), then the age of its numbers once stale.
func (m Model) accountUsage(a model.AccountUsage, form usageForm) string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	out := lipgloss.NewStyle().Foreground(m.pal.subtle).Render(a.Harness) + " "
	ws := windows(a)
	if form.fullest {
		w, ok := fullest(a)
		if !ok {
			return out + faint.Render("–")
		}
		ws = []usageWindow{w}
	}
	parts := make([]string, len(ws))
	for i, w := range ws {
		parts[i] = m.windowText(w, form)
	}
	out += strings.Join(parts, windowGap)
	if at := a.ReportedAt(); form.age && !at.IsZero() && m.now.Sub(at) > staleUsage {
		out += windowGap + faint.Render("as of "+model.FormatSince(m.now.Sub(at))+" ago")
	}
	return out
}

// windowText is one window in form: its label in bright text, meter,
// number, and past warnPercent the time to reset; a dash when attn has no
// number.
func (m Model) windowText(uw usageWindow, form usageForm) string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	out := lipgloss.NewStyle().Foreground(m.pal.strong).Render(uw.label) + " "
	if uw.w == nil {
		return out + faint.Render("–")
	}
	pct := uw.w.Percent()
	if form.meters {
		out += m.segments(pct) + " "
	}
	out += m.level(pct).Render(fmt.Sprintf("%d%%", pct))
	if form.resets && pct >= warnPercent {
		out += faint.Render(" resets in " + timeLeft(uw.w.ResetsAt.Sub(m.now)))
	}
	return out
}

// segments is a usage meter: ▰ filled to pct in its fill color, at least
// one cell once any is used (so it never shows empty beside a nonzero
// number), and ▱ empty in faint.
func (m Model) segments(pct int) string {
	on := filled(pct, usageSegments)
	if pct > 0 {
		on = max(on, 1)
	}
	return lipgloss.NewStyle().Foreground(m.fill(pct)).Render(strings.Repeat("▰", on)) +
		lipgloss.NewStyle().Foreground(m.pal.faint).Render(strings.Repeat("▱", usageSegments-on))
}

// timeLeft is the time until a window resets, rounded to the minute, hour
// or day: 25 min, 1 hr, 3 hrs, 4 days; never 0 min.
func timeLeft(d time.Duration) string {
	if mins := int(math.Round(d.Minutes())); mins < 60 {
		return strconv.Itoa(max(mins, 1)) + " min"
	}
	if hrs := int(math.Round(d.Hours())); hrs < 24 {
		return fmt.Sprintf("%d %s", hrs, plural(hrs, "hr", "hrs"))
	}
	days := int(math.Round(d.Hours() / 24))
	return fmt.Sprintf("%d %s", days, plural(days, "day", "days"))
}

// plural is one when n is 1, else many.
func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// ── A card's context ────────────────────────────────────────────────────

// meterForm is a form of a card's context: with or without the ctx label,
// with a gauge of bar cells or none (the bare number).
type meterForm struct {
	label bool
	bar   int
}

// slot is f's width with the widest number: each card's context sits in a
// slot that wide, so a column's contexts align and whether a form fits
// doesn't depend on the number.
func (f meterForm) slot() int {
	w := lipgloss.Width("100%")
	if f.bar > 0 {
		w += f.bar + 1
	}
	if f.label {
		w += lipgloss.Width("ctx ")
	}
	return w
}

// The forms of a card's context, widest first.
var (
	// cardMeters are for a card's last line: the label goes first, then the
	// gauge shrinks to minGauge cells, then goes, before the state is cut.
	cardMeters = []meterForm{{label: true, bar: fullGauge}, {bar: fullGauge}, {bar: fullGauge - 1}, {bar: minGauge}, {}}
	// labeledMeters are a one-line card's, with a gauge when its title stays
	// whole.
	labeledMeters = []meterForm{{label: true, bar: fullGauge}, {label: true}}
)

// contextMeter is c in the first form whose slot fits room (the cells the
// line's text leaves), else in the last, which cuts the text; right-aligned
// in its slot, padded only as far as room allows. "" without forms.
func (m Model) contextMeter(c *model.Context, forms []meterForm, room int) string {
	if len(forms) == 0 {
		return ""
	}
	f := forms[len(forms)-1]
	for _, g := range forms {
		if g.slot() <= room {
			f = g
			break
		}
	}
	text := m.contextText(c, f)
	slot, w := f.slot(), lipgloss.Width(text)
	if w <= room {
		slot = min(slot, room)
	}
	return strings.Repeat(" ", max(slot-w, 0)) + text
}

// contextText is c's fill in f: ctx in faint, the gauge, then the number
// in its level's color. A dash when attn can't tell, labeled if f is, never
// with a gauge, which would imply a number.
func (m Model) contextText(c *model.Context, f meterForm) string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	if c == nil {
		if f.label {
			return faint.Render("ctx –")
		}
		return faint.Render("–")
	}
	var out string
	if f.label {
		out = faint.Render("ctx") + " "
	}
	if f.bar > 0 {
		out += m.gauge(c.UsedPercent, f.bar) + " "
	}
	return out + m.level(c.UsedPercent).Render(fmt.Sprintf("%d%%", c.UsedPercent))
}
