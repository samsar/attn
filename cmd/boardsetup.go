package cmd

import (
	"cmp"
	"context"
	"io"
	"slices"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/news"
	"github.com/samsar/attn/internal/setup"
	"github.com/samsar/attn/internal/version"
)

// boardSetup is attn's setup for the board: attn setup's own, which says
// nothing of its own on the board's screen. Each call looks afresh, a board
// staying open for days.
type boardSetup struct{ d deps }

func (b boardSetup) settingUp() (settingUp, error) {
	b.d.stdout, b.d.stderr = io.Discard, io.Discard
	return b.d.settingUp()
}

// Glance looks whether something is left to set up, and what there is to say of
// versions. It runs nothing, and asks GitHub at most once a day, where you had
// attn do that.
func (b boardSetup) Glance(ctx context.Context) model.SetupGlance {
	s, err := b.settingUp()
	if err != nil {
		return model.SetupGlance{}
	}
	a, err := setup.Read(s.h)
	if err != nil {
		return model.SetupGlance{}
	}
	g := model.SetupGlance{Newest: s.newerAttn(ctx, a), Notes: s.notes(a)}
	if s.blocked() != "" || s.unread != "" || s.attnErr != nil {
		return g
	}
	in := 0
	for _, id := range s.found() {
		k, _ := adapter.Kinds.Get(id)
		c := model.SetupCLI{ID: id, Name: setupName(id)}
		_, put := a.Hooks[id]
		switch {
		case k.Hooks.Stand(s.site(k)).In:
			in++
		case put:
			g.Broken = append(g.Broken, c)
		case !slices.Contains(a.Offered, id):
			g.New = append(g.New, c)
		}
	}
	g.Off = a.Later && in == 0
	g.Ask = !a.Answered() && s.h.Asks() && len(g.New) > 0
	return g
}

// notes are what the board tells you now, once: what a daemon left for it, and
// what this version brought where the board last opened as an earlier one.
func (s settingUp) notes(a setup.Answers) []string {
	notes, seen := a.Notes, a.Seen
	if version.IsRelease() && version.Version != a.Seen {
		seen = version.Version
		if version.Newer(version.Version, a.Seen) || a.Seen == "" && !s.h.Asks() {
			notes = append(notes, upgraded(cmp.Or(a.Seen, "v0.0.0")))
		}
	}
	if len(a.Notes) == 0 && seen == a.Seen {
		return nil
	}
	err := setup.Change(s.h, func(now *setup.Answers) {
		now.Notes = slices.DeleteFunc(now.Notes, func(n string) bool { return slices.Contains(a.Notes, n) })
		now.Seen = seen
	})
	if err != nil {
		return nil // or every glance would say it again
	}
	return notes
}

// upgraded says which attn this is after version from, and what is new.
func upgraded(from string) string {
	words := "attn is now " + version.Tag(version.Version)
	since := news.Since(from, version.Version)
	if len(since) == 0 {
		return words
	}
	return words + ": " + since[0].Headline + ". The palette's What's new says more"
}

// Look is what setup would do here with everything chosen but what asks a
// server.
func (b boardSetup) Look(ctx context.Context) model.Setup {
	s, err := b.settingUp()
	if err != nil {
		return model.Setup{Blocked: err.Error()}
	}
	return s.look(ctx, model.SetupChoice{CLIs: s.found(), Login: true})
}

// Do does choice.
func (b boardSetup) Do(ctx context.Context, choice model.SetupChoice, said func(model.Setup)) model.Setup {
	s, err := b.settingUp()
	if err != nil {
		return model.Setup{Blocked: err.Error()}
	}
	return s.do(ctx, s.look(ctx, choice), choice, said)
}

// Later notes that setup showed you the harnesses found here and you chose
// nothing.
func (b boardSetup) Later(context.Context) error {
	s, err := b.settingUp()
	if err != nil {
		return err
	}
	return setup.Change(s.h, func(a *setup.Answers) {
		a.Offer(s.found()...)
		if !a.Answered() {
			a.At, a.Later = b.d.now(), true
		}
	})
}
