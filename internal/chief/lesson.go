package chief

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
)

// What the chief learns from how its work went, each waiting on your yes: a lesson,
// a line of its memory, and a change to its own instructions, prompt.local.md, which
// a yes alone has attn write.

const (
	// maxChange is of the lines a change to the instructions takes out, and of
	// those it puts in, in characters, and maxInstructions of them all, in bytes.
	maxChange       = 600
	maxInstructions = 20_000
)

// Lesson is l as attn keeps it: a line of memory's, refused, never cut, where it is
// too long for one.
func Lesson(text string) (string, error) {
	line, _ := Scrub(clean(text, 0))
	line = clean(line, 0)
	switch {
	case line == "":
		return "", errors.New("text is required: the lesson, in one line")
	case len(line) > memory.MaxText:
		return "", fmt.Errorf("text is %d bytes, and a lesson is %d at most: one thing, in one line", len(line), memory.MaxText)
	}
	return line, nil
}

// OwnWords reports whether text is, whole, one or more sentences or lines of what
// you wrote, said: as you wrote them but for case, spaces and the mark at their end.
// Part of a sentence isn't, as what it leaves out may turn it round, nor a question,
// nor what may be another's words you passed on (ownPart).
func OwnWords(text string, said []string) bool {
	text = strings.TrimRight(lowered(text), ".! ")
	if text == "" {
		return false
	}
	return slices.ContainsFunc(said, func(s string) bool {
		s = lowered(ownPart(s))
		for from := 0; ; {
			i := strings.Index(s[from:], text)
			if i < 0 {
				return false
			}
			i += from
			if begins(s[:i]) && ends(s[i+len(text):]) {
				return true
			}
			from = i + 1
		}
	})
}

// What may be another's words in yours: what you pasted, code, quotes and quoted
// lines, each left as notOwn, which no lesson holds.
var (
	passedOn = regexp.MustCompile("(?s)<pasted_content\\b.*?(?:</pasted_content[^>]*>|\\z)|```.*?(?:```|\\z)|“[^”]*(?:”|\\z)|\"[^\"]*(?:\"|\\z)|(?m:^[ \\t]*>.*$)")
	colon    = regexp.MustCompile(`:(?:\s|\z)`)
)

const notOwn = "\x00"

// ownPart is what is surely yours of s, something you wrote: it ends at the first
// colon, as what comes after may be passed on, or be what you said not to do.
func ownPart(s string) string {
	s = passedOn.ReplaceAllString(s, notOwn)
	if at := colon.FindStringIndex(s); at != nil {
		s = s[:at[0]] + notOwn
	}
	return s
}

// lowered is s in lower case, a space between words and a line break between lines.
func lowered(s string) string {
	var lines []string
	for line := range strings.Lines(strings.ToLower(s)) {
		if line = strings.Join(strings.Fields(line), " "); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

// begins reports whether a sentence or a line begins after before.
func begins(before string) bool {
	line := before[strings.LastIndexByte(before, '\n')+1:]
	if strings.Trim(line, "-*• ") == "" {
		return true
	}
	return strings.HasSuffix(before, ". ") || strings.HasSuffix(before, "! ") || strings.HasSuffix(before, "? ")
}

// ends reports whether a sentence or a line ends before after.
func ends(after string) bool {
	rest := strings.TrimLeft(after, ".!")
	return rest == "" || rest[0] == '\n' || rest[0] == ' ' && len(rest) < len(after)
}

// Instructions is your part of the desk's prompt, prompt.local.md, and when it was
// last written; "" where there is none yet.
func (d *Desk) Instructions() (string, time.Time, error) {
	text, err := ReadInstructions(d.Home())
	if err != nil || text == "" {
		return "", time.Time{}, err
	}
	info, err := os.Stat(filepath.Join(d.Home(), localPromptFile))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("read the chief's instructions: %w", err)
	}
	return text, info.ModTime(), nil
}

// ReadInstructions is your part of the prompt of the desk whose home is dir, "" for
// none yet.
func ReadInstructions(dir string) (string, error) {
	path := filepath.Join(dir, localPromptFile)
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	return string(b), nil
}

// WriteInstructions writes text as your part of the desk's prompt, which the desk
// runs on from its next safe point.
func (d *Desk) WriteInstructions(text string) error {
	if err := ensureDir(d.Home()); err != nil {
		return err
	}
	path := filepath.Join(d.Home(), localPromptFile)
	if to, err := filepath.EvalSymlinks(path); err == nil {
		path = to // a link of yours, to where you keep it, stays one
	}
	return writeFile(path, []byte(text))
}

// InstructionsChange is c as attn keeps it, its lines cleaned and scrubbed.
func InstructionsChange(c model.InstructionsChange) (model.InstructionsChange, error) {
	var err error
	if c.Out, err = taskWords("replace", strings.Trim(c.Out, "\n"), maxChange, true); err != nil {
		return c, err
	}
	if c.In, err = taskWords("with", strings.Trim(c.In, "\n"), maxChange, true); err != nil {
		return c, err
	}
	if c.Out == c.In {
		return c, errors.New("replace and with are the same: say what would change")
	}
	return c, nil
}

// ErrNoSuchLines means a change's lines to take out aren't in the instructions, or
// are there more than once.
var ErrNoSuchLines = errors.New("replace must be whole lines that your instructions hold once")

// Changed is text, your part of the desk's prompt, with c made to it.
func Changed(text string, c model.InstructionsChange) (string, error) {
	lines := trimmedLines(text)
	in := trimmedLines(c.In)
	if c.Out == "" {
		lines = append(lines, in...)
	} else {
		out := trimmedLines(c.Out)
		at := -1
		for i := 0; i+len(out) <= len(lines); i++ {
			if !slices.Equal(lines[i:i+len(out)], out) {
				continue
			}
			if at >= 0 {
				return "", ErrNoSuchLines
			}
			at = i
		}
		if at < 0 {
			return "", ErrNoSuchLines
		}
		lines = slices.Replace(lines, at, at+len(out), in...)
	}
	changed := strings.Trim(strings.Join(lines, "\n"), "\n")
	if changed != "" {
		changed += "\n"
	}
	if len(changed) > maxInstructions {
		return "", fmt.Errorf("the instructions would be %d bytes, past the %d they may be: shorten what is there", len(changed), maxInstructions)
	}
	return changed, nil
}

// trimmedLines is text's lines without the spaces at their ends, none for no text.
func trimmedLines(text string) []string {
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t\r")
	}
	return lines
}
