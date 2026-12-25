package antigravity

import (
	"encoding/binary"
	"slices"
	"time"

	"github.com/samsar/attn/internal/textutil"
)

// A step's status in agy's steps table, from the names in agy's own binary
// (1.6.4). It counts 0 to 12; attn has seen or can name only these, and any
// other is one it doesn't know.
const (
	statusPending     = 1
	statusRunning     = 2
	statusDone        = 3
	statusCanceled    = 6
	statusError       = 7
	statusGenerating  = 8
	statusWaiting     = 9
	statusInterrupted = 12
)

// The step types attn tells apart; any other counts as a step of the agent's.
const (
	stepPrompt = 14
	stepReply  = 15
	stepError  = 17
	// stepSystem is a message agy itself gives the agent, such as a
	// subagent's report. It can begin a turn as a prompt does.
	stepSystem = 101
	stepTool   = 132
)

var stepTypes = []int{stepPrompt, stepReply, stepError, stepSystem, stepTool}

// toolQuestion is agy's tool that asks the user something.
const toolQuestion = "ask_question"

const maxToolRunes = 80

// step is a row of the steps table with what attn reads of its payload.
type step struct {
	idx    int64
	kind   int
	status int
	// tool is the tool a tool step calls, "" where the payload doesn't say.
	tool string
	// said is the newest status in the payload's own history, and at when the
	// step got it; zero where the payload has no history attn can read. at
	// falls back to when the step was made.
	said int
	at   time.Time
	// waited is when it began to wait for you, each time.
	waited []time.Time
	// final marks an error step as the last of its turn: agy writes one for
	// each time it tries a model again, and goes on.
	final bool
}

func (s step) unfinished() bool {
	switch s.status {
	case statusPending, statusRunning, statusGenerating, statusWaiting:
		return true
	}
	return false
}

func (s step) known() bool {
	switch s.status {
	case statusDone, statusCanceled, statusError, statusInterrupted:
		return true
	}
	return s.unfinished()
}

// failed reports whether s says that the model gave no answer: a reply that went
// wrong, as one its filter blocked, or the error step that agy writes some
// milliseconds after it.
func (s step) failed() bool {
	return s.kind == stepError || s.kind == stepReply && s.status == statusError
}

// marked reports whether s was marked canceled by an agy that opened the
// conversation, not by the one whose step it is: that agy sets the status and
// leaves the history as it was, where a cancel, or a no, is added to it. The
// agy whose step it is goes on with it as if nothing had happened, and writes
// its own status over the mark as it ends (seen on 1.6.4 with a step waiting
// for approval, and with a command running in the background).
func (s step) marked() bool {
	return s.status == statusCanceled && step{status: s.said}.unfinished()
}

// waits reports whether s waits for you, whoever marked it canceled.
func (s step) waits() bool {
	return s.status == statusWaiting || s.marked() && s.said == statusWaiting
}

// The fields of a step's payload that attn reads, a protobuf message agy
// doesn't document (as of 1.6.4).
const (
	fieldKind     = 1
	fieldMetadata = 5
	fieldError    = 24 // of an error step

	metaMade    = 1 // a timestamp
	metaCall    = 4
	callTool    = 2
	metaHistory = 26 // entries, each a status and its timestamp
	historyItem = 1
	itemStatus  = 1
	itemAt      = 2

	errorFinal = 5

	stampSeconds = 1
	stampNanos   = 2
)

// readPayload fills in s from payload, which may be cut short. Of two agys on a
// conversation one that changes its step writes it over the other's in that place, but
// for the row's type (seen on 1.6.4). A payload of any other type than those is one
// attn misreads, so nothing of it is used.
func (s *step) readPayload(payload []byte) {
	var made, at time.Time
	read := *s
	fields(payload, func(f field) {
		switch f.number {
		case fieldKind:
			read.kind = int(f.varint) //nolint:gosec // G115: compared with those there are below
		case fieldMetadata:
			fields(f.bytes, func(f field) {
				switch f.number {
				case metaMade:
					made = stamp(f)
				case metaCall:
					fields(f.bytes, func(f field) {
						if f.number == callTool && !f.cut {
							read.tool = textutil.Clean(string(f.bytes), maxToolRunes)
						}
					})
				case metaHistory:
					fields(f.bytes, func(f field) {
						if f.number != historyItem || f.cut {
							return
						}
						if read.said, at = historyEntry(f.bytes); read.said == statusWaiting {
							read.waited = append(read.waited, at)
						}
					})
				}
			})
		case fieldError:
			fields(f.bytes, func(f field) {
				if f.number == errorFinal {
					read.final = f.varint != 0
				}
			})
		}
	})
	if read.kind != s.kind && !slices.Contains(stepTypes, read.kind) {
		return
	}
	*s = read
	if s.at = at; at.IsZero() {
		s.said, s.at = 0, made
	}
}

// historyEntry reads one status of a step's history and when it got it.
func historyEntry(b []byte) (status int, at time.Time) {
	fields(b, func(f field) {
		switch f.number {
		case itemStatus:
			status = int(f.varint) //nolint:gosec // G115: one attn doesn't know matches no status
		case itemAt:
			at = stamp(f)
		}
	})
	return status, at
}

// stamp reads a protobuf timestamp; zero for one that says no second.
func stamp(f field) time.Time {
	var seconds, nanos int64
	fields(f.bytes, func(f field) {
		switch f.number {
		case stampSeconds:
			seconds = int64(f.varint) //nolint:gosec // G115: a time so far off is no time
		case stampNanos:
			nanos = int64(f.varint) //nolint:gosec // G115: the same
		}
	})
	if seconds <= 0 || nanos < 0 || nanos >= int64(time.Second) {
		return time.Time{}
	}
	return time.Unix(seconds, nanos)
}

// field is one field of a protobuf message: a varint's value, or the bytes of
// a string, a message or packed numbers. cut says the message ended before
// they did.
type field struct {
	number int
	varint uint64
	bytes  []byte
	cut    bool
}

// fields calls visit for each field of msg, in order, up to its end or to the
// first bytes that are no field.
func fields(msg []byte, visit func(field)) {
	for len(msg) > 0 {
		key, n := binary.Uvarint(msg)
		if n <= 0 || key>>3 == 0 || key>>3 > 1<<29-1 {
			return
		}
		msg = msg[n:]
		f := field{number: int(key >> 3)}
		switch key & 7 {
		case 0:
			v, n := binary.Uvarint(msg)
			if n <= 0 {
				return
			}
			f.varint, msg = v, msg[n:]
		case 1:
			msg = msg[min(8, len(msg)):]
		case 2:
			size, n := binary.Uvarint(msg)
			if n <= 0 {
				return
			}
			msg = msg[n:]
			f.cut = size > uint64(len(msg))
			f.bytes = msg[:min(size, uint64(len(msg)))]
			msg = msg[len(f.bytes):]
		case 5:
			msg = msg[min(4, len(msg)):]
		default:
			return
		}
		visit(f)
	}
}
