package config

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/samsar/attn/internal/keys"
)

// ErrCantEdit means config.yaml is written in a way attn doesn't edit line
// by line, such as keys: in braces. Nothing is written; the error says how
// to write it so attn can.
var ErrCantEdit = errors.New("attn can't change config.yaml as it is written")

// plainKey is a key YAML reads back as itself unquoted, in a list too.
var plainKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+_-]*$`)

// oddBreak matches line breaks YAML honors but line editing doesn't: a
// lone \r, NEL, or U+2028/U+2029. With one, the parser's line numbers
// differ from the editor's.
var oddBreak = regexp.MustCompile("\r([^\n]|$)|\u0085|\u2028|\u2029")

// errOddBreaks means config.yaml has line breaks line editing can't
// follow (oddBreak).
var errOddBreaks = fmt.Errorf("%w: it has line breaks other than \\n and \\r\\n; save it with \\n line breaks, then attn can change it", ErrCantEdit)

// yamlWords are words YAML (1.1, which some readers still follow) reads as
// something other than a string.
var yamlWords = []string{"y", "n", "yes", "no", "on", "off", "true", "false", "null"}

// Edit returns config.yaml's data with each binding in set given its keys
// and each in remove dropped from keys:, so it takes its defaults. Only
// those bindings' lines change: a one-line entry keeps its comment and
// spacing, a multi-line one becomes one line, and new entries go after the
// last, or under a new keys: at the end. data must parse without
// problems. The result is parsed back and must give the requested keys, or
// Edit fails with ErrCantEdit.
func Edit(data []byte, set map[string][]string, remove []string) ([]byte, error) {
	before, problems := Parse(data)
	if len(problems) > 0 {
		return nil, fmt.Errorf("%w: line %d: %s", ErrCantEdit, problems[0].Line, problems[0].Message)
	}
	if oddBreak.Match(data) {
		return nil, errOddBreaks
	}
	l, err := layoutOf(data)
	if err != nil {
		return nil, err
	}
	var edits []lineEdit
	for _, name := range remove {
		if e, ok := l.entry(name); ok {
			edits = append(edits, lineEdit{from: e.start, to: e.end})
		}
	}
	var added []string
	for _, name := range slices.Sorted(maps.Keys(set)) {
		value := render(set[name])
		switch e, ok := l.entry(name); {
		case !ok:
			added = append(added, l.indent+name+": "+value+"\n")
		case e.inLine:
			line := l.lines[e.start]
			edits = append(edits, lineEdit{from: e.start, to: e.start, text: []string{line[:e.valueFrom] + value + line[e.valueTo:]}})
		default:
			edits = append(edits, lineEdit{from: e.start, to: e.end, text: []string{l.indent + name + ": " + value + "\n"}})
		}
	}
	if len(added) > 0 {
		edits = append(edits, l.addition(added))
	}
	out := apply(l.lines, edits)
	if err := check(out, before, set, remove); err != nil {
		return nil, err
	}
	return out, nil
}

// layout locates config.yaml's keys: section and its entries, by line.
type layout struct {
	lines []string // each with its line break; the last may have none
	// entries are keys:'s entries in order; indent is theirs.
	entries []entrySpan
	indent  string
	// insertAt is the line new entries go before; with header set there
	// is no keys: yet, and one is added at the end.
	insertAt int
	header   bool
}

// entrySpan locates one keys: entry: its 0-based lines, start to end,
// excluding following blank and comment lines, and for a one-line entry,
// where its value is.
type entrySpan struct {
	name               string
	start, end         int
	inLine             bool
	valueFrom, valueTo int
}

func (l layout) entry(name string) (entrySpan, bool) {
	i := slices.IndexFunc(l.entries, func(e entrySpan) bool { return e.name == name })
	if i < 0 {
		return entrySpan{}, false
	}
	return l.entries[i], true
}

// addition returns the edit adding lines as new keys: entries, or adding
// keys: with them at the end when there is none.
func (l layout) addition(lines []string) lineEdit {
	if l.header {
		return l.insert(len(l.lines), slices.Concat([]string{keysSetting + ":\n"}, lines))
	}
	return l.insert(l.insertAt, lines)
}

// insert returns the edit putting text before 0-based line at, adding a
// line break first when appending after a last line without one.
func (l layout) insert(at int, text []string) lineEdit {
	if at == len(l.lines) && at > 0 && !strings.HasSuffix(l.lines[at-1], "\n") {
		text = slices.Clone(text)
		text[0] = "\n" + text[0]
	}
	return lineEdit{from: at, to: at - 1, text: text}
}

// layoutOf locates keys: and its entries in data.
func layoutOf(data []byte) (layout, error) {
	l := layout{lines: splitLines(string(data)), indent: "  ", header: true}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return layout{}, fmt.Errorf("%w: %w", ErrCantEdit, err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return l, nil
	}
	root := doc.Content[0]
	if root.Style&yaml.FlowStyle != 0 {
		return layout{}, fmt.Errorf("%w: it is written in braces; write each setting on a line of its own", ErrCantEdit)
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		name, value := root.Content[i], root.Content[i+1]
		if name.Value != keysSetting {
			continue
		}
		limit := len(l.lines)
		if i+2 < len(root.Content) {
			limit = root.Content[i+2].Line - 1
		}
		return l.inKeys(name, value, limit)
	}
	return l, nil
}

// inKeys returns l with the entries of keys:'s value, ending before limit.
func (l layout) inKeys(name, value *yaml.Node, limit int) (layout, error) {
	l.header = false
	if isNull(value) {
		if rest := afterColon(l.lines[name.Line-1]); rest != "" && !strings.HasPrefix(rest, "#") {
			return layout{}, fmt.Errorf("%w: keys: has %s after it; write it with nothing after it, and each key on a line of its own below", ErrCantEdit, rest)
		}
		l.indent = strings.Repeat(" ", name.Column-1) + "  "
		l.insertAt = name.Line
		return l, nil
	}
	if value.Style&yaml.FlowStyle != 0 {
		return layout{}, fmt.Errorf("%w: keys: is written in braces; write each key on a line of its own, then attn can change them", ErrCantEdit)
	}
	for i := 0; i+1 < len(value.Content); i += 2 {
		k, v := value.Content[i], value.Content[i+1]
		next := limit
		if i+2 < len(value.Content) {
			next = value.Content[i+2].Line - 1
		}
		e := entrySpan{name: k.Value, start: k.Line - 1, end: l.lastContent(k.Line-1, next)}
		if e.end == e.start && v.Line == k.Line {
			e.inLine = true
			e.valueFrom, e.valueTo = valueSpan(l.lines[e.start], v)
		}
		l.entries = append(l.entries, e)
	}
	l.indent = strings.Repeat(" ", value.Content[0].Column-1)
	l.insertAt = l.entries[len(l.entries)-1].end + 1
	return l, nil
}

// lastContent returns the last non-blank, non-comment line from start
// before limit; anything after it belongs to the next entry.
func (l layout) lastContent(start, limit int) int {
	end := start
	for i := start + 1; i < limit && i < len(l.lines); i++ {
		if t := strings.TrimSpace(l.lines[i]); t != "" && !strings.HasPrefix(t, "#") {
			end = i
		}
	}
	return end
}

// valueSpan returns the byte span of a one-line value v in line, from its
// column to its comment or the line's end, trailing spaces excluded.
func valueSpan(line string, v *yaml.Node) (from, to int) {
	from = runeOffset(line, v.Column-1)
	body := strings.TrimRight(line, "\r\n")
	to = len(body)
	if c := v.LineComment; c != "" {
		if i := strings.LastIndex(body, c); i >= from {
			to = i
		}
	}
	return from, from + len(strings.TrimRight(body[from:to], " \t"))
}

// runeOffset returns the byte offset of rune n in s.
func runeOffset(s string, n int) int {
	off := 0
	for range n {
		_, size := utf8.DecodeRuneInString(s[off:])
		off += size
	}
	return off
}

// afterColon returns what follows a key's colon on its line, trimmed.
func afterColon(line string) string {
	_, rest, _ := strings.Cut(line, ":")
	return strings.TrimSpace(rest)
}

// render writes keys as config.yaml does: a lone key, or a bracketed list,
// quoting any YAML would read otherwise.
func render(ks []string) string {
	if len(ks) == 1 {
		return scalar(ks[0])
	}
	quoted := make([]string, len(ks))
	for i, k := range ks {
		quoted[i] = scalar(k)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func scalar(k string) string {
	if plainKey.MatchString(k) && !slices.Contains(yamlWords, strings.ToLower(k)) {
		return k
	}
	return strconv.Quote(k)
}

// lineEdit replaces 0-based lines from through to (to < from inserts)
// with text.
type lineEdit struct {
	from, to int
	text     []string
}

// apply applies non-overlapping edits to lines.
func apply(lines []string, edits []lineEdit) []byte {
	out := slices.Clone(lines)
	slices.SortFunc(edits, func(a, b lineEdit) int { return b.from - a.from })
	for _, e := range edits {
		out = slices.Concat(out[:e.from], e.text, out[e.to+1:])
	}
	return []byte(strings.Join(out, ""))
}

// splitLines splits s into lines, each keeping its line break.
func splitLines(s string) []string {
	lines := strings.SplitAfter(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// check parses out and fails unless it equals before with set and remove
// applied, the settings unchanged: the edit did what was asked and nothing
// else.
func check(out []byte, before File, set map[string][]string, remove []string) error {
	after, err := readBack(out)
	if err != nil {
		return err
	}
	want := entryKeys(before.Keys)
	for _, name := range remove {
		delete(want, name)
	}
	maps.Copy(want, set)
	if got := entryKeys(after.Keys); !maps.EqualFunc(got, want, slices.Equal) || !sameSettings(after, before, "") {
		return errNotAsMade
	}
	return nil
}

// errNotAsMade means an edit didn't read back as made.
var errNotAsMade = fmt.Errorf("%w: the change didn't read back as made; change config.yaml by hand", ErrCantEdit)

// readBack parses an edit's output, returning ErrCantEdit if it has a
// problem.
func readBack(out []byte) (File, error) {
	after, problems := Parse(out)
	if len(problems) > 0 {
		return File{}, fmt.Errorf("%w: the change would leave line %d reading: %s", ErrCantEdit, problems[0].Line, problems[0].Message)
	}
	return after, nil
}

// EditSetting returns config.yaml's data with setting name (one of
// wordSettings) set to value. Only its line changes, keeping its comment
// and spacing; a multi-line one becomes one line; a missing one is
// appended. A file already giving that value, even by default, is left
// alone. data must parse without problems. The result is parsed back and
// must give the new value with every key and other setting unchanged, or
// EditSetting fails with ErrCantEdit.
func EditSetting(data []byte, name, value string) ([]byte, error) {
	before, problems := Parse(data)
	switch {
	case len(problems) > 0:
		return nil, fmt.Errorf("%w: line %d: %s", ErrCantEdit, problems[0].Line, problems[0].Message)
	case before.setting(name) == value:
		return data, nil
	case oddBreak.Match(data):
		return nil, errOddBreaks
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCantEdit, err)
	}
	l := layout{lines: splitLines(string(data))}
	edit, err := l.settingEdit(&doc, name, value)
	if err != nil {
		return nil, err
	}
	out := apply(l.lines, []lineEdit{edit})
	after, err := readBack(out)
	if err != nil {
		return nil, err
	}
	if after.setting(name) != value || !sameSettings(after, before, name) ||
		!maps.EqualFunc(entryKeys(after.Keys), entryKeys(before.Keys), slices.Equal) {
		return nil, errNotAsMade
	}
	return out, nil
}

// settingEdit returns the edit giving setting name value in doc: its value
// replaced on a line of its own, or a new line at the end, indented like
// the file's settings.
func (l layout) settingEdit(doc *yaml.Node, name, value string) (lineEdit, error) {
	line := name + ": " + value + "\n"
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode || len(doc.Content[0].Content) == 0 {
		return l.insert(len(l.lines), []string{line}), nil
	}
	root := doc.Content[0]
	if root.Style&yaml.FlowStyle != 0 {
		return lineEdit{}, fmt.Errorf("%w: it is written in braces; write each setting on a line of its own", ErrCantEdit)
	}
	line = strings.Repeat(" ", root.Content[0].Column-1) + line
	for i := 0; i+1 < len(root.Content); i += 2 {
		k, v := root.Content[i], root.Content[i+1]
		if k.Value != name {
			continue
		}
		limit := len(l.lines)
		if i+2 < len(root.Content) {
			limit = root.Content[i+2].Line - 1
		}
		start := k.Line - 1
		end := l.lastContent(start, limit)
		if end == start && v.Line == k.Line {
			text := l.lines[start]
			from, to := valueSpan(text, v)
			return lineEdit{from: start, to: start, text: []string{text[:from] + value + text[to:]}}, nil
		}
		return lineEdit{from: start, to: end, text: []string{line}}, nil
	}
	return l.insert(len(l.lines), []string{line}), nil
}

// sameSettings reports whether a and b agree on every wordSettings value
// but skip, and on harnesses, hosts and providers.
func sameSettings(a, b File, skip string) bool {
	for _, name := range wordSettings {
		if name != skip && a.setting(name) != b.setting(name) {
			return false
		}
	}
	return a.Harnesses.Equal(b.Harnesses) && slices.EqualFunc(a.Hosts, b.Hosts, Host.same) && a.Providers.HandsOff == b.Providers.HandsOff &&
		slices.Equal(a.Providers.Blocks, b.Providers.Blocks)
}

// entryKeys maps each entry's name to its keys.
func entryKeys(entries []keys.Entry) map[string][]string {
	out := make(map[string][]string, len(entries))
	for _, e := range entries {
		names := make([]string, len(e.Keys))
		for i, k := range e.Keys {
			names[i] = k.Name
		}
		out[e.Name] = names
	}
	return out
}

// EditHosts returns config.yaml's data with host h in hosts: as name, or,
// with h nil, the host named name dropped. Only that host's lines change:
// a dropped host's lines go, a host replaced is written where it was, and
// an added one goes after the last host, indented as they are, or under a
// new hosts: at the end. data must parse without problems, and hosts: be
// written in blocks, not braces. The result is parsed back and must give
// the hosts asked for, with every other setting and key as it was, or
// EditHosts fails with ErrCantEdit. An ssh host is written with its ssh:,
// a provider's with its provider:, machine: and any ssh:; exec hosts and
// idle: are written by hand.
func EditHosts(data []byte, name string, h *Host) ([]byte, error) {
	before, problems := Parse(data)
	switch {
	case len(problems) > 0:
		return nil, fmt.Errorf("%w: line %d: %s", ErrCantEdit, problems[0].Line, problems[0].Message)
	case oddBreak.Match(data):
		return nil, errOddBreaks
	}
	want := slices.Clone(before.Hosts)
	i := slices.IndexFunc(want, func(x Host) bool { return x.Name == name })
	switch {
	case h == nil && i < 0:
		return data, nil
	case h == nil:
		want = slices.Delete(want, i, i+1)
	case i < 0:
		want = append(want, written(*h))
	default:
		want[i] = written(*h)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCantEdit, err)
	}
	l := layout{lines: splitLines(string(data))}
	edit, err := l.hostsEdit(&doc, name, h)
	if err != nil {
		return nil, err
	}
	out := apply(l.lines, []lineEdit{edit})
	after, err := readBack(out)
	if err != nil {
		return nil, err
	}
	expected := before
	expected.Hosts = want
	if !sameSettings(after, expected, "") || after.Chief != before.Chief || !maps.EqualFunc(entryKeys(after.Keys), entryKeys(before.Keys), slices.Equal) {
		return nil, errNotAsMade
	}
	return out, nil
}

// written is h as EditHosts writes it, and so reads it back: a provider's
// host keeps its machine as idle: says by default.
func written(h Host) Host {
	h.Exec, h.Idle = nil, Idle{}
	if h.Provider != "" {
		h.Idle = Idle{Policy: IdleKeep}
	}
	return h
}

// RestoreHost rolls back a move after other hosts changed. Only replace
// the exact lines the move wrote. Keep the old comments and idle policy.
func RestoreHost(data, before []byte, moved Host) ([]byte, error) {
	entry := func(input []byte) ([]string, lineEdit, error) {
		file, err := readBack(input)
		if err != nil {
			return nil, lineEdit{}, err
		}
		if !slices.ContainsFunc(file.Hosts, func(h Host) bool { return h.Name == moved.Name }) {
			return nil, lineEdit{}, fmt.Errorf("config.yaml no longer names %s", moved.Name)
		}
		var doc yaml.Node
		if err := yaml.Unmarshal(input, &doc); err != nil {
			return nil, lineEdit{}, err
		}
		l := layout{lines: splitLines(string(input))}
		e, err := l.hostsEdit(&doc, moved.Name, &moved)
		return l.lines, e, err
	}
	lines, e, err := entry(data)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(lines[e.from:e.to+1], e.text) {
		return nil, fmt.Errorf("%s changed since attn edited config.yaml, so attn leaves it", moved.Name)
	}
	original, old, err := entry(before)
	if err != nil {
		return nil, err
	}
	e.text = original[old.from : old.to+1]
	// A host that was last may now have another entry below it.
	if last := len(e.text) - 1; e.to+1 < len(lines) && !strings.HasSuffix(e.text[last], "\n") {
		e.text[last] += "\n"
	}
	out := apply(lines, []lineEdit{e})
	if _, err := readBack(out); err != nil {
		return nil, err
	}
	return out, nil
}

// hostsEdit returns the edit adding h to hosts: in doc, or dropping host
// name with h nil.
func (l layout) hostsEdit(doc *yaml.Node, name string, h *Host) (lineEdit, error) {
	var root *yaml.Node
	if len(doc.Content) > 0 && doc.Content[0].Kind == yaml.MappingNode {
		root = doc.Content[0]
	}
	if root != nil && root.Style&yaml.FlowStyle != 0 {
		return lineEdit{}, fmt.Errorf("%w: it is written in braces; write each setting on a line of its own", ErrCantEdit)
	}
	indent := ""
	if root != nil && len(root.Content) > 0 {
		indent = strings.Repeat(" ", root.Content[0].Column-1)
	}
	for i := 0; root != nil && i+1 < len(root.Content); i += 2 {
		k, v := root.Content[i], root.Content[i+1]
		if k.Value != hostsSetting {
			continue
		}
		limit := len(l.lines)
		if i+2 < len(root.Content) {
			limit = root.Content[i+2].Line - 1
		}
		if h == nil {
			return l.dropHost(k, v, name, limit)
		}
		if replace, ok, err := l.replaceHost(v, name, *h, limit); ok || err != nil {
			return replace, err
		}
		return l.addHost(k, v, *h, limit)
	}
	if h == nil {
		return lineEdit{}, fmt.Errorf("%w: hosts: names no %s", ErrCantEdit, name)
	}
	return l.insert(len(l.lines), slices.Concat([]string{indent + hostsSetting + ":\n"}, hostLines(indent+"  ", *h))), nil
}

// addHost returns the edit adding h to hosts: (key k, value v), whose
// section ends before line limit.
func (l layout) addHost(k, v *yaml.Node, h Host, limit int) (lineEdit, error) {
	switch {
	case isNull(v):
		if rest := afterColon(l.lines[k.Line-1]); rest != "" && !strings.HasPrefix(rest, "#") {
			return lineEdit{}, fmt.Errorf("%w: hosts: has %s after it; write it with nothing after it, and each host below", ErrCantEdit, rest)
		}
		return l.insert(k.Line, hostLines(strings.Repeat(" ", k.Column-1)+"  ", h)), nil
	case v.Kind != yaml.MappingNode || v.Style&yaml.FlowStyle != 0 || len(v.Content) == 0:
		return lineEdit{}, fmt.Errorf("%w: hosts: is written in braces; write each host on lines of its own, then attn can change them", ErrCantEdit)
	}
	last := l.lastContent(v.Content[len(v.Content)-2].Line-1, limit)
	return l.insert(last+1, hostLines(strings.Repeat(" ", v.Content[0].Column-1), h)), nil
}

// dropHost returns the edit dropping host name from hosts: (key k, value
// v), whose section ends before line limit. A hosts: left with no host, on
// a line with nothing else, goes too.
func (l layout) dropHost(k, v *yaml.Node, name string, limit int) (lineEdit, error) {
	if v.Kind != yaml.MappingNode || v.Style&yaml.FlowStyle != 0 {
		return lineEdit{}, fmt.Errorf("%w: hosts: is written in braces; write each host on lines of its own, then attn can change them", ErrCantEdit)
	}
	for i := 0; i+1 < len(v.Content); i += 2 {
		if v.Content[i].Value != name {
			continue
		}
		next := limit
		if i+2 < len(v.Content) {
			next = v.Content[i+2].Line - 1
		}
		start := v.Content[i].Line - 1
		edit := lineEdit{from: start, to: l.lastContent(start, next)}
		if len(v.Content) == 2 && start == k.Line && afterColon(l.lines[k.Line-1]) == "" {
			edit.from = k.Line - 1
		}
		return edit, nil
	}
	return lineEdit{}, fmt.Errorf("%w: hosts: names no %s", ErrCantEdit, name)
}

// replaceHost returns the edit writing h in place of host name in hosts:
// (value v), whose section ends before line limit, at its indent; ok is
// false where hosts: names no such host.
func (l layout) replaceHost(v *yaml.Node, name string, h Host, limit int) (edit lineEdit, ok bool, err error) {
	if v.Kind != yaml.MappingNode || v.Style&yaml.FlowStyle != 0 {
		return lineEdit{}, false, nil
	}
	for i := 0; i+1 < len(v.Content); i += 2 {
		k := v.Content[i]
		if k.Value != name {
			continue
		}
		if v.Content[i+1].Style&yaml.FlowStyle != 0 && v.Content[i+1].Line != k.Line {
			return lineEdit{}, false, fmt.Errorf("%w: %s is written in braces over lines; write it on lines of its own, then attn can change it", ErrCantEdit, name)
		}
		next := limit
		if i+2 < len(v.Content) {
			next = v.Content[i+2].Line - 1
		}
		start := k.Line - 1
		return lineEdit{from: start, to: l.lastContent(start, next), text: hostLines(strings.Repeat(" ", k.Column-1), h)}, true, nil
	}
	return lineEdit{}, false, nil
}

// hostLines are a host's lines, its name at indent: an ssh host's ssh:, or
// a provider host's provider:, machine: and any ssh:.
func hostLines(indent string, h Host) []string {
	lines := []string{indent + h.Name + ":\n"}
	if h.Provider != "" {
		lines = append(lines, indent+"  "+providerKey+": "+wordScalar(h.Provider)+"\n", indent+"  "+machineKey+": "+wordScalar(h.Machine)+"\n")
	}
	if h.SSH != "" {
		lines = append(lines, indent+"  "+sshKey+": "+destinationScalar(h.SSH)+"\n")
	}
	return lines
}

// plainWord is a provider's or machine's name YAML reads back as itself
// unquoted.
var plainWord = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

// wordScalar writes a name as YAML reads it back: plain where it can be,
// else quoted.
func wordScalar(w string) string {
	if plainWord.MatchString(w) && !slices.Contains(yamlWords, strings.ToLower(w)) {
		return w
	}
	return strconv.Quote(w)
}

// plainDestination is a destination YAML reads back as itself unquoted.
var plainDestination = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@:/-]*$`)

// destinationScalar writes dest as YAML reads it back: plain where it
// can be, else quoted.
func destinationScalar(dest string) string {
	if plainDestination.MatchString(dest) && !slices.Contains(yamlWords, strings.ToLower(dest)) {
		return dest
	}
	return strconv.Quote(dest)
}
