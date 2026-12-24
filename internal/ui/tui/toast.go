package tui

import (
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

const (
	// toastFor is how long a toast shows, fading for its last second; one longer
	// than shortToast runes shows for longToastFor.
	toastFor     = 5 * time.Second
	longToastFor = 10 * time.Second
	shortToast   = 60 // runes
	maxToasts    = 3
)

type toastKind int

const (
	toastOK toastKind = iota
	toastErr
	toastInfo
	// toastStar thanks you for starring attn, under the ask's ★.
	toastStar
)

// toast confirms something you just did, or says why it didn't happen; it
// never announces anything you didn't do. A held toast shows, unfading, until
// what it reports ends. offers is the id of an agent open in a terminal attn
// can't bring to the front: Enter while the toast shows brings it here. title,
// where set, is the title text quotes, cut before anything else of text is
// (lines), and elsewhere what to say instead where even that leaves text no room.
type toast struct {
	text      string
	kind      toastKind
	at        time.Time
	held      bool
	offers    string
	title     string
	elsewhere string
}

func (m *Model) addToast(kind toastKind, text string) {
	m.push(toast{text: text, kind: kind, at: m.now})
}

// addErrToast says why something about a failed, after lead and its title.
func (m *Model) addErrToast(lead string, a model.Agent, why string) {
	lead += "“" + a.Title + "”: "
	m.push(toast{text: lead + why, kind: toastErr, at: m.now, title: a.Title,
		elsewhere: elsewhere(lead+"its "+m.harnessWord(a), why, "Archived, in a larger window,")})
}

// endIt matches the command that ends a process (model.EndIt).
var endIt = regexp.MustCompile(`kill -9 [0-9]+`)

// elsewhere is what a toast says for why where it can't show it whole, when why
// says how to end what, which hasn't exited: where that is said. Part of that
// command would end another process. "" for any other why.
func elsewhere(what, why, where string) string {
	if !endIt.MatchString(why) {
		return ""
	}
	return what + " hasn't exited; " + where + " says how to end it"
}

// lines is t's text in lines of w cells, limit at most. Where that is too few,
// its title is cut to fit, then elsewhere is said instead, and only then is the
// text cut.
func (t toast) lines(w, limit int) []string {
	whole := wrapToast(t.text, w)
	if len(whole) <= limit {
		return whole
	}
	for _, text := range []string{t.text, t.elsewhere} {
		if text == "" {
			continue
		}
		for cells := ansi.StringWidth(t.title); cells >= 0; cells-- {
			cut := strings.Replace(text, "“"+t.title+"”", "“"+ansi.Truncate(t.title, cells, "…")+"”", 1)
			if lines := wrapToast(cut, w); len(lines) <= limit {
				return lines
			}
		}
	}
	whole = whole[:limit]
	whole[limit-1] = ansi.Truncate(whole[limit-1]+" …", w, "…")
	return whole
}

// inOnePiece stands private characters in for those a line may break at, for a
// command to stay whole.
var inOnePiece, inPieces = strings.NewReplacer(" ", "\ue000", "-", "\ue001"), strings.NewReplacer("\ue000", " ", "\ue001", "-")

// wrapToast wraps text to lines of w cells, a command that ends a process on one
// line, to be copied whole.
func wrapToast(text string, w int) []string {
	return strings.Split(inPieces.Replace(ansi.Wrap(endIt.ReplaceAllStringFunc(text, inOnePiece.Replace), w, "")), "\n")
}

// holdToast shows text until dropHeld, replacing any earlier held toast.
func (m *Model) holdToast(text string) {
	m.dropHeld()
	m.push(toast{text: text, kind: toastInfo, at: m.now, held: true})
}

func (m *Model) dropHeld() {
	m.toasts = slices.DeleteFunc(slices.Clone(m.toasts), func(t toast) bool { return t.held })
}

// push keeps the newest few toasts plus the held one. It clones before
// dropping, since earlier copies of the Model value share the slice.
func (m *Model) push(t toast) {
	m.toasts = append(m.toasts, t)
	if len(m.toasts) <= maxToasts {
		return
	}
	oldest := slices.IndexFunc(m.toasts, func(t toast) bool { return !t.held })
	m.toasts = slices.Delete(slices.Clone(m.toasts), oldest, oldest+1)
}

func (t toast) life() time.Duration {
	if utf8.RuneCountInString(t.text) > shortToast {
		return longToastFor
	}
	return toastFor
}

// expireToasts drops the unheld toasts that have shown long enough.
func (m *Model) expireToasts() {
	kept := m.toasts[:0]
	for _, t := range m.toasts {
		if t.held || m.now.Sub(t.at) < t.life() {
			kept = append(kept, t)
		}
	}
	m.toasts = kept
}
