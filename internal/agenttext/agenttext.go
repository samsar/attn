// Package agenttext cuts a conversation down to the text a model reads of
// an agent's work: prompts, replies, and one line per tool call (marked
// when it failed), read from the end a page at a time within a character
// budget. Tool results, thinking, attachments, notices and subagents'
// records are never included. attn mcp's agent_text and the chief's errand
// packets both use it.
package agenttext

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

const (
	// toolLineRunes caps a tool call's line (name and first line of input),
	// not counting failedMark.
	toolLineRunes = 100
	failedMark    = " · failed"
	// PageRecords is how many records each page read asks for: the daemon's
	// maximum.
	PageRecords = 500
	// maxPages bounds the reads per answer, for transcripts where almost every
	// record is left out.
	maxPages = 20
)

const (
	KindPrompt = "prompt"
	KindReply  = "reply"
	KindTool   = "tool"
)

var (
	// ErrStaleCursor: the cursor's transcript was replaced or cut short, or
	// its page can't be found again.
	ErrStaleCursor = errors.New("that cursor is of a transcript since replaced or cut short: read agent_text again without before")
	// ErrReplaced: the transcript was replaced between two pages of one
	// answer, which would join records from two files.
	ErrReplaced = errors.New("the transcript was replaced as agent_text read it: ask again")
)

// Record is one record as a model reads it: a prompt, a reply, or a tool
// call's line. Cut says its text was cut short, either in the transcript
// or at its start to fit the budget.
type Record struct {
	Kind string
	At   time.Time
	Text string
	Cut  bool
}

// Text is the result of one read: the conversation's records, newest last,
// and Before, a cursor to read on from, or "" when the read reached the
// conversation's start or the since time. Missing means attn can't find
// the conversation's transcript.
type Text struct {
	Session string
	Records []Record
	Before  string
	Missing bool
}

// Cursor is where a read stopped: the API cursor of the page it was
// reading, and Below, the record within that page it stopped below ("" for
// the whole page). The zero Cursor reads from the conversation's end.
type Cursor struct {
	Session string `json:"s"`
	Page    string `json:"p"`
	Below   string `json:"b,omitempty"`
}

func (c Cursor) String() string {
	b, err := json.Marshal(c)
	if err != nil {
		panic(err) // three strings always marshal
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// ParseCursor parses a Text's Before.
func ParseCursor(s string) (Cursor, error) {
	var c Cursor
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil || c.Session == "" || c.Page == "" {
		return Cursor{}, fmt.Errorf("before %q is no cursor agent_text gave", s)
	}
	return c, nil
}

// Pager reads a page of a conversation's records. before "" reads the end;
// session "" is the agent's current conversation.
type Pager func(ctx context.Context, session, before string) (model.Transcript, error)

// Read returns the newest records before from that fit in budget
// characters, newest last, stopping at records written before since (zero
// for no bound). If the newest record alone exceeds the budget it is cut
// from its start, so a read always shows what was said last. A page after
// the first that takes too long ends the read there.
func Read(ctx context.Context, fetch Pager, from Cursor, budget int, since time.Time) (Text, error) {
	var taken []Record // newest first
	session, page, below := from.Session, from.Page, from.Below
	left := budget
	for n := range maxPages {
		tr, err := fetch(ctx, session, page)
		switch {
		case err != nil && n > 0 && errors.Is(err, context.DeadlineExceeded):
			return finish(session, taken, Cursor{Session: session, Page: page}.String()), nil
		case err != nil:
			return Text{}, err
		case tr.Missing:
			return Text{Session: tr.SessionID, Records: []Record{}, Missing: true}, nil
		case tr.Reset && n > 0:
			return Text{}, ErrReplaced
		case tr.Reset && page != "":
			return Text{}, ErrStaleCursor
		}
		session = tr.SessionID
		if page == "" {
			// The end's own cursor reads this same page again however the transcript
			// grows.
			page = tr.End
		}
		end := len(tr.Records)
		if below != "" {
			if end = slices.IndexFunc(tr.Records, func(r model.Record) bool { return r.ID == below }); end < 0 {
				return Text{}, ErrStaleCursor
			}
		}
		for i := end - 1; i >= 0; i-- {
			if at := tr.Records[i].At; !since.IsZero() && !at.IsZero() && at.Before(since) {
				return finish(session, taken, ""), nil
			}
			r, ok := Of(tr.Records[i])
			if !ok {
				continue
			}
			if n := utf8.RuneCountInString(r.Text); n <= left {
				taken, left = append(taken, r), left-n
				continue
			}
			stop := Cursor{Session: session, Page: page}
			switch {
			case len(taken) == 0:
				r.Text, r.Cut = cutStart(r.Text, left), true
				taken = append(taken, r)
				if i == 0 && tr.Start == "" {
					return finish(session, taken, ""), nil
				}
				stop.Below = tr.Records[i].ID
			case i+1 < len(tr.Records):
				stop.Below = tr.Records[i+1].ID
			}
			return finish(session, taken, stop.String()), nil
		}
		if tr.Start == "" {
			return finish(session, taken, ""), nil
		}
		page, below = tr.Start, ""
	}
	return finish(session, taken, Cursor{Session: session, Page: page}.String()), nil
}

// finish puts taken, newest first, in order oldest first.
func finish(session string, taken []Record, before string) Text {
	slices.Reverse(taken)
	if taken == nil {
		taken = []Record{}
	}
	return Text{Session: session, Records: taken, Before: before}
}

// Of returns r as a model reads it, and whether it is read at all: a
// prompt or reply as its text, a tool call as one line, never its result
// or a notice.
func Of(r model.Record) (Record, bool) {
	out := Record{At: r.At, Cut: r.Cut}
	switch {
	case r.Kind == model.RecordPrompt:
		out.Kind = KindPrompt
	case r.Kind == model.RecordText:
		out.Kind = KindReply
	case r.Kind == model.RecordTool && r.Tool != nil:
		line := r.Tool.Name
		if r.Tool.Input != "" {
			line += ": " + r.Tool.Input
		}
		text, _ := textutil.Text(Visible(line), 0)
		out.Kind, out.Text, out.Cut = KindTool, textutil.Clean(text, toolLineRunes), false
		if out.Text != "" && r.Tool.Result != nil && r.Tool.Result.Error {
			out.Text += failedMark
		}
		return out, out.Text != ""
	default:
		return Record{}, false
	}
	out.Text, _ = textutil.Text(Visible(r.Text), 0)
	return out, out.Text != ""
}

// cutStart keeps the end of s that fits n runes, the first being "…".
func cutStart(s string, n int) string {
	if n <= 1 {
		return "…"
	}
	runes := []rune(s)
	return "…" + strings.TrimLeft(string(runes[len(runes)-(n-1):]), " \n")
}

// Visible removes characters that draw as nothing but a model still
// reads, which can spell out hidden text: tag characters (U+E0000–U+E007F),
// supplementary variation selectors (U+E0100–U+E01EF), zero-width space,
// word joiner and invisible operators (U+200B, U+2060–U+2064). ZWNJ and ZWJ
// (U+200C, U+200D) stay, as scripts and emoji need them.
func Visible(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == 0x200b, r >= 0x2060 && r <= 0x2064, r >= 0xe0000 && r <= 0xe007f, r >= 0xe0100 && r <= 0xe01ef:
			return -1
		}
		return r
	}, s)
}
