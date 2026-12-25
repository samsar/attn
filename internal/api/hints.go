package api

import (
	"context"
	"log/slog"
	"maps"
	"strconv"
	"time"

	"github.com/samsar/attn/internal/model"
)

const (
	// hintTimeout bounds telling attn's tmux what needs you or where the status
	// line shows: it answers in milliseconds, and a stuck call mustn't hold up
	// the next change.
	hintTimeout = time.Second
	// When the node rejects what it was told, it is told again at the next
	// change or, with none, after hintRetry, doubling up to maxHintRetry (the
	// daemon's slowest poll).
	hintRetry    = 2 * time.Second
	maxHintRetry = 15 * time.Second
)

// RunHints keeps the status lines of the runs attn hosts in step with the
// state and config.yaml until ctx ends: what each run's line says where a
// board shows it (how many other agents need you, and of how many attn can't
// tell), and, per config.yaml's status_line and view, which open terminals show
// one and how much (each attach, switch and move sets its own terminal's). It
// tells the node at once and after every change the watch streams hear of,
// sending each run only when its words change and the terminals only when the
// setting or view does, and retries what the node rejected. The log says once
// that it can't, and once that it can again.
func (s *Server) RunHints(ctx context.Context) {
	var (
		told     map[string]string
		toldLine model.StatusLine // none until the node takes one
		toldView model.View
		hinting  = telling{
			warn: "can't say in attn's tmux what needs you; the board's own tab may say less than the board",
			ok:   "can say in attn's tmux what needs you again",
		}
		lining = telling{
			warn: "can't set the status lines in attn's tmux as config.yaml's status_line says; the terminals open keep theirs",
			ok:   "can set the status lines in attn's tmux again",
		}
		retry time.Duration // zero while the node takes them
	)
	for {
		failed := false
		if line, view := s.opts.Keys.StatusLine(), s.opts.Keys.View(); line != toldLine || view != toldView {
			err := tellWithin(ctx, func(ctx context.Context) error { return s.opts.Node.StatusLines(ctx, line, view) })
			switch {
			case ctx.Err() != nil:
				return
			case lining.took(s.log, err):
				toldLine, toldView = line, view
			default:
				failed = true
			}
		}
		if hints := s.hints(); !maps.Equal(hints, told) {
			err := tellWithin(ctx, func(ctx context.Context) error { return s.opts.Node.Hint(ctx, changedHints(told, hints)) })
			switch {
			case ctx.Err() != nil:
				return
			case hinting.took(s.log, err):
				told = hints
			default:
				told, failed = nil, true
			}
		}
		if failed {
			retry = min(max(2*retry, hintRetry), maxHintRetry)
		} else {
			retry = 0
		}
		var again <-chan time.Time
		if retry > 0 {
			again = time.After(retry)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.hub.changed:
		case <-again:
		}
	}
}

// tellWithin calls tell with a hintTimeout bound on ctx.
func tellWithin(ctx context.Context, tell func(context.Context) error) error {
	asked, cancel := context.WithTimeout(ctx, hintTimeout)
	defer cancel()
	return tell(asked)
}

// telling tracks one kind of thing RunHints tells the node: the error it
// last failed with ("" while the node takes it), and the warn and ok log
// lines when that changes.
type telling struct {
	warn, ok string
	failing  string
}

// took reports whether the node took what it was told (err is its answer),
// logging a failure once for as long as it fails the same way.
func (t *telling) took(log *slog.Logger, err error) bool {
	if err != nil {
		if err.Error() != t.failing {
			t.failing = err.Error()
			log.Warn(t.warn, "err", err)
		}
		return false
	}
	if t.failing != "" {
		t.failing = ""
		log.Info(t.ok)
	}
	return true
}

// hints is what each run attn hosts on this Mac says about the other agents
// that need you, or that attn can't tell of, by run id: the runs the node hosts
// now that the state's agents own, on the board or not (an archived agent's
// Claude may still be open). The counts are the board's (model.Attention), less
// the run's own agent if the board counts it. A host's runs show no hints: a
// slow host would fail every hint here for a line saying how many others need
// you.
func (s *Server) hints() map[string]string {
	live := map[string]bool{}
	for _, r := range s.opts.Node.Snapshot().Runs {
		live[r.RunID] = r.RunID != ""
	}
	board := s.opts.State.Board("")
	own := map[string]model.Attention{}
	for _, c := range board.Columns {
		for _, a := range c.Rows {
			var n model.Attention
			n.Of(a)
			own[a.ID] = n
		}
	}
	all := board.Attends()
	hints := map[string]string{}
	for _, a := range s.opts.State.Agents().Agents {
		if !a.Hosted() || a.Remote() || !live[a.RunID] {
			continue
		}
		hints[a.RunID] = others(all.NeedsYou-own[a.ID].NeedsYou, all.Unknown-own[a.ID].Unknown)
	}
	return hints
}

// changedHints is the part of hints not yet told: each run that is new or
// says something else now.
func changedHints(told, hints map[string]string) map[string]string {
	changed := map[string]string{}
	for run, words := range hints {
		if was, ok := told[run]; !ok || was != words {
			changed[run] = words
		}
	}
	return changed
}

// others says of how many other agents need you, and of how many attn can't
// tell, as a run's status line does: each left out for none, "" for neither.
func others(needYou, unknown int) string {
	switch {
	case needYou <= 0 && unknown <= 0:
		return ""
	case needYou <= 0:
		return model.HintGap + strconv.Itoa(unknown) + " other unknown"
	}
	words := "◆ 1 other needs you"
	if needYou > 1 {
		words = "◆ " + strconv.Itoa(needYou) + " others need you"
	}
	if unknown > 0 {
		words += model.HintGap + strconv.Itoa(unknown) + " unknown"
	}
	return words
}
