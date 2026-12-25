package tmux

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// tmux's status line is the only part of tmux attn shows. In a terminal
// showing a run it says the agent is in attn's tmux and how to leave; in a
// board's own tab (attn attach --board), where the board's toasts are out
// of sight, it says what else needs you and how to get back. A run's note
// (SetNote) replaces either. config.yaml's status_line picks where it shows
// (on, board, off) and view picks how much (full, or zen: the detach key
// alone). tmux keeps one status line per session, so each attach, switch
// and move sets it for the terminal about to show the run, and the daemon
// resets open terminals when the settings change (SetStatusLines).

// hintOption is the session option holding what a run's status line says
// about other agents that need you, and unknownOption the one holding how many
// attn can't tell of, after the gap that parts the two.
const (
	hintOption    = "@attn_hint"
	unknownOption = "@attn_unknown"
)

const (
	backToBoard = DetachKey + " back to the board"
	// closeSplit is the way out of the board's split, which closes when its
	// attn attach exits. Other terminals say detach: a tab the board opened
	// closes too, but one where you ran attn attach goes back to its shell,
	// and attn can't tell them apart.
	closeSplit = DetachKey + " closes the split"
	detach     = DetachKey + " detach"
	attnsTmux  = "attn's tmux"
	hintGap    = model.HintGap
	// NeedsDark and NeedsLight are the board's needs-you colors for dark
	// and light palettes (see docs/ui.md); the board's tests keep them in
	// step. tmux 3.8 picks one for themeyellow by the terminal's reported
	// background, dark when it reports none.
	NeedsDark, NeedsLight = "#ffd75f", "#7b5f06"
)

// boardStatus is the right-aligned status line in a board's own tab: the
// hint (or the run's note) in the needs-you color, how many agents attn can't
// tell of, faint, then the way back, faint. The hint shows whole or not at all,
// only when it fits beside the way back, and what attn can't tell of only when
// it fits beside both, so neither gets cut. status-right-length doesn't apply, since
// the line uses status-format. tmux before 3.8 skips the unknown
// themeyellow style and draws the hint in the terminal's own color.
var boardStatus = "#[align=right]#{?#{" + noteOption + "}," + says(noteOption, backToBoard) + "," + saysBoth(backToBoard) + "}" +
	backToBoard + " #[default]"

// says formats option's value in the needs-you color, followed by the gap
// before out, only when both fit the client's width; else nothing. Either
// way out is then drawn faint.
func says(option, out string) string {
	return fmt.Sprintf("#{?#{&&:#{%[1]s},#{e|<=:#{e|+:#{w:%[1]s},%[2]d},#{client_width}}},#[fg=themeyellow]#{%[1]s}#[default]#[dim]%[3]s,#[dim]}",
		option, ansi.StringWidth(hintGap+out+" "), hintGap)
}

// saysBoth formats the hint and what attn can't tell of, before out, where both
// fit the client's width; else the hint as says does.
func saysBoth(out string) string {
	return fmt.Sprintf("#{?#{&&:#{%[2]s},#{e|<=:#{e|+:#{e|+:#{w:%[1]s},#{w:%[2]s}},%[3]d},#{client_width}}},#[fg=themeyellow]#{%[1]s}#[default]#[dim]#{%[2]s}%[4]s,%[5]s}",
		hintOption, unknownOption, ansi.StringWidth(hintGap+out+" "), hintGap, says(hintOption, out))
}

var (
	splitStatus = placeStatus(closeSplit)
	tabStatus   = placeStatus(detach)
)

// placeStatus is the faint, right-aligned status line outside a board's own
// tab: attnsTmux (or the run's note), then out. attnsTmux shows only when
// it fits beside out.
func placeStatus(out string) string {
	return fmt.Sprintf("#[align=right]#{?#{%[4]s},%[5]s,#[dim]#{?#{e|<=:%[1]d,#{client_width}},%[2]s,}}#[dim]%[3]s #[default]",
		ansi.StringWidth(attnsTmux+hintGap+out+" "), attnsTmux+hintGap, out, noteOption, says(noteOption, out))
}

// quietStatus is the zen view's status line everywhere: the detach key
// alone, faint, after the run's note if it has one.
var quietStatus = "#[align=right]" + says(noteOption, DetachKey) + DetachKey + " #[default]"

// statusLine returns the commands that set run id's status line for the
// terminal about to show it in place. Any view but full (including ones
// from a newer attn) gets quietStatus. The theme colors are server-wide
// (nothing else attn's tmux shows uses themeyellow) and set with -q, since
// tmux before 3.8 doesn't know them and would otherwise abort the list.
func statusLine(id string, place model.Place, setting model.StatusLine, view model.View) []string {
	target := paneTarget(id)
	if !setting.Shows(place) {
		return []string{"set-option", "-u", "-t", target, "status"}
	}
	shows := func(format string) []string {
		return []string{
			"set-option", "-sq", "dark-theme-yellow", NeedsDark, ";",
			"set-option", "-sq", "light-theme-yellow", NeedsLight, ";",
			"set-option", "-t", target, "status", "on", ";",
			"set-option", "-t", target, "status-style", "default", ";",
			"set-option", "-t", target, "status-format[0]", format,
		}
	}
	switch {
	case view != model.ViewFull:
		return shows(quietStatus)
	case place == model.PlaceBoard:
		return shows(boardStatus)
	case place == model.PlaceSplit:
		return shows(splitStatus)
	}
	return shows(tabStatus)
}

// SetStatusLines resets the status line of every open terminal showing a
// run, after status_line or view changes. A run shown in two terminals
// (one attached outside attn) takes the noted, non-tab place. tmux stops a
// batch at its first failure, such as a run that just ended; the caller
// retries. It returns ErrNoServer when no server answers.
func (s *Server) SetStatusLines(ctx context.Context, setting model.StatusLine, view model.View) error {
	if !s.alive(ctx) {
		return noServer(ctx)
	}
	c, err := s.client(ctx)
	if err != nil {
		return err
	}
	viewers, err := s.clients(ctx, c.Path)
	if err != nil {
		return err
	}
	places := map[string]model.Place{}
	for _, v := range viewers {
		if p, ok := places[v.Run]; !ok || p == model.PlaceTab {
			places[v.Run] = v.Place()
		}
	}
	lists := make([][]string, 0, len(places))
	for _, id := range slices.Sorted(maps.Keys(places)) {
		lists = append(lists, statusLine(id, places[id], setting, view))
	}
	for _, args := range inBatches(lists) {
		if _, err := s.tmux(ctx, c.Path, args...); err != nil {
			if !s.alive(ctx) {
				return noServer(ctx)
			}
			return fmt.Errorf("set the status lines of the terminals showing attn's tmux: %w", err)
		}
	}
	return nil
}

// SetHints sets each run's hint, keyed by run id; only a board's own tab
// shows it (boardStatus). A hint of two parts (model.HintGap) is set as two
// options, for the second to go first where both don't fit. tmux stops a batch at
// its first failure, so after one SetHints retries with only the runs still
// hosted. "#" is escaped so it never reads as a style. It returns ErrNoServer
// when no server answers.
func (s *Server) SetHints(ctx context.Context, hints map[string]string) error {
	for id := range hints {
		if !runIDPattern.MatchString(id) {
			return fmt.Errorf("run id %q: letters, digits and dashes only", id)
		}
	}
	if len(hints) == 0 {
		return nil
	}
	if !s.alive(ctx) {
		return noServer(ctx)
	}
	c, err := s.client(ctx)
	if err != nil {
		return err
	}
	err = s.hint(ctx, c.Path, hints)
	if err == nil {
		return nil
	}
	if !s.alive(ctx) {
		return noServer(ctx)
	}
	hosted, lerr := s.sessions(ctx, c.Path)
	if lerr != nil {
		return errors.Join(err, lerr)
	}
	left := maps.Clone(hints)
	maps.DeleteFunc(left, func(id, _ string) bool { return !slices.Contains(hosted, id) })
	if len(left) == len(hints) {
		return err // every run is still hosted, so the failure is something else
	}
	return s.hint(ctx, c.Path, left)
}

func (s *Server) hint(ctx context.Context, bin string, hints map[string]string) error {
	lists := make([][]string, 0, len(hints))
	for _, id := range slices.Sorted(maps.Keys(hints)) {
		lists = append(lists, hintLine(id, hints[id]))
	}
	for _, args := range inBatches(lists) {
		if _, err := s.tmux(ctx, bin, args...); err != nil {
			return fmt.Errorf("say in attn's tmux what needs you: %w", err)
		}
	}
	return nil
}

// hintLine returns the commands that set run id's hint.
func hintLine(id, hint string) []string {
	target, quoted := paneTarget(id), strings.ReplaceAll(hint, "#", "##")
	needs, unknown, both := strings.Cut(quoted, model.HintGap)
	if both && needs != "" {
		unknown = model.HintGap + unknown
	}
	return []string{
		"set-option", "-t", target, hintOption, literal(needs), ";",
		"set-option", "-t", target, unknownOption, literal(unknown),
	}
}

// maxCommand bounds one command list's argument bytes (each with its NUL).
// tmux's client refuses lists over about 16 KiB ("command too long"), which
// a few dozen status lines or a couple of hundred hints would pass; half
// that leaves room.
const maxCommand = 8 << 10

// inBatches joins command lists with ";" into as few batches within
// maxCommand as it can, in order. A list longer than that is a batch of its
// own, for tmux to refuse.
func inBatches(lists [][]string) [][]string {
	var batches [][]string
	var batch []string
	sep, size := argBytes([]string{";"}), 0
	for _, list := range lists {
		n := argBytes(list)
		if len(batch) > 0 && size+sep+n > maxCommand {
			batches, batch, size = append(batches, batch), nil, 0
		}
		if len(batch) > 0 {
			batch, size = append(batch, ";"), size+sep
		}
		batch, size = append(batch, list...), size+n
	}
	if len(batch) > 0 {
		batches = append(batches, batch)
	}
	return batches
}

// argBytes is how many bytes tmux's client sends for args, a NUL after each.
func argBytes(args []string) int {
	n := 0
	for _, a := range args {
		n += len(a) + 1
	}
	return n
}

// sessions lists the server's session names; none once the last run ended.
func (s *Server) sessions(ctx context.Context, bin string) ([]string, error) {
	out, err := s.tmux(ctx, bin, "list-sessions", "-F", "#{session_name}")
	if err != nil {
		return nil, fmt.Errorf("list attn's tmux: %w", err)
	}
	return strings.Fields(string(out)), nil
}
