package hookfile

import (
	"errors"
	"fmt"
	"slices"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/safefile"
)

// Put has the file at s.In run want, attn's hooks, where attns tells the
// command of any attn's hook. The hooks of another attn there are replaced on
// this Mac, since both would run, and left alone on a host (Edit.Theirs).
func Put(s harness.Site, want []Hook, attns func(command string) bool) (harness.Edit, error) {
	theirs := false
	edited, err := editAt(s, func(doc []byte) ([]byte, error) {
		if !s.OnHost {
			doc, err := RemoveHooks(doc, attns)
			if err != nil {
				return nil, err
			}
			return AddHooks(doc, want)
		}
		others, err := Events(doc, func(c string) bool { return attns(c) && !among(want, c) })
		if err != nil {
			return nil, err
		}
		if theirs = len(others) > 0; theirs {
			return doc, nil
		}
		return AddHooks(doc, want)
	})
	return harness.Edit{Changed: edited.Changed, Backup: edited.Backup, Theirs: theirs}, err
}

// Without is hooks but those of events.
func Without(hooks []Hook, events []string) []Hook {
	if len(events) == 0 {
		return hooks
	}
	return slices.DeleteFunc(slices.Clone(hooks), func(h Hook) bool { return slices.Contains(events, h.Event) })
}

// editAt is Edit of the file at s.In, or, where s is Dry, whether it would
// change.
func editAt(s harness.Site, change func([]byte) ([]byte, error)) (Edited, error) {
	if !s.Dry {
		return Edit(s.In, s.Backups, s.Now, change)
	}
	would, err := safefile.WouldChange(s.In, newFileMode, func(f safefile.File) ([]byte, error) { return change(f.Data) })
	if errors.Is(err, safefile.ErrNotRegular) {
		err = fmt.Errorf("%w: %w", ErrNotEditable, err)
	}
	return Edited{Changed: would}, err
}

// Take takes attn's hooks out of the file at s.In: every attn's on this Mac,
// and on a host those in want alone, which attn put there.
func Take(s harness.Site, want []Hook, attns func(command string) bool) (harness.Edit, error) {
	if s.OnHost {
		attns = func(command string) bool { return among(want, command) }
	}
	edited, err := Edit(s.In, s.Backups, s.Now, func(doc []byte) ([]byte, error) { return RemoveHooks(doc, attns) })
	return harness.Edit{Changed: edited.Changed, Backup: edited.Backup}, err
}

// PutInPlace is Put for a harness that knows each hook by its place in its
// event's list, and so forgets what you said of one that moves: attn's go in
// last, those there as they should be stay, and no other's moves.
func PutInPlace(s harness.Site, want []Hook, attns func(command string) bool) (harness.Edit, error) {
	theirs, ours := false, settles(s, attns)
	edited, err := editAt(s, func(doc []byte) ([]byte, error) {
		others, err := Events(doc, func(c string) bool { return attns(c) && !ours(c) })
		if err != nil {
			return nil, err
		}
		if theirs = len(others) > 0; theirs {
			return doc, nil
		}
		if doc, err = SettleHooks(doc, want, ours); err != nil {
			return nil, err
		}
		return AddHooks(doc, want)
	})
	return harness.Edit{Changed: edited.Changed, Backup: edited.Backup, Theirs: theirs}, err
}

// TakeInPlace is Take for such a harness.
func TakeInPlace(s harness.Site, attns func(command string) bool) (harness.Edit, error) {
	edited, err := Edit(s.In, s.Backups, s.Now, func(doc []byte) ([]byte, error) { return SettleHooks(doc, nil, settles(s, attns)) })
	return harness.Edit{Changed: edited.Changed, Backup: edited.Backup}, err
}

// settles tells which commands of attns are s's to put right or take out: every
// attn's on this Mac, and on a host those that run s.Attn, whichever build of
// it wrote them.
func settles(s harness.Site, attns func(command string) bool) func(command string) bool {
	if !s.OnHost {
		return attns
	}
	return func(command string) bool {
		event, ok := EventOf(command)
		return ok && attns(command) && command == Command(s.Attn, event)
	}
}

// Runs reports whether doc runs one of want.
func Runs(doc []byte, want []Hook) bool {
	events, err := Events(doc, func(command string) bool { return among(want, command) })
	return err == nil && len(events) > 0
}

// among reports whether one of hooks runs command.
func among(hooks []Hook, command string) bool {
	return slices.ContainsFunc(hooks, func(h Hook) bool { return h.Command == command })
}
