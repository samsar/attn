package harness

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

const (
	// promptRunes caps a prompt in a fact, wordsRunes an answer, and endRunes the
	// last paragraph of an answer longer than that.
	promptRunes = 1000
	wordsRunes  = 4000
	endRunes    = 1000
)

// PromptFact is the prompt text, typed at at.
func PromptFact(text string, at time.Time) *model.Fact {
	text, cut := textutil.Text(text, promptRunes)
	return &model.Fact{Text: text, Cut: cut, At: at, From: model.FromTranscript}
}

// WordsFact is the answer text, given whole, written at at: as much of it as a
// fact holds and, where that isn't all, its last paragraph.
func WordsFact(text string, at time.Time) *model.Fact {
	begins, cut := textutil.Text(text, wordsRunes)
	f := &model.Fact{Text: begins, Cut: cut, At: at, From: model.FromTranscript}
	if !cut {
		return f
	}
	text, _ = textutil.Text(text, 0)
	if i := strings.LastIndex(text, "\n\n"); i >= 0 && utf8.RuneCountInString(text[i+2:]) <= endRunes {
		f.End = strings.Clone(text[i+2:])
	}
	return f
}
