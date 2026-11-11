package settings

import (
	"bytes"
	"fmt"
	"strings"
)

// Hook is one command hook: the event it runs on, its command, whether
// Claude runs it in the background, and how long Claude waits for it.
type Hook struct {
	Event   string
	Command string
	Async   bool
	// Timeout is in seconds; zero leaves it to Claude.
	Timeout int
}

// group is how a Hook is installed: in a matcher group of its own that
// matches everything.
type group struct {
	Hooks []entry `json:"hooks"`
}

type entry struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Async   bool   `json:"async,omitempty"`
	Timeout int    `json:"timeout,omitempty"`
}

func groupOf(h Hook) group {
	return group{Hooks: []entry{{Type: "command", Command: h.Command, Async: h.Async, Timeout: h.Timeout}}}
}

// AddHooks adds each hook doc doesn't already run, as its own group at the
// end of its event's list, creating the list and hooks object if missing.
// Every other byte of doc stays in place. An empty doc is an empty object.
func AddHooks(doc []byte, hooks []Hook) ([]byte, error) {
	if len(bytes.TrimSpace(doc)) == 0 {
		doc = []byte("{}\n")
	}
	root, err := parse(doc)
	if err != nil {
		return nil, err
	}
	l := layoutOf(doc, root)
	_, obj := root.member("hooks")
	if obj == nil {
		return addHooksObject(doc, root, hooks, l)
	}
	if obj.kind != '{' {
		return nil, fmt.Errorf("%w: its hooks aren't an object", ErrNotSettings)
	}
	var (
		edits   []edit
		members []string
	)
	memberIndent := itemIndent(doc, obj, l)
	for _, h := range hooks {
		_, list := obj.member(h.Event)
		switch {
		case list == nil:
			text, err := render([]group{groupOf(h)}, memberIndent, l)
			if err != nil {
				return nil, err
			}
			member, err := memberText(h.Event, text, l)
			if err != nil {
				return nil, err
			}
			members = append(members, member)
		case list.kind != '[':
			return nil, fmt.Errorf("%w: its %s hooks aren't a list", ErrNotSettings, h.Event)
		case runs(list, h.Command):
		default:
			text, err := render(groupOf(h), itemIndent(doc, list, l), l)
			if err != nil {
				return nil, err
			}
			edits = append(edits, appendItem(doc, list, text, l))
		}
	}
	if len(members) > 0 {
		edits = append(edits, appendItem(doc, obj, strings.Join(members, separator(memberIndent, l)), l))
	}
	return apply(doc, edits), nil
}

// addHooksObject adds a hooks object holding hooks to root, which has none.
func addHooksObject(doc []byte, root *node, hooks []Hook, l layout) ([]byte, error) {
	byEvent := map[string][]group{}
	for _, h := range hooks {
		byEvent[h.Event] = append(byEvent[h.Event], groupOf(h))
	}
	indent := itemIndent(doc, root, l)
	text, err := render(byEvent, indent, l)
	if err != nil {
		return nil, err
	}
	member, err := memberText("hooks", text, l)
	if err != nil {
		return nil, err
	}
	return apply(doc, []edit{appendItem(doc, root, member, l)}), nil
}

// RemoveHooks deletes every command hook whose command ours matches, along
// with any group, event list or hooks object left empty. Every other byte
// stays in place, so removing what AddHooks added restores the original.
func RemoveHooks(doc []byte, ours func(command string) bool) ([]byte, error) {
	if len(bytes.TrimSpace(doc)) == 0 {
		return doc, nil
	}
	// Each pass removes one hook, or the container it leaves empty; a settings
	// file holds a few dozen at most.
	for range 1 << 12 {
		root, err := parse(doc)
		if err != nil {
			return nil, err
		}
		e, found := nextRemoval(doc, root, ours)
		if !found {
			return doc, nil
		}
		doc = apply(doc, []edit{e})
	}
	return nil, fmt.Errorf("%w: too many attn hooks to remove", ErrNotSettings)
}

// nextRemoval returns the edit that removes the first of attn's hooks in
// root, together with the outermost container left holding nothing else.
func nextRemoval(doc []byte, root *node, ours func(string) bool) (edit, bool) {
	hi, obj := root.member("hooks")
	if obj == nil || obj.kind != '{' {
		return edit{}, false
	}
	for mi, m := range obj.items {
		list := m.val
		if list.kind != '[' {
			continue
		}
		for gi, g := range list.items {
			for ei, e := range hooksOf(g.val) {
				if !isOurs(e.val, ours) {
					continue
				}
				_, entries := g.val.member("hooks")
				switch {
				case len(entries.items) > 1:
					return removeItem(doc, entries, ei), true
				case len(list.items) > 1:
					return removeItem(doc, list, gi), true
				case len(obj.items) > 1:
					return removeItem(doc, obj, mi), true
				}
				return removeItem(doc, root, hi), true
			}
		}
	}
	return edit{}, false
}

// Report is what a settings file says of attn's hooks.
type Report struct {
	// Events lists the events that run one of attn's hooks, in file order.
	Events []string
	// Disabled: disableAllHooks turns every hook off.
	Disabled bool
}

// Inspect reports which events in doc run a hook whose command ours
// matches, and whether hooks are turned off.
func Inspect(doc []byte, ours func(command string) bool) (Report, error) {
	var r Report
	if len(bytes.TrimSpace(doc)) == 0 {
		return r, nil
	}
	root, err := parse(doc)
	if err != nil {
		return Report{}, err
	}
	if _, v := root.member("disableAllHooks"); v != nil {
		r.Disabled = string(doc[v.start:v.end]) == "true"
	}
	_, obj := root.member("hooks")
	if obj == nil || obj.kind != '{' {
		return r, nil
	}
	for _, m := range obj.items {
		if m.val.kind == '[' && runsAny(m.val, ours) {
			r.Events = append(r.Events, m.key)
		}
	}
	return r, nil
}

// runs reports whether list, an event's groups, runs command.
func runs(list *node, command string) bool {
	return runsAny(list, func(c string) bool { return c == command })
}

func runsAny(list *node, ours func(string) bool) bool {
	for _, g := range list.items {
		for _, e := range hooksOf(g.val) {
			if isOurs(e.val, ours) {
				return true
			}
		}
	}
	return false
}

// hooksOf returns a group's hooks, or none when it isn't an object with a
// hooks list.
func hooksOf(g *node) []item {
	if g.kind != '{' {
		return nil
	}
	if _, entries := g.member("hooks"); entries != nil && entries.kind == '[' {
		return entries.items
	}
	return nil
}

// isOurs reports whether e is a command hook whose command ours matches.
func isOurs(e *node, ours func(string) bool) bool {
	return e.kind == '{' && e.stringMember("type") == "command" && ours(e.stringMember("command"))
}

func itemIndent(doc []byte, c *node, l layout) string {
	if !l.pretty {
		return ""
	}
	if len(c.items) > 0 {
		return indentAt(doc, c.items[len(c.items)-1].start)
	}
	return indentAt(doc, c.start) + l.unit
}

// memberText renders a member named key whose value is text.
func memberText(key, text string, l layout) (string, error) {
	k, err := render(key, "", layout{})
	if err != nil {
		return "", err
	}
	if l.pretty {
		return k + ": " + text, nil
	}
	return k + ":" + text, nil
}

func separator(indent string, l layout) string {
	if !l.pretty {
		return ","
	}
	return ",\n" + indent
}
