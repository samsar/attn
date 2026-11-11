package tui

import (
	"slices"
	"strings"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// keymap is every key the board takes, by binding: the daemon's (GET
// /v1/keys) over the board's built-in defaults, which apply alone until the
// daemon answers or when it serves no keys. Every key the board shows or
// takes comes from here.
type keymap struct {
	bindings []model.Binding
	// config is config.yaml as the daemon last read it; served means the
	// daemon serves keys.
	config model.ConfigFile
	served bool
}

// defaultKeymap is the default keys of the board's own bindings and of the
// actions.
func defaultKeymap(actions []model.Action) keymap {
	return keymap{bindings: keys.Defaults(actions)}
}

// servedKeymap is the daemon's keys over the defaults: each served binding
// replaces the board's, and unknown ones take no key here but their keys
// count as taken. Where a known binding acts is the board's call, since the
// board does the acting: an older daemon may serve narrower views (search in
// Archived only), so / on the board would do nothing and the typed word
// would be read as key presses.
func servedKeymap(served model.KeyMap, actions []model.Action) keymap {
	out := keys.Defaults(actions)
	for _, b := range served.Bindings {
		b = cleanBinding(b)
		if i := slices.IndexFunc(out, func(d model.Binding) bool { return d.Name == b.Name }); i >= 0 {
			b.Views = out[i].Views
			out[i] = b
		} else {
			out = append(out, b)
		}
	}
	config := served.Config
	config.Path = clean(config.Path)
	problems := make([]model.ConfigProblem, len(config.Problems))
	for i, p := range config.Problems {
		p.Message = clean(p.Message)
		problems[i] = p
	}
	config.Problems = problems
	return keymap{bindings: out, config: config, served: true}
}

// cleanBinding cleans every drawn string in b.
func cleanBinding(b model.Binding) model.Binding {
	cleanAll := func(s []string) []string {
		out := make([]string, len(s))
		for i, v := range s {
			out[i] = clean(v)
		}
		return out
	}
	b.Name, b.Label = clean(b.Name), clean(b.Label)
	b.Keys, b.Defaults = cleanAll(b.Keys), cleanAll(b.Defaults)
	b.Views = slices.Clone(b.Views)
	return b
}

// in is the binding that pressed belongs to in view, or "" for none.
func (k keymap) in(view model.KeyView, pressed string) string {
	for _, b := range k.bindings {
		if slices.Contains(b.Views, view) && slices.Contains(b.Keys, pressed) {
			return b.Name
		}
	}
	return ""
}

// binding is the binding named name, and whether there is one.
func (k keymap) binding(name string) (model.Binding, bool) {
	i := slices.IndexFunc(k.bindings, func(b model.Binding) bool { return b.Name == name })
	if i < 0 {
		return model.Binding{}, false
	}
	return k.bindings[i], true
}

// has reports whether pressed is one of binding name's keys.
func (k keymap) has(name, pressed string) bool {
	b, _ := k.binding(name)
	return slices.Contains(b.Keys, pressed)
}

// cap is binding name's first key as a key cap, or "" when it has none.
func (k keymap) cap(name string) string {
	if b, _ := k.binding(name); len(b.Keys) > 0 {
		return keys.Cap(b.Keys[0])
	}
	return ""
}

// caps is every key of binding name as key caps, or "–" for none.
func (k keymap) caps(name string) string {
	b, _ := k.binding(name)
	if len(b.Keys) == 0 {
		return "–"
	}
	out := make([]string, len(b.Keys))
	for i, key := range b.Keys {
		out[i] = keys.Cap(key)
	}
	return strings.Join(out, " ")
}

// pair is a hint: binding name's first key as a key cap, and label; none
// when it has no key.
func (k keymap) pair(name, label string) []string {
	if c := k.cap(name); c != "" {
		return []string{c, label}
	}
	return nil
}

// pairOf is a hint for two related bindings, like "[ ] previous · next":
// their first keys joined by sep, or the one that has a key; none if
// neither has.
func (k keymap) pairOf(a, b, sep, label string) []string {
	ca, cb := k.cap(a), k.cap(b)
	switch {
	case ca != "" && cb != "":
		return []string{ca + sep + cb, label}
	case ca != "" || cb != "":
		return []string{ca + cb, label}
	}
	return nil
}

// moves is a hint for two opposite moves, like "h/l ←/→": their keys joined
// by a slash, then their arrows too, so the arrows read as working; just
// the keys when neither has an arrow; none when neither has a key.
func (k keymap) moves(a, b string) []string {
	ka, arrowA := k.moveKeys(a)
	kb, arrowB := k.moveKeys(b)
	if ka == "" && kb == "" {
		return nil
	}
	return []string{slashed(ka, kb), slashed(arrowA, arrowB)}
}

// moveKeys is how a move hint names binding name's keys: the first non-arrow
// key (or the first key if all are arrows), and the first arrow besides;
// "" for whichever is missing.
func (k keymap) moveKeys(name string) (key, arrow string) {
	b, _ := k.binding(name)
	if len(b.Keys) == 0 {
		return "", ""
	}
	i := max(slices.IndexFunc(b.Keys, func(key string) bool { return !isArrow(key) }), 0)
	if j := slices.IndexFunc(b.Keys, isArrow); j >= 0 && j != i {
		arrow = keys.Cap(b.Keys[j])
	}
	return keys.Cap(b.Keys[i]), arrow
}

func isArrow(key string) bool {
	switch key {
	case "up", "down", "left", "right":
		return true
	}
	return false
}

// slashed is a and b joined by a slash, or whichever isn't "".
func slashed(a, b string) string {
	if a != "" && b != "" {
		return a + "/" + b
	}
	return a + b
}

// says is a phrase naming binding name's first key, like "D marks it done",
// or "" when it has none; for text that mentions a key in passing.
func (k keymap) says(name, does string) string {
	if c := k.cap(name); c != "" {
		return c + " " + does
	}
	return ""
}
