package antigravity

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/samsar/attn/internal/textutil"
)

// The kinds of line attn reads. agy's binary names many more, which are passed
// over, but for one in the place of a call's result.
const (
	linePrompt     = "USER_INPUT"
	lineReply      = "PLANNER_RESPONSE"
	lineResult     = "GENERIC"
	lineMessage    = "SYSTEM_MESSAGE"
	lineCompaction = "CHECKPOINT"
	lineError      = "ERROR_MESSAGE" // what went wrong with a reply, after it
)

// How a step went, in the words of its line; most are DONE.
const (
	wentCanceled = "CANCELED"
	wentWrong    = "ERROR"
	wentBehind   = "RUNNING" // it goes on behind the turn
)

// entry is a step, as a line of a transcript has it.
type entry struct {
	span
	at time.Time
	// long says it is too long to decode: only its step, kind and status are
	// known.
	long bool
	record
}

// record is what attn reads of a line. A reply's thinking isn't read.
type record struct {
	// Step is the step's place in the conversation. A rewind takes steps back,
	// and those that follow have their numbers again.
	Step    int64  `json:"step_index"`
	Kind    string `json:"type"`
	Status  string `json:"status"`
	At      string `json:"created_at"`
	Content string `json:"content"`
	Error   string `json:"error"`
	// Exit is a command's exit code, once it has one.
	Exit *int `json:"exit_code"`

	// A reply's; a compaction has the counts too, without its model. Input
	// leaves out what a cache held.
	Calls     []call `json:"tool_calls"`
	Model     string `json:"model"`
	Input     int64  `json:"input_tokens"`
	CacheRead int64  `json:"cache_read_tokens"`
	Output    int64  `json:"output_tokens"`
	Response  string `json:"response_id"`
}

// call is a tool call. The result of the first is the step after the reply's,
// that of the second the one after, and so on.
type call struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

// lineStart is how agy begins each line, enough to tell what one too long to
// decode is.
var lineStart = regexp.MustCompile(`^\{"step_index":\s*(\d{1,18}),\s*"source":\s*"[A-Z_]*",\s*"type":\s*"([A-Z_]*)",\s*"status":\s*"([A-Z_]*)"`)

const startBytes = 256

// lineBegins is how each line does.
var lineBegins = []byte(`{"step_index":`)

// line reads the line at sp; false for one that isn't a step attn can make out.
func (s *source) line(sp span) (entry, bool, error) {
	if sp.size() > maxLine {
		b, err := s.read(sp.start, startBytes)
		m := lineStart.FindSubmatch(b)
		if err != nil || m == nil {
			return entry{}, false, err
		}
		step, err := strconv.ParseInt(string(m[1]), 10, 64)
		if err != nil {
			return entry{}, false, nil //nolint:nilerr // lineStart's 18 digits always fit
		}
		return entry{span: sp, long: true, Step: step, Kind: string(m[2]), Status: string(m[3])}, true, nil
	}
	b, err := s.read(sp.start, sp.size())
	if err != nil {
		return entry{}, false, err
	}
	l, ok := parseLine(b)
	if i := bytes.LastIndex(b, lineBegins); !ok && i > 0 {
		l, ok = parseLine(b[i:]) // what comes before it was cut off as agy was killed
	}
	l.span = sp
	return l, ok, nil
}

// oddLines is how many lines in a row that attn can't make out say that agy writes
// them another way now: a kill leaves one, and a new kind of line may be a few.
const oddLines = 5

// writtenAnew reports whether odd such lines, the last there are, say so: fewer than
// that do where there is none before them that attn knows.
func writtenAnew(odd int64, known bool) bool { return odd >= oddLines || odd > 0 && !known }

// strange reports whether attn can't make out what comes last before at, for a read
// that hasn't come by those lines itself.
func (s *source) strange(ctx context.Context, at int64) (bool, error) {
	odd, known := 0, false
	err := s.back(ctx, at, func(sp span) (bool, error) {
		var err error
		if _, known, err = s.line(sp); !known {
			odd++
		}
		return !known && odd < oddLines, err
	})
	return odd > 0 && !known, err
}

func parseLine(b []byte) (entry, bool) {
	l := entry{Step: -1}
	if !decode(b, &l.record) || l.Step < 0 || l.Kind == "" {
		return entry{}, false
	}
	if at, err := time.Parse(time.RFC3339Nano, l.At); err == nil {
		l.at = at
	}
	return l, true
}

// decode decodes b into v, reporting whether it is JSON. A field of a type
// attn doesn't expect is left zero, rather than losing the rest.
func decode(b []byte, v any) bool {
	err := json.Unmarshal(b, v)
	_, mistyped := errors.AsType[*json.UnmarshalTypeError](err)
	return err == nil || mistyped
}

// goesOn reports whether l is one that agy writes only once every call before
// it is over: a call without a result then never had one.
func (l entry) goesOn() bool { return l.Kind == lineReply || l.Kind == lineCompaction }

// begins reports whether l can be the first step after a rewind, so that its
// number, used before, says there was one. A result can't be, nor is any other
// line known to be.
func (l entry) begins() bool { return l.goesOn() || l.arrives() }

// arrives reports whether l comes from outside the turn, whenever it likes: a
// prompt, or a message.
func (l entry) arrives() bool { return l.Kind == linePrompt || l.Kind == lineMessage }

// counts reports whether l says what tokens a response used.
func (l entry) counts() bool { return l.goesOn() && l.Input+l.CacheRead+l.Output > 0 }

// identity tells the response l is of from every other: agy's own id for it.
// Files from before agy wrote one have none, and there it is all that l says of
// when and how large the response was. Two alike would count as one.
func (l entry) identity() string {
	return cmp.Or(textutil.Clean(l.Response, maxIDRunes), fmt.Sprintf("%d %s %d+%d+%d", l.Step, textutil.Clean(l.At, maxIDRunes), l.Input, l.CacheRead, l.Output))
}
