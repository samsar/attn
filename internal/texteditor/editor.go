// Package texteditor is how attn opens a file in the editor you use: $VISUAL,
// else $EDITOR, else vi.
package texteditor

import (
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/samsar/attn/internal/textutil"
)

// fallback is the editor every Unix has.
const fallback = "vi"

// Command is what opens file in your editor, for exec without a shell. The
// variable may hold arguments ("code -w"), split as a shell splits them:
// quotes and backslashes keep a space in a word, and nothing else is special.
func Command(getenv func(string) string, file string) ([]string, error) {
	for _, name := range []string{"VISUAL", "EDITOR"} {
		words, err := split(getenv(name))
		if err != nil {
			return nil, fmt.Errorf("$%s %w", name, err)
		}
		if len(words) > 0 {
			return append(words, file), nil
		}
	}
	return []string{fallback, file}, nil
}

// Failure is why editor, a command's first word, didn't open or end well: err,
// of running it, in words.
func Failure(editor string, err error) error {
	name := textutil.OneLine(filepath.Base(editor))
	if ended, ran := errors.AsType[*exec.ExitError](err); ran {
		return fmt.Errorf("your editor, %s, failed: %w", name, ended)
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("there is no %s, which $VISUAL or $EDITOR names", name)
	}
	return err
}

var (
	errOpenQuote = errors.New("has a quote that isn't closed")
	errLoneSlash = errors.New("ends in a backslash")
)

// split is s's words as a POSIX shell splits them, before any expansion.
func split(s string) ([]string, error) {
	var (
		words []string
		word  strings.Builder
		in    bool // a word has begun, "" included
		quote rune // the quote open, 0 for none
	)
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case quote == '\'' && r != quote, quote == '"' && r != quote && r != '\\':
			word.WriteRune(r)
		case quote != 0 && r == quote:
			quote = 0
		case r == '\\':
			if i++; i == len(rs) {
				return nil, errLoneSlash
			}
			// In double quotes it escapes only what is special there.
			if quote == '"' && !strings.ContainsRune("\"\\$`", rs[i]) {
				word.WriteRune(r)
			}
			word.WriteRune(rs[i])
			in = true
		case r == '\'' || r == '"':
			quote, in = r, true
		case strings.ContainsRune(" \t\n", r):
			if in {
				words = append(words, word.String())
				word.Reset()
				in = false
			}
		default:
			word.WriteRune(r)
			in = true
		}
	}
	if quote != 0 {
		return nil, errOpenQuote
	}
	if in {
		words = append(words, word.String())
	}
	return words, nil
}
