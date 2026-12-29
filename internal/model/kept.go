package model

import (
	"cmp"
	"fmt"
	"time"
)

// Keep is whose transcripts attn copies before Claude Code deletes them:
// config.yaml's transcripts: keep:.
type Keep string

const (
	KeepAll   Keep = "all"   // every agent's, on the board or archived
	KeepBoard Keep = "board" // those of agents on the board
	KeepOff   Keep = "off"
)

// Known reports whether k is one of the above.
func (k Keep) Known() bool { return k == KeepAll || k == KeepBoard || k == KeepOff }

// DefaultKeptMax is the most attn's copies take, compressed, unless
// config.yaml says otherwise.
const DefaultKeptMax = 1 << 30

// TranscriptsSetting is config.yaml's transcripts:. The zero value is the
// default: every agent's, up to DefaultKeptMax.
type TranscriptsSetting struct {
	Keep Keep
	Max  int64
}

// Keeps is whose transcripts attn copies.
func (s TranscriptsSetting) Keeps() Keep { return cmp.Or(s.Keep, KeepAll) }

// MaxBytes is the most the copies take, compressed.
func (s TranscriptsSetting) MaxBytes() int64 { return cmp.Or(s.Max, DefaultKeptMax) }

// AgentTranscript is how the transcript of an agent's current conversation
// stands against Claude Code's cleanup, which deletes one unused for
// PeriodDays (cleanupPeriodDays).
type AgentTranscript struct {
	// DeletesAt is when Claude may delete it, unless it is used before then,
	// and UnusedSince when it was last used; both zero once it is gone.
	DeletesAt   time.Time `json:"deletes_at,omitzero"`
	UnusedSince time.Time `json:"unused_since,omitzero"`
	PeriodDays  int       `json:"period_days"`
	// KeptAt is when attn copied it and KeptBytes the copy's size on disk;
	// zero while attn has none.
	KeptAt    time.Time `json:"kept_at,omitzero"`
	KeptBytes int64     `json:"kept_bytes,omitempty"`
	// DeletedAt is when attn found that Claude had deleted it while attn had
	// a copy; Gone means it is deleted and attn has none.
	DeletedAt time.Time `json:"deleted_at,omitzero"`
	Gone      bool      `json:"gone,omitempty"`
}

// Words is t as the agent's view and attn agent show say it at now, whose
// location the dates are in.
func (t AgentTranscript) Words(now time.Time) string {
	switch {
	case t.Gone:
		return "gone: Claude deleted it; attn kept no copy"
	case !t.DeletedAt.IsZero():
		return "Claude deleted it " + keptDay(t.DeletedAt, now) + " · attn's copy, kept " + keptDay(t.KeptAt, now)
	case !t.KeptAt.IsZero():
		return "kept by attn since " + keptDay(t.KeptAt, now) + " · " + FormatBytes(uint64(max(t.KeptBytes, 0)))
	}
	return fmt.Sprintf("Claude deletes it %s · unused since %s (cleanupPeriodDays %d)",
		keptDay(t.DeletesAt, now), keptDay(t.UnusedSince, now), t.PeriodDays)
}

// NoneWords says, where the transcript would show, why there is none to read
// once t is Gone.
func (t AgentTranscript) NoneWords() string {
	return fmt.Sprintf("Claude deleted its transcript after %d days unused · attn kept no copy", t.PeriodDays)
}

// AbsentWords says, where something Claude's own transcript tells would show,
// why it can't: Claude deleted it, and attn kept no copy, or has one, of which
// copied says what there is to know. It is empty while Claude has it.
func (t AgentTranscript) AbsentWords(copied string) string {
	switch {
	case t.Gone:
		return t.NoneWords()
	case !t.DeletedAt.IsZero():
		return "Claude deleted its transcript · " + copied
	}
	return ""
}

// NoCopyNow is AbsentWords' copied for a copy gone since attn last looked.
const NoCopyNow = "attn has no copy now"

// NoEarlierTranscript says so of an earlier conversation of an agent of w's,
// which may never have had one.
func (w HarnessWords) NoEarlierTranscript() string {
	return w.Word + " keeps no transcript of it, and attn has no copy"
}

// NoTranscript says so of the conversation an agent of w's is in. Whether one
// never began or is gone, the read doesn't tell, unless w says what it writes.
func (w HarnessWords) NoTranscript() string {
	if w.Unwritten != "" {
		return "no transcript yet: " + w.Unwritten
	}
	return "nothing to read: nothing has been said in it yet, or " + w.Word + " no longer keeps it"
}

// keptDay is t's day as the words about a transcript write it at now, with its
// year when that isn't now's: a period can be years long.
func keptDay(t, now time.Time) string {
	t = t.In(now.Location())
	if t.Year() != now.Year() {
		return t.Format("Jan 2, 2006")
	}
	return t.Format("Jan 2")
}

// CopyWords says, for the line over it, that t is read from attn's copy: when
// Claude deleted its own and when attn made the copy, then resumes, what a
// resume does with it, if given. The dates are as at now, in its location. It
// is empty for a transcript read from Claude's own file.
func (t Transcript) CopyWords(now time.Time, resumes string) string {
	if t.KeptAt.IsZero() {
		return ""
	}
	words := "Claude deleted this transcript " + keptDay(t.DeletedAt, now) + " · attn's copy, kept " + keptDay(t.KeptAt, now)
	if resumes != "" {
		words += " · " + resumes
	}
	return words
}

// TranscriptsStatus is how attn's keeping of transcripts stands, as its last
// pass left it.
type TranscriptsStatus struct {
	// PeriodDays is how long Claude Code keeps an unused transcript;
	// PeriodSet says a settings file sets it, and Unreadable are the settings
	// files attn couldn't read it from.
	PeriodDays int      `json:"period_days"`
	PeriodSet  bool     `json:"period_set"`
	Unreadable []string `json:"unreadable,omitempty"`
	// Keep and MaxBytes are config.yaml's transcripts: in use, unless
	// SettingUnread: attn couldn't read it since the daemon started, so it
	// makes no copies and drops none for room.
	Keep          Keep  `json:"keep"`
	MaxBytes      int64 `json:"max_bytes"`
	SettingUnread bool  `json:"setting_unread,omitempty"`
	// Agents counts the agents with a copy, Copies the copies, and Bytes
	// their size on disk.
	Agents int   `json:"agents"`
	Copies int   `json:"copies"`
	Bytes  int64 `json:"bytes"`
	// Dropped counts the copies attn deleted to stay under MaxBytes since
	// DroppedSince, the first of them since the daemon started, and NoRoom
	// the transcripts due a copy that don't fit under it. Lost counts copies
	// whose files were gone as the daemon started, and Unrecorded those it
	// removed then, as attn.db had no record of them.
	Dropped      int       `json:"dropped,omitempty"`
	DroppedSince time.Time `json:"dropped_since,omitzero"`
	NoRoom       int       `json:"no_room,omitempty"`
	Lost         int       `json:"lost,omitempty"`
	Unrecorded   int       `json:"unrecorded,omitempty"`
	// LowSpace says the disk has too little free for attn to copy more.
	LowSpace bool `json:"low_space,omitempty"`
	// LastError is why the last copy, read of a copy or restore that failed
	// did, ErrorAgent whose it was ("" for a whole pass), and ErrorAt when;
	// empty once it went well.
	LastError  string    `json:"last_error,omitempty"`
	ErrorAgent string    `json:"error_agent,omitempty"`
	ErrorAt    time.Time `json:"error_at,omitzero"`
	LastPassAt time.Time `json:"last_pass_at,omitzero"`
}

// IndexWords says, over a transcript only the search index still has, that it
// is all there is.
const IndexWords = "this transcript was deleted, and attn kept no copy · these prompts and replies are all there is · it can't be resumed"

// IndexReport is IndexWords of a subagent's report: attn copies conversations'
// transcripts, not their subagents', so its conversation may still have one.
const IndexReport = "this subagent's transcript was deleted · its report, which attn's search index kept, is all there is"

// IndexedWords says over a transcript read from the search index, or item's of its,
// what it is: all there is, or, with apart, what attn has of it while the host of
// that name isn't answering.
func IndexedWords(item, apart string) string {
	switch {
	case apart != "" && item != "":
		return apart + " isn't answering · this subagent's report, which attn's search index has, is all there is to read until it does"
	case apart != "":
		return apart + " isn't answering · these prompts and replies, which attn's search index has, are all there is to read until it does"
	case item != "":
		return IndexReport
	}
	return IndexWords
}
