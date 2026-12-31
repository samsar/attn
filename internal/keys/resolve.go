package keys

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/samsar/attn/internal/model"
)

// Views lists every view a key acts in, in attn's display order.
var Views = []model.KeyView{
	model.KeyViewBoard, model.KeyViewAgents, model.KeyViewArchived, model.KeyViewAgent, model.KeyViewTranscript, model.KeyViewConversations, model.KeyViewEvents,
	model.KeyViewBackground, model.KeyViewKeys, model.KeyViewChief, model.KeyViewMemory, model.KeyViewHosts, model.KeyViewSearch,
	model.KeyViewLibrary,
}

// Pos is a 1-based line and column in config.yaml; zero means nowhere in
// particular.
type Pos struct{ Line, Column int }

// Entry is one binding config.yaml assigns keys to, with positions.
type Entry struct {
	Name string
	At   Pos
	Keys []Key
}

// Key is one key as config.yaml names it.
type Key struct {
	Name string
	At   Pos
}

// problem is one thing wrong, and where.
type problem struct {
	at  Pos
	msg string
}

// Resolve returns defaults with the entries' keys in place of theirs, or
// every problem with the entries, by position: an unknown or repeated
// name, a key attn doesn't accept, a reserved key, the key that answers the
// binding's own question, a key repeated in one binding, or a key two
// bindings take in one view. With any problem, the returned bindings must
// not be used.
func Resolve(defaults []model.Binding, entries []Entry) ([]model.Binding, []model.ConfigProblem) {
	out := make([]model.Binding, len(defaults))
	for i, b := range defaults {
		out[i] = defaulted(b)
	}
	set := map[string]Entry{}
	var problems []problem
	for _, e := range entries {
		i := slices.IndexFunc(out, func(b model.Binding) bool { return b.Name == e.Name })
		if i < 0 {
			problems = append(problems, problem{e.At, unknownName(e.Name, defaults)})
			continue
		}
		if first, twice := set[e.Name]; twice {
			problems = append(problems, problem{e.At, fmt.Sprintf("%s is given keys twice: on line %d, and here", e.Name, first.At.Line)})
			continue
		}
		set[e.Name] = e
		keys, ps := entryKeys(e)
		problems = append(problems, ps...)
		out[i].Keys, out[i].Yours = keys, !slices.Equal(keys, out[i].Defaults)
	}
	// Conflicts involving the entries' keys are problems too, whatever else
	// is wrong.
	for _, c := range Conflicts(out) {
		problems = append(problems, problem{c.at(set), c.String()})
	}
	slices.SortStableFunc(problems, func(a, b problem) int {
		return cmp.Or(cmp.Compare(a.at.Line, b.at.Line), cmp.Compare(a.at.Column, b.at.Column))
	})
	report := make([]model.ConfigProblem, len(problems))
	for i, p := range problems {
		report[i] = model.ConfigProblem{Line: p.at.Line, Column: p.at.Column, Message: p.msg}
	}
	return out, report
}

// entryKeys returns e's keys normalized, and their problems. A reserved
// key is dropped from the binding it always performs, which may list it.
func entryKeys(e Entry) ([]string, []problem) {
	keys := []string{}
	var problems []problem
	for _, k := range e.Keys {
		key, err := Parse(k.Name)
		switch {
		case err != nil:
			problems = append(problems, problem{k.At, e.Name + ": " + err.Error()})
		case Reserved(key) && alwaysHas[key] == e.Name:
		case Reserved(key):
			problems = append(problems, problem{k.At, e.Name + ": " + reservedWhy(key)})
		case answers[e.Name] == key:
			problems = append(problems, problem{k.At, e.Name + ": " + answersWhy(key)})
		case slices.Contains(keys, key):
			problems = append(problems, problem{k.At, fmt.Sprintf("%s: %s is given twice", e.Name, key)})
		default:
			keys = append(keys, key)
		}
	}
	return keys, problems
}

// reservedWhy says why no binding can take the reserved key.
func reservedWhy(key string) string {
	if key == CtrlC {
		return "ctrl+c always quits, so nothing else takes it"
	}
	return "esc always goes back, so nothing else takes it"
}

// answers maps a binding that asks before it acts, where nothing undoes
// it, to the key that says yes. The binding can't take that key: held down,
// it would answer its own question.
var answers = map[string]string{DestroyHost: "y", CallOffTask: "y"}

// answersWhy says why a binding can't take the key that answers it.
func answersWhy(key string) string { return key + " says yes to what it asks, so it can't ask it too" }

// gone maps bindings attn removed to what does their job now. A
// config.yaml still naming one is refused whole, as for any unknown name,
// so the problem says what to use instead.
var gone = map[string]string{
	"park_until":        "wait (Waiting on…), on a time, brings an agent back at it",
	"reply":             "go_to_tab (Enter) goes to the agent, to answer it there",
	"open_errand_agent": "open_chief_item opens what is selected in the chief's view",
	"fold_request":      "nothing folds in the chief's view any more: it shows a card at a time",
	"go_to_task":        "open_chief_item (Enter) goes to the task's agent, and open_task opens its page",
}

// Gone reports whether name is a removed binding, and what replaces it.
func Gone(name string) (string, bool) {
	instead, ok := gone[name]
	if !ok {
		return "", false
	}
	return name + " is gone: " + instead, true
}

// unknownName says config.yaml names a binding attn doesn't have, and
// which one it may mean.
func unknownName(name string, bindings []model.Binding) string {
	if name == model.ActionSeen || name == model.ActionUnread {
		return name + " takes no key: going to an agent, or opening it, marks it read"
	}
	if msg, ok := Gone(name); ok {
		return msg + "; take this line out"
	}
	msg := fmt.Sprintf("there is no %q to give keys to", name)
	if near := nearest(name, bindings); near != "" {
		msg += "; did you mean " + near + "?"
	}
	return msg + " (attn keys lists them all)"
}

// nearest returns the binding name closest to name, spelled differently or
// within two edits (one for a short name), or "".
func nearest(name string, bindings []model.Binding) string {
	norm := strings.ToLower(strings.NewReplacer("-", "_", " ", "_").Replace(name))
	best, bestDist := "", min(max(len(norm)/3, 1), 2)+1
	for _, b := range bindings {
		if b.Name == norm {
			return b.Name
		}
		if d := distance(norm, b.Name); d < bestDist {
			best, bestDist = b.Name, d
		}
	}
	return best
}

// distance is the Levenshtein distance between a and b.
func distance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

// Conflict is a key bound twice in one view: the bindings sharing it and
// the views where they do.
type Conflict struct {
	Key      string
	Bindings []model.Binding
	Views    []model.KeyView
}

func (c Conflict) String() string { return c.Key + " is " + c.shared() }

// Bound describes the conflict as a change would leave it: "x bound to
// both Park and Drop on the board".
func (c Conflict) Bound() string { return c.Key + " bound to " + c.shared() }

// shared names the bindings sharing the key, and where: "both Park and
// Drop on the board".
func (c Conflict) shared() string {
	labels := make([]string, len(c.Bindings))
	for i, b := range c.Bindings {
		labels[i] = b.Label
	}
	both := ""
	if len(labels) == 2 {
		both = "both "
	}
	return both + joinWords(labels) + " " + ViewsWords(c.Views)
}

// at returns where config.yaml last gives the conflict's key among the
// entries in set, or nowhere (two defaults sharing it).
func (c Conflict) at(set map[string]Entry) Pos {
	var at Pos
	for _, b := range c.Bindings {
		for _, k := range set[b.Name].Keys {
			if key, err := Parse(k.Name); err == nil && key == c.Key && after(k.At, at) {
				at = k.At
			}
		}
	}
	return at
}

func after(a, b Pos) bool { return a.Line > b.Line || a.Line == b.Line && a.Column > b.Column }

// Conflicts returns every key bound twice in one view, by key, each with
// the views where the same bindings share it.
func Conflicts(bindings []model.Binding) []Conflict {
	var out []Conflict
	for _, v := range Views {
		byKey := map[string][]model.Binding{}
		var order []string
		for _, b := range bindings {
			if !slices.Contains(b.Views, v) {
				continue
			}
			for _, k := range b.Keys {
				if byKey[k] == nil {
					order = append(order, k)
				}
				byKey[k] = append(byKey[k], b)
			}
		}
		for _, k := range order {
			if len(byKey[k]) < 2 {
				continue
			}
			i := slices.IndexFunc(out, func(c Conflict) bool { return c.Key == k && sameNames(c.Bindings, byKey[k]) })
			if i < 0 {
				out = append(out, Conflict{Key: k, Bindings: byKey[k]})
				i = len(out) - 1
			}
			out[i].Views = append(out[i].Views, v)
		}
	}
	return out
}

func sameNames(a, b []model.Binding) bool {
	return slices.EqualFunc(a, b, func(x, y model.Binding) bool { return x.Name == y.Name })
}

// ViewWords names a view for a sentence: "on the board", "in Archived".
func ViewWords(v model.KeyView) string {
	switch v {
	case model.KeyViewBoard:
		return "on the board"
	case model.KeyViewArchived:
		return "in Archived"
	case model.KeyViewAgents:
		return "in Agents"
	case model.KeyViewAgent:
		return "on an agent's Overview"
	case model.KeyViewTranscript:
		return "on a transcript"
	case model.KeyViewConversations:
		return "on an agent's Conversations"
	case model.KeyViewEvents:
		return "on an agent's Events"
	case model.KeyViewBackground:
		return "on an agent's Background"
	case model.KeyViewKeys:
		return "in the keys"
	case model.KeyViewChief:
		return "in the chief's view"
	case model.KeyViewMemory:
		return "in the chief's memory"
	case model.KeyViewHosts:
		return "in Hosts"
	case model.KeyViewSearch:
		return "in Search"
	case model.KeyViewLibrary:
		return "in the library"
	}
	return "in " + string(v)
}

// ViewsWords names views for a sentence: "on the board and in Archived".
// An agent's view on all its tabs counts as one.
func ViewsWords(views []model.KeyView) string {
	whole := !slices.ContainsFunc(InAgent, func(v model.KeyView) bool { return !slices.Contains(views, v) })
	words := make([]string, 0, len(views))
	for _, v := range views {
		switch {
		case whole && v == model.KeyViewAgent:
			words = append(words, "in an agent's view")
		case whole && slices.Contains(InAgent, v):
		default:
			words = append(words, ViewWords(v))
		}
	}
	return joinWords(words)
}

// joinWords joins words as "a, b and c".
func joinWords(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// Use is another binding that has a key, in the views where that matters.
type Use struct {
	Binding model.Binding
	Views   []model.KeyView
}

func (u Use) String() string { return u.Binding.Label + " " + ViewsWords(u.Views) }

// Taken returns every other binding with key in a view where binding name
// acts.
func Taken(bindings []model.Binding, name, key string) []Use {
	b, ok := find(bindings, name)
	if !ok {
		return nil
	}
	var out []Use
	for _, o := range bindings {
		if o.Name == name || !slices.Contains(o.Keys, key) {
			continue
		}
		var views []model.KeyView
		for _, v := range Views {
			if slices.Contains(b.Views, v) && slices.Contains(o.Views, v) {
				views = append(views, v)
			}
		}
		if len(views) > 0 {
			out = append(out, Use{Binding: o, Views: views})
		}
	}
	return out
}

// ErrRebind means a binding can't take the given key; the error says why.
var ErrRebind = errors.New("can't rebind")

// Rebinding returns what giving binding name key as its first changes:
// name's keys, minus its unshifted ones (the chief's `), and, when one
// other binding has key where name acts, that binding's keys, which take
// name's old first key in its place (or lose key if name had none); other
// is that swap's binding. It fails with ErrRebind for a reserved key, the
// key that answers name's question, a key name already has first, a key two others have, or a swap that would
// bind another key twice.
func Rebinding(bindings []model.Binding, name, key string) (set map[string][]string, other *Use, err error) {
	b, ok := find(bindings, name)
	switch {
	case !ok:
		return nil, nil, fmt.Errorf("%w: there is no %q", ErrRebind, name)
	case Reserved(key):
		return nil, nil, fmt.Errorf("%w: %s", ErrRebind, reservedWhy(key))
	case answers[name] == key:
		return nil, nil, fmt.Errorf("%w: %s", ErrRebind, answersWhy(key))
	case len(b.Keys) > 0 && b.Keys[0] == key:
		return nil, nil, fmt.Errorf("%w: %s is already %s's key", ErrRebind, key, b.Label)
	}
	kept := slices.DeleteFunc(slices.Clone(b.Keys), func(k string) bool { return slices.Contains(unshifted[name], k) })
	set = map[string][]string{name: withFirst(kept, key)}
	switch uses := Taken(bindings, name, key); len(uses) {
	case 0:
	case 1:
		other = &uses[0]
		set[other.Binding.Name] = swapped(other.Binding.Keys, key, b.Keys)
	default:
		words := make([]string, len(uses))
		for i, u := range uses {
			words[i] = u.String()
		}
		return nil, nil, fmt.Errorf("%w: %s is already %s: pick another key", ErrRebind, key, joinWords(words))
	}
	if conflicts := Conflicts(With(bindings, set, nil)); len(conflicts) > 0 {
		return nil, nil, fmt.Errorf("%w: that would leave %s", ErrRebind, conflicts[0].Bound())
	}
	return set, other, nil
}

// ErrReset means a binding can't return to its defaults; the error says
// why.
var ErrReset = errors.New("can't reset")

// Resetting returns the bindings that restoring name's defaults resets:
// name alone when that binds no key twice; or name plus the one other
// binding now holding one of its defaults (key, the first such), when
// restoring that one too binds no key twice, undoing a swap. Otherwise it
// fails with ErrReset, saying what name's defaults would conflict with.
func Resetting(bindings []model.Binding, name string) (reset []string, key string, err error) {
	if _, ok := find(bindings, name); !ok {
		return nil, "", fmt.Errorf("%w: there is no %q", ErrReset, name)
	}
	conflicts := Conflicts(With(bindings, nil, []string{name}))
	if len(conflicts) == 0 {
		return []string{name}, "", nil
	}
	if other, ok := soleOther(conflicts, name); ok && len(Conflicts(With(bindings, nil, []string{name, other}))) == 0 {
		return []string{name, other}, conflicts[0].Key, nil
	}
	return nil, "", fmt.Errorf("%w: default would leave %s: rebind the other first", ErrReset, conflicts[0].Bound())
}

// soleOther returns the one binding every conflict pairs name with, if
// there is one; there is none if a conflict leaves name out or involves
// three bindings.
func soleOther(conflicts []Conflict, name string) (string, bool) {
	other := ""
	for _, c := range conflicts {
		i := slices.IndexFunc(c.Bindings, func(b model.Binding) bool { return b.Name == name })
		if i < 0 || len(c.Bindings) != 2 {
			return "", false
		}
		o := c.Bindings[1-i].Name
		if other != "" && o != other {
			return "", false
		}
		other = o
	}
	return other, other != ""
}

// withFirst returns keys with key first, in place of the old first, and
// nowhere else.
func withFirst(keys []string, key string) []string {
	rest := []string{}
	if len(keys) > 1 {
		rest = keys[1:]
	}
	rest = slices.DeleteFunc(slices.Clone(rest), func(k string) bool { return k == key })
	return append([]string{key}, rest...)
}

// swapped returns keys with key replaced by from's first key, or removed
// when from is empty or keys already has that key.
func swapped(keys []string, key string, from []string) []string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		switch {
		case k != key:
			out = append(out, k)
		case len(from) > 0 && !slices.Contains(keys, from[0]):
			out = append(out, from[0])
		}
	}
	return out
}

// With returns bindings with set's keys in place of theirs, and reset's
// restored to their defaults.
func With(bindings []model.Binding, set map[string][]string, reset []string) []model.Binding {
	out := make([]model.Binding, len(bindings))
	for i, b := range bindings {
		b.Keys = slices.Clone(b.Keys)
		if keys, ok := set[b.Name]; ok {
			b.Keys = slices.Clone(keys)
		}
		if slices.Contains(reset, b.Name) {
			b.Keys = slices.Clone(b.Defaults)
		}
		b.Yours = !slices.Equal(b.Keys, b.Defaults)
		out[i] = b
	}
	return out
}

// In returns the bindings that act in view, in order.
func In(bindings []model.Binding, view model.KeyView) []model.Binding {
	var out []model.Binding
	for _, b := range bindings {
		if slices.Contains(b.Views, view) {
			out = append(out, b)
		}
	}
	return out
}

// Free returns every key attn accepts that no binding has in view, in
// Universe order.
func Free(bindings []model.Binding, view model.KeyView) []string {
	used := map[string]bool{}
	for _, b := range In(bindings, view) {
		for _, k := range b.Keys {
			used[k] = true
		}
	}
	return slices.DeleteFunc(Universe(), func(k string) bool { return used[k] })
}

func find(bindings []model.Binding, name string) (model.Binding, bool) {
	i := slices.IndexFunc(bindings, func(b model.Binding) bool { return b.Name == name })
	if i < 0 {
		return model.Binding{}, false
	}
	return bindings[i], true
}
