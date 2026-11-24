package tui

import (
	"slices"
	"time"
	"unicode/utf8"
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
// can't bring to the front: Enter while the toast shows brings it here.
type toast struct {
	text   string
	kind   toastKind
	at     time.Time
	held   bool
	offers string
}

func (m *Model) addToast(kind toastKind, text string) {
	m.push(toast{text: text, kind: kind, at: m.now})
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
