package antigravity

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

// newestRead is how many of a home's conversations Check reads, the last
// written to.
const newestRead = 5

// Check is what a doctor says of what agy keeps in its home.
type Check struct {
	// Dir is where agy keeps it, and None says that it has no conversation yet.
	Dir  string
	None bool
	// List says why attn can't read agy's list of its conversations, "" where it
	// can.
	List string
	// Unknown is how many of the Newest conversations can't be read, or are
	// written in a way attn doesn't know, and Why what is amiss with the last
	// written of them. It never names a conversation.
	Unknown, Newest int
	Why             string
}

// CheckHome reads what agy keeps in home as attn does to show its sessions,
// whether one runs or not. What agy holds locked, or is making, says nothing.
func CheckHome(ctx context.Context, home string) (Check, error) {
	c := Check{Dir: filepath.Join(home, stateDir)}
	names, err := newest(filepath.Join(c.Dir, stepsDir))
	if err != nil {
		return c, fmt.Errorf("list its conversations: %w", cause(err))
	}
	c.None = len(names) == 0
	r := reader{}
	if _, err := r.summaries(ctx, filepath.Join(c.Dir, summaries), nil, nil); amiss(err) {
		c.List = amissWords(err)
	}
	now := time.Now()
	for _, name := range names[:min(len(names), newestRead)] {
		got, err := r.steps(ctx, filepath.Join(c.Dir, stepsDir, name), wanted{came: stay{after: now, by: now}})
		if err == nil {
			err = got.unknown()
		}
		if errors.Is(err, errNoDatabase) || errors.Is(err, node.ErrLocked) {
			continue
		}
		c.Newest++
		if err != nil {
			c.Unknown++
			c.Why = cmp.Or(c.Why, amissWords(err))
		}
	}
	return c, ctx.Err()
}

// newest are the names of the conversations' databases in dir, the last written
// first; none where agy has made no such folder yet.
func newest(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	at := map[string]time.Time{}
	var names []string
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), stepsEnd) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue // gone since it was listed
		}
		names, at[e.Name()] = append(names, e.Name()), info.ModTime()
	}
	slices.SortStableFunc(names, func(a, b string) int { return at[b].Compare(at[a]) })
	return names, nil
}

// unknown is what of s attn doesn't know, nil where it knows all of it.
func (s steps) unknown() error {
	all := slices.Clone(s.open)
	if s.last != nil {
		all = append(all, *s.last)
	}
	for _, o := range all {
		switch {
		case !o.known():
			return fmt.Errorf("%w: a step with status %d", errFormat, o.status)
		case o.at.IsZero():
			return fmt.Errorf("%w: a step with no time in it", errFormat)
		}
	}
	return nil
}

func amiss(err error) bool {
	return err != nil && !errors.Is(err, errNoDatabase) && !errors.Is(err, node.ErrLocked)
}

// amissWords is err without what every one of its kind says.
func amissWords(err error) string {
	return textutil.Clean(strings.TrimPrefix(err.Error(), errFormat.Error()+": "), maxDetail)
}
