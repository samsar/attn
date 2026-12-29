package opencode

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
	"github.com/samsar/attn/internal/words"
)

// session_message, as OpenCode 2.1.2 writes it
// (packages/schema/src/session-message.ts), holds one row per message,
// ordered by seq (OpenCode's event sequence, not dense) and updated in
// place as the message grows (time_updated). A row can reach hundreds of
// kilobytes, mostly tool output, so no row leaves SQLite whole: each query
// extracts only the fields a record shows, cut in SQL.
//
// From 2.4 OpenCode writes a response's parts as rows of session_part
// (packages/core/src/session/sql.ts), keyed by message_id and ordered by
// ordinal, and leaves its message's content empty; a row written before
// stays inline until OpenCode writes it again. A part row's time_updated is
// its event's time, taken before OpenCode's write lock, where a message
// row's is the time of the write itself. Where the database has the table,
// each statement that reads parts runs its Split twin instead, which reads
// a message's rows, then its inline parts, as OpenCode reads them
// (session/history.ts, withParts).

// Bounds on one record, matching Claude Code's records.
const (
	// recordRunes caps a prompt's, reply's or notice's text.
	recordRunes = 4000
	// inputRunes caps a tool call's one-line input.
	inputRunes = 200
	// headLines and headRunes cap the lines kept of a tool's result, and
	// each line.
	headLines = 40
	headRunes = 240
)

// How much of each field leaves SQLite, in characters: a little more than a
// record shows, so a longer one reads as cut.
const (
	textChars   = recordRunes + 1
	inputChars  = 4 * inputRunes
	outputChars = headLines * (headRunes + 1)
	// wholeChars is how much of each a search reads: OpenCode cuts a tool's
	// output to 50 KB itself.
	wholeChars = 8 << 20
	// commandChars is how much of a shell command is read for a commit; its
	// message may follow in a here-document.
	commandChars = 16 << 10
)

// The statements that read a session's messages.
const (
	// queryEnds is a session's folder, newest seq and newest change: all a
	// follow that finds nothing new reads. No row if session_v2 lacks it.
	queryEnds = `SELECT s.directory, (SELECT max(m.seq) FROM session_message m WHERE m.session_id = s.id),
			(SELECT max(m.time_updated) FROM session_message m WHERE m.session_id = s.id)
		FROM session_v2 s WHERE s.id = ?`
	// messageColumns must stay in step with scanMessage and messageArgs.
	messageColumns = `seq, type, time_created,
		CASE type WHEN 'user' THEN substr(json_extract(data, '$.text'), 1, ?)
			WHEN 'shell' THEN substr(json_extract(data, '$.command'), 1, ?)
			WHEN 'synthetic' THEN substr(json_extract(data, '$.description'), 1, ?)
			WHEN 'system' THEN substr(json_extract(data, '$.description'), 1, ?)
			WHEN 'skill' THEN substr(json_extract(data, '$.name'), 1, ?)
			WHEN 'agent-switched' THEN json_extract(data, '$.agent')
			WHEN 'model-switched' THEN json_extract(data, '$.model.providerID') || '/' || json_extract(data, '$.model.id')
			WHEN 'location-switched' THEN json_extract(data, '$.location.directory') END,
		CASE type WHEN 'agent-switched' THEN json_extract(data, '$.previous')
			WHEN 'model-switched' THEN json_extract(data, '$.previous.providerID') || '/' || json_extract(data, '$.previous.id')
			WHEN 'location-switched' THEN json_extract(data, '$.previous.location.directory') END,
		CASE type WHEN 'idle' THEN json_extract(data, '$.outcome') ELSE json_extract(data, '$.status') END,
		json_extract(data, '$.reason'), json_extract(data, '$.error.type'),
		CASE type WHEN 'shell' THEN substr(trim(json_extract(data, '$.output.output'), char(9, 10, 13, 32)), 1, ?) END,
		CASE type WHEN 'shell' THEN length(trim(json_extract(data, '$.output.output'), char(9, 10, 13, 32)))
			- length(replace(trim(json_extract(data, '$.output.output'), char(9, 10, 13, 32)), char(10), '')) END,
		CASE type WHEN 'assistant' THEN json_extract(data, '$.time.completed') END`
	// queryAfter is messages from a seq on, oldest first; queryBefore those
	// up to a seq, newest first; queryUpdated those up to a seq changed at or
	// after a time, oldest first.
	queryAfter   = `SELECT ` + messageColumns + ` FROM session_message WHERE session_id = ? AND seq >= ? ORDER BY seq LIMIT ?`
	queryBefore  = `SELECT ` + messageColumns + ` FROM session_message WHERE session_id = ? AND seq <= ? ORDER BY seq DESC LIMIT ?`
	queryUpdated = `SELECT ` + messageColumns + ` FROM session_message WHERE session_id = ? AND seq <= ? AND time_updated >= ? ORDER BY seq LIMIT ?`
	// queryParts is the parts of responses between two seqs, in step with
	// scanPart. A tool still streaming its input yields no input.
	//
	// A tool's metadata holds whatever the tool wrote, and a plugin's tool may
	// reuse a built-in's name. So exit, timeout and signal are checked by JSON
	// type and compared in SQL (an integer past int64 comes back a float):
	// a value Go can't scan would fail every page that holds it.
	queryParts = `WITH parts AS (
			SELECT m.seq, p.key AS idx, json_extract(p.value, '$.type') AS type, json_extract(p.value, '$.name') AS name,
				json_extract(p.value, '$.state.status') AS status, p.value AS body
			FROM session_message m, json_each(m.data, '$.content') p
			WHERE m.session_id = ? AND m.type = 'assistant' AND m.seq BETWEEN ? AND ?
		` + partsShown

	// Each Split twin takes its statement's arguments, numbered where one is
	// used twice. A message's inline parts follow its rows, at the ordinals
	// OpenCode gives them when it moves them into rows.

	// queryEndsSplit is queryEnds, the newest change being a message's or a
	// part's.
	queryEndsSplit = `SELECT s.directory, (SELECT max(m.seq) FROM session_message m WHERE m.session_id = s.id),
			max(coalesce((SELECT max(m.time_updated) FROM session_message m WHERE m.session_id = s.id), 0),
				coalesce((SELECT max(p.time_updated) FROM session_part p WHERE p.session_id = s.id), 0))
		FROM session_v2 s WHERE s.id = ?`
	// queryUpdatedSplit is queryUpdated, a message changing when its row or
	// one of its parts does. A part's time counts 5 s later, since its event
	// may be timed before a message written ahead of it: a follow that read
	// that message still finds the part.
	queryUpdatedSplit = `SELECT ` + messageColumns + ` FROM session_message m WHERE m.session_id = ? AND m.seq <= ?
		AND max(m.time_updated, coalesce((SELECT max(p.time_updated) FROM session_part p WHERE p.message_id = m.id) + 5000, 0)) >= ?
		ORDER BY m.seq LIMIT ?`
	// queryPartsSplit is queryParts over both shapes.
	queryPartsSplit = `WITH parts AS (
			SELECT m.seq, p.ordinal AS idx, p.type AS type, json_extract(p.data, '$.name') AS name,
				json_extract(p.data, '$.state.status') AS status, p.data AS body
			FROM session_message m JOIN session_part p ON p.message_id = m.id
			WHERE m.session_id = ?1 AND m.type = 'assistant' AND m.seq BETWEEN ?2 AND ?3
			UNION ALL
			SELECT m.seq, c.key + coalesce((SELECT max(q.ordinal) + 1 FROM session_part q WHERE q.message_id = m.id), 0),
				json_extract(c.value, '$.type'), json_extract(c.value, '$.name'), json_extract(c.value, '$.state.status'), c.value
			FROM session_message m, json_each(m.data, '$.content') c
			WHERE m.session_id = ?1 AND m.type = 'assistant' AND m.seq BETWEEN ?2 AND ?3
		` + partsShown

	// partsShown is what queryParts and its twin show of each part.
	partsShown = `), shown AS (
			SELECT seq, idx, type, name, status, body,
				CASE WHEN type = 'tool' AND status IN ('completed', 'error') THEN trim(coalesce(
					(SELECT json_extract(c.value, '$.text') FROM json_each(body, '$.state.content') c
						WHERE json_extract(c.value, '$.type') = 'text' LIMIT 1),
					json_extract(body, '$.state.error.message')), char(9, 10, 13, 32)) END AS output
			FROM parts
		)
		SELECT seq, idx, type, name, status,
			CASE WHEN type = 'text' THEN substr(json_extract(body, '$.text'), 1, ?) END,
			json_extract(body, '$.time.created'),
			CASE WHEN type = 'tool' AND status <> 'streaming' THEN substr(CASE name
				WHEN 'shell' THEN json_extract(body, '$.state.input.command')
				WHEN 'bash' THEN json_extract(body, '$.state.input.command')
				WHEN 'edit' THEN coalesce(json_extract(body, '$.state.input.path'), json_extract(body, '$.state.input.filePath'))
				WHEN 'write' THEN coalesce(json_extract(body, '$.state.input.path'), json_extract(body, '$.state.input.filePath'))
				WHEN 'read' THEN coalesce(json_extract(body, '$.state.input.path'), json_extract(body, '$.state.input.filePath'))
				WHEN 'grep' THEN json_extract(body, '$.state.input.pattern')
				WHEN 'glob' THEN json_extract(body, '$.state.input.pattern')
				WHEN 'webfetch' THEN json_extract(body, '$.state.input.url')
				WHEN 'websearch' THEN json_extract(body, '$.state.input.query')
				WHEN 'subagent' THEN json_extract(body, '$.state.input.description')
				WHEN 'skill' THEN json_extract(body, '$.state.input.id')
				WHEN 'execute' THEN json_extract(body, '$.state.input.code')
				WHEN 'patch' THEN coalesce(json_extract(body, '$.state.input.patchText'),
					(SELECT CASE WHEN json_type(body, '$.state.input') = 'object'
						THEN i.key || '=' || json_quote(i.value) ELSE json_quote(i.value) END
					FROM json_each(body, '$.state.input') i WHERE i.type = 'text' AND trim(i.value) <> '' LIMIT 1))
				ELSE (SELECT CASE WHEN json_type(body, '$.state.input') = 'object'
						THEN i.key || '=' || json_quote(i.value) ELSE json_quote(i.value) END
					FROM json_each(body, '$.state.input') i WHERE i.type = 'text' AND trim(i.value) <> '' LIMIT 1)
			END, 1, ?) END,
			substr(output, 1, ?), length(output) - length(replace(output, char(10), '')),
			json_extract(body, '$.state.error.type'),
			CASE WHEN name IN ('shell', 'bash') AND json_type(body, '$.state.metadata.exit') = 'integer'
				AND json_extract(body, '$.state.metadata.exit') <> 0 THEN 1 ELSE 0 END,
			CASE WHEN name IN ('shell', 'bash') AND json_type(body, '$.state.metadata.timeout') = 'true' THEN 1 ELSE 0 END,
			CASE WHEN name IN ('shell', 'bash') AND json_type(body, '$.state.metadata.signal') = 'text'
				AND json_extract(body, '$.state.metadata.signal') <> '' THEN 1 ELSE 0 END,
			json_array_length(body, '$.state.metadata.toolCalls'),
			CASE WHEN ? AND type = 'tool' AND status <> 'streaming' THEN substr(json_extract(body, '$.state.input'), 1, ?) END
		FROM shown ORDER BY seq, idx`
)

// pathTools are the tools whose input is a file, shown relative to the
// session's folder.
var pathTools = map[string]bool{"edit": true, "write": true, "read": true}

// message is what a read takes of one message, never its whole data.
type message struct {
	seq     int64
	typ     string
	created time.Time
	// text depends on the type (prompt, ! command, description, skill, or
	// what it switched to); from is what it switched from.
	text, from string
	// status is a compaction's or ! command's state, or an idle's outcome.
	status, reason, errType string
	// output and lines are a ! command's first lines of output and its count
	// of line breaks.
	output string
	lines  int64
	// completed is when a response's step ended.
	completed time.Time
	parts     []part
	// whole says it was read for a search or the index, which has what its texts are the
	// beginnings of in uncut, as its parts do.
	whole bool
	uncut uncut
}

// part is one part of a response's content.
type part struct {
	idx               int64
	typ, name, status string
	text, input       string
	created           time.Time
	output            string
	lines             int64
	errType           string
	// nonZero, timedOut and killed say how a shell command ended.
	nonZero, timedOut, killed bool
	nested                    int64
	uncut                     uncut
}

// uncut is what a search reads of a message or a part: the texts a page reads
// the beginnings of, and all a tool was given, JSON.
type uncut struct{ text, input, output, given string }

// cut keeps m's texts, read for a search, in uncut, and cuts them as a page's
// read does, so that its records are what a transcript shows.
func (m *message) cut() {
	m.whole = true
	m.uncut = uncut{text: m.text, output: m.output}
	m.text, m.output = chars(m.text, textChars), chars(m.output, outputChars)
}

// cut is message.cut for a part.
func (p *part) cut() {
	p.uncut.text, p.uncut.input, p.uncut.output = p.text, p.input, p.output
	p.text, p.input, p.output = chars(p.text, textChars), chars(p.input, inputChars), chars(p.output, outputChars)
}

// chars is s's first n characters, as SQL's substr counts them.
func chars(s string, n int) string {
	for i := range len(s) {
		if !utf8.RuneStart(s[i]) {
			continue
		}
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

// extent is how much a read takes of each message and part: what a record shows
// (takeShown), all a search looks through (takeWhole), or only what was said, for
// attn's index (takeSaid).
type extent int

const (
	takeShown extent = iota
	takeWhole
	takeSaid
)

// messageArgs are the cut lengths, in messageColumns' order.
func messageArgs(e extent) []any {
	text, output := textChars, outputChars
	switch e {
	case takeWhole:
		text, output = wholeChars, wholeChars
	case takeSaid:
		text, output = saidRunes+1, 0
	case takeShown:
	}
	return []any{text, text, text, text, text, output}
}

// partArgs are the cut lengths, in queryParts' order, and whether to read all a
// tool was given.
func partArgs(e extent) []any {
	switch e {
	case takeWhole:
		return []any{wholeChars, wholeChars, wholeChars, true, wholeChars}
	case takeSaid:
		return []any{saidRunes + 1, 0, 0, false, 0}
	case takeShown:
	}
	return []any{textChars, inputChars, outputChars, false, 0}
}

func scanMessage(res *sql.Rows) (message, error) {
	var (
		m                                        message
		created                                  int64
		text, from, status, reason, errType, out sql.Null[string]
		lines, completed                         sql.Null[int64]
	)
	err := res.Scan(&m.seq, &m.typ, &created, &text, &from, &status, &reason, &errType, &out, &lines, &completed)
	if err != nil {
		return message{}, err
	}
	m.created = time.UnixMilli(created)
	m.text, m.from, m.status, m.reason, m.errType, m.output, m.lines = text.V, from.V, status.V, reason.V, errType.V, out.V, lines.V
	m.completed = millis(completed)
	return m, nil
}

// scanPart returns the part res is at and its message's seq.
func scanPart(res *sql.Rows) (int64, part, error) {
	var (
		seq                                                 int64
		p                                                   part
		typ, name, status, text, input, out, errType, given sql.Null[string]
		created, lines, nested                              sql.Null[int64]
	)
	err := res.Scan(&seq, &p.idx, &typ, &name, &status, &text, &created, &input, &out, &lines, &errType, &p.nonZero, &p.timedOut, &p.killed, &nested, &given)
	if err != nil {
		return 0, part{}, err
	}
	p.typ, p.name, p.status, p.text, p.input, p.output = typ.V, name.V, status.V, text.V, input.V, out.V
	p.created, p.lines, p.errType, p.nested, p.uncut.given = millis(created), lines.V, errType.V, nested.V, given.V
	return seq, p, nil
}

// slot is one place in a message where a record may stand (rec is nil if
// it shows none). A read stops at an unsettled slot, so what follows a
// cursor is only ever new records.
type slot struct {
	rec     *model.Record
	settled bool
	// parts are the texts rec shows the beginnings of, whole, for a search.
	parts []words.Part
}

// slots is m's records as a transcript shows them. followed says a later
// message exists, which settles any open slot and shows a response's error
// (OpenCode clears it if it retries the step).
func (m message) slots(cwd string, followed bool) []slot {
	r := records{m: m}
	switch m.typ {
	case "user":
		r.said(model.RecordPrompt, "", "")
	case "assistant":
		done := followed || !m.completed.IsZero()
		for i, p := range m.parts {
			r.part(p, cwd, done || i < len(m.parts)-1)
		}
		if followed && m.errType != "" {
			r.notice(model.NoticeError, "error: "+errorWordsOf(m.errType))
		}
	case "idle":
		switch m.status {
		case "interrupted":
			r.notice(model.NoticeInterrupted, "interrupted by you")
		case "failed":
			r.notice(model.NoticeError, "the turn failed: "+errorWordsOf(m.errType))
		default:
			r.none()
		}
	case "compaction":
		switch m.status {
		case "completed":
			r.notice(model.NoticeCompacted, "conversation compacted ("+cmp.Or(m.reason, "auto")+")")
		case "failed":
			r.notice(model.NoticeError, "compaction failed: "+errorWordsOf(m.errType))
		default:
			r.open(followed)
		}
	case "shell":
		r.said(model.RecordPrompt, "", "!")
		if m.status == "running" {
			r.open(followed)
		} else {
			r.output()
		}
	case "synthetic":
		r.labelled(model.NoticeTask, "a background task ended: ")
	case "system":
		r.labelled(model.NoticeInfo, "")
	case "skill":
		r.labelled(model.NoticeInfo, "skill: ")
	case "agent-switched":
		r.switched("agent", m.from, m.text)
	case "model-switched":
		r.switched("model", m.from, m.text)
	case "location-switched":
		r.switched("folder", m.from, m.text)
	default:
		r.none()
	}
	return r.slots
}

// records gathers a message's slots. A record's id is its message's seq and
// its place in the message; its time is the message's unless its part has one.
type records struct {
	m     message
	slots []slot
}

func (r *records) id() string {
	return strconv.FormatInt(r.m.seq, 10) + "." + strconv.Itoa(len(r.slots))
}

func (r *records) add(rec model.Record, at time.Time, parts ...words.Part) {
	rec.ID, rec.At = r.id(), cmp.Or(at, r.m.created)
	r.slots = append(r.slots, slot{rec: &rec, settled: true, parts: parts})
}

// none adds a settled slot that shows nothing.
func (r *records) none() { r.slots = append(r.slots, slot{settled: true}) }

// open adds a slot still open, or, if followed, settled with nothing.
func (r *records) open(followed bool) { r.slots = append(r.slots, slot{settled: followed}) }

// text adds a record of s, cut to recordRunes; nothing if s is blank. whole is
// what s is the beginning of, for a search.
func (r *records) text(kind model.RecordKind, notice model.NoticeKind, s, whole string) {
	text, cut := textutil.Text(s, recordRunes)
	if strings.TrimSpace(text) == "" {
		r.none()
		return
	}
	r.add(model.Record{Kind: kind, Notice: notice, Text: text, Cut: cut}, time.Time{}, r.whole(whole, text)...)
}

// notice adds a notice of s, attn's own words.
func (r *records) notice(notice model.NoticeKind, s string) {
	r.text(model.RecordNotice, notice, s, s)
}

// said adds a record of label and the message's text.
func (r *records) said(kind model.RecordKind, notice model.NoticeKind, label string) {
	r.text(kind, notice, label+r.m.text, label+r.m.uncut.text)
}

// labelled adds a notice of label and the message's text; nothing if that is
// blank.
func (r *records) labelled(notice model.NoticeKind, label string) {
	if strings.TrimSpace(r.m.text) == "" {
		r.none()
		return
	}
	r.said(model.RecordNotice, notice, label)
}

func (r *records) switched(what, from, to string) {
	said := what + ": " + to
	if from != "" && from != to {
		said = what + ": " + from + " → " + to
	}
	r.notice(model.NoticeInfo, said)
}

// output adds a ! command's first lines of output as a notice.
func (r *records) output() {
	res := result(r.m.output, r.m.lines, false)
	if res.Lines == 0 {
		r.none()
		return
	}
	r.text(model.RecordNotice, model.NoticeOutput, strings.Join(res.Head, "\n"), r.m.uncut.output)
}

// whole is s, which a record shows shown of, for a search; else nothing.
func (r *records) whole(s, shown string) []words.Part {
	if !r.m.whole {
		return nil
	}
	text, _ := textutil.Text(s, 0)
	return []words.Part{{Text: text, Shown: shown}}
}

// part adds p's slot: a reply, a tool call, or nothing (reasoning). An
// empty reply or a call still streaming its input stays open until done.
func (r *records) part(p part, cwd string, done bool) {
	switch {
	case p.typ == "text" && strings.TrimSpace(p.text) == "":
		r.open(done)
	case p.typ == "text":
		text, cut := textutil.Text(p.text, recordRunes)
		r.add(model.Record{Kind: model.RecordText, Text: text, Cut: cut}, p.created, r.whole(p.uncut.text, text)...)
	case p.typ == "tool" && p.status == "streaming":
		r.open(done)
	case p.typ == "tool":
		c := toolCall(p, cwd)
		r.add(model.Record{Kind: model.RecordTool, Tool: c}, p.created, r.wholeCall(p, c, cwd)...)
	default:
		r.none()
	}
}

// inputNames are, per tool, the fields its call shows one of (queryParts); any
// other's shows its first text field, with its name, as a patch's without a
// patchText does.
var inputNames = map[string][]string{
	"shell": {"command"}, "bash": {"command"}, "edit": {"path", "filePath"}, "write": {"path", "filePath"}, "read": {"path", "filePath"},
	"grep": {"pattern"}, "glob": {"pattern"}, "webfetch": {"url"}, "websearch": {"query"}, "subagent": {"description"},
	"skill": {"id"}, "execute": {"code"}, "patch": {"patchText"},
}

// wholeCall is all p was given and gave back, for a search; c is what its record
// shows.
func (r *records) wholeCall(p part, c *model.ToolCall, cwd string) []words.Part {
	if !r.m.whole {
		return nil
	}
	line, shown, names := p.uncut.input, c.Input, inputNames[p.name]
	if name, quoted, ok := strings.Cut(line, "="); ok && (names == nil || p.name == "patch") {
		var text string
		if json.Unmarshal([]byte(quoted), &text) == nil {
			line, shown, names = text, harness.Unquoted(name, shown), []string{name}
		}
	}
	if pathTools[p.name] {
		line = relative(line, cwd)
	}
	line, _ = textutil.Text(line, 0)
	parts := []words.Part{harness.InputPart([]byte(p.uncut.given), names, strings.TrimSpace(line), shown)}
	if c.Result != nil {
		parts = append(parts, r.whole(p.uncut.output, strings.Join(c.Result.Head, "\n"))...)
	}
	return parts
}

// toolCall is p as a tool call: its input's one shown field (relative to
// cwd for a file; for execute, its first line and nested call count) and,
// once ended, its result.
func toolCall(p part, cwd string) *model.ToolCall {
	input := p.input
	if pathTools[p.name] {
		input = relative(input, cwd)
	}
	input = oneLine(input)
	if p.name == "execute" && p.nested > 0 {
		input = strings.TrimSpace(fmt.Sprintf("%s · %d calls", input, p.nested))
	}
	c := &model.ToolCall{Name: textutil.Clean(p.name, inputRunes), Input: textutil.Clean(input, inputRunes)}
	switch p.status {
	case "completed", "error":
		res := result(p.output, p.lines, p.status == "error" || shellFailed(p))
		c.Result = &res
	}
	return c
}

// relative is path from cwd, where it is under it.
func relative(path, cwd string) string {
	if cwd == "" || !filepath.IsAbs(path) {
		return path
	}
	if rel, err := filepath.Rel(cwd, path); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return path
}

// shellFailed reports whether p is a shell command that failed though
// OpenCode marks it completed: it exited non-zero, timed out or was killed,
// as only its metadata says.
func shellFailed(p part) bool {
	if p.name != "shell" && p.name != "bash" {
		return false
	}
	return p.nonZero || p.timedOut || p.killed
}

// result is a tool's result from its output's first lines and its count of
// line breaks, each line cut to headRunes.
func result(head string, breaks int64, failed bool) model.ToolResult {
	text, _ := textutil.Text(head, 0)
	r := model.ToolResult{Error: failed}
	if strings.TrimSpace(text) == "" {
		return r
	}
	lines := strings.Split(text, "\n")
	r.Lines = max(int(breaks)+1, len(lines))
	for _, l := range lines[:min(len(lines), headLines)] {
		r.Head = append(r.Head, cutRunes(l, headRunes))
	}
	return r
}

// oneLine is s's first line, with " …" if more follows.
func oneLine(s string) string {
	s, _ = textutil.Text(s, 0)
	first, rest, more := strings.Cut(strings.TrimSpace(s), "\n")
	if more && strings.TrimSpace(rest) != "" {
		first += " …"
	}
	return first
}

// cutRunes cuts s to n runes ending in "…", keeping leading spaces so a
// line of output keeps its indent.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	i := 0
	for j := range s {
		if i == n-1 {
			return s[:j] + "…"
		}
		i++
	}
	return s
}

// errorWordsOf is the notice's words for error type typ, else the type
// itself.
func errorWordsOf(typ string) string {
	if w, ok := errorWords[typ]; ok {
		return w
	}
	return cmp.Or(textutil.Clean(typ, maxKindRunes), "unknown")
}
