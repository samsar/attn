package tui

import (
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/model"
)

// maxTextRunes caps a text param; the daemon keeps 200.
const maxTextRunes = 200

// form asks for an action's params one at a time as the registry describes
// them, then confirms the action if the registry says to. A choice needing
// another param asks for it next. Done and drop of an attn-hosted agent end
// its Claude: while it's working, the confirmation asks whether to end it
// or leave it running, whatever the registry says, with no default answer;
// while it waits at its prompt, any confirmation says its Claude ends.
type form struct {
	action model.Action
	agent  model.Agent
	req    model.ActionRequest
	queue  []model.Param // still to ask, after the current one

	// The step being asked: a param, or, with param nil, the confirmation.
	param   *model.Param
	options []option // a choice's, or the times offered for a time param
	cursor  int
	text    field // a text param's

	// busy is the agent's title and what its Claude is doing (“…” is working)
	// when the confirmation asks whether to end it; ends means the action ends
	// its Claude, which the confirmation says.
	busy string
	ends bool
	// proposal, when set, is the chief's proposal the action carries out: a
	// yes accepts it rather than taking the action.
	proposal *model.Proposal
}

// Keys for the end-or-leave confirmation: each answer has its own key and
// Enter picks neither, since neither is the safe default.
const (
	keyEndIt          = "e"
	keyLeaveRunning   = "l"
	endItLabel        = "end it"
	leaveRunningLabel = "leave it running"
)

// option is one line of a picker.
type option struct {
	label string
	value string
	until time.Time
	needs string
}

// newForm is the form for action on a, or nil when the action needs nothing
// asked or confirmed. The action must be usable.
func newForm(action model.Action, a model.Agent, now time.Time) *form {
	f := confirming(action, a)
	for _, p := range action.Params {
		if p.Required {
			f.queue = append(f.queue, p)
		}
	}
	if !f.advance(now) {
		return nil
	}
	return f
}

// confirming is the form for action on a with its params given: it asks
// only what the action's confirmation asks, ending a hosted agent's Claude
// among it.
func confirming(action model.Action, a model.Agent) *form {
	f := &form{action: action, agent: a}
	if archives(action.Name) && a.Hosted() {
		f.ends = a.Busy == ""
		if !f.ends {
			f.busy = "“" + a.Title + "” " + a.Busy
		}
	}
	return f
}

// usable reports whether this board can ask for every param the action may
// need: the required ones and those a choice asks for next. Another daemon
// version may need a param kind the board can't ask for, and sending the
// action without it would be refused, or worse, take a default.
func usable(action model.Action) bool {
	needed := map[string]bool{}
	for _, p := range action.Params {
		for _, c := range p.Choices {
			if c.Needs != "" {
				needed[c.Needs] = true
			}
		}
	}
	for _, p := range action.Params {
		if (p.Required || needed[p.Name]) && !askable(p) {
			return false
		}
	}
	return true
}

// askable reports whether this board can ask you for p.
func askable(p model.Param) bool {
	return p.Kind == model.ParamChoice || p.Kind == model.ParamTime || p.Kind == model.ParamText
}

// advance moves to the next step and reports whether there is one: the
// next param, or once all are given, the confirmation the action wants. A
// yes to that submits without returning here.
func (f *form) advance(now time.Time) bool {
	f.cursor, f.text, f.options = 0, field{}, nil
	if len(f.queue) == 0 {
		f.param = nil
		return f.action.Confirm || f.busy != ""
	}
	p := f.queue[0]
	f.queue, f.param = f.queue[1:], &p
	switch p.Kind {
	case model.ParamChoice:
		for _, c := range p.Choices {
			f.options = append(f.options, option{label: c.Label, value: c.Value, needs: c.Needs})
		}
	case model.ParamTime:
		f.options = timeOptions(now)
	case model.ParamText:
		f.text = newField("", maxTextRunes)
	}
	return true
}

// key handles a key press: done means the form closes, submit that the
// action goes ahead with f.req.
func (f *form) key(msg tea.KeyPressMsg, now time.Time) (done, submit bool) {
	k := msg.String()
	if k == "esc" {
		return true, false
	}
	switch {
	case f.param == nil && f.busy != "":
		return f.endOrLeave(k)
	case f.param == nil:
		switch k {
		case "y", "enter":
			return true, true
		case "n", "q":
			return true, false
		}
		return false, false
	}
	if f.param.Kind == model.ParamText {
		return f.typed(msg, now)
	}
	return f.picked(k, now)
}

// endOrLeave handles a key in the end-or-leave confirmation; the answer is
// sent with the action as its process param.
func (f *form) endOrLeave(k string) (done, submit bool) {
	switch k {
	case keyEndIt:
		f.req.Process = model.ProcessEnd
		return true, true
	case keyLeaveRunning:
		f.req.Process = model.ProcessKeep
		return true, true
	case "n", "q":
		return true, false
	}
	return false, false
}

// archives reports whether action archives an agent (done or drop).
func archives(action string) bool { return action == model.ActionDone || action == model.ActionDrop }

// picked handles a key in a picker.
func (f *form) picked(k string, now time.Time) (done, submit bool) {
	if len(f.options) == 0 {
		return false, false
	}
	switch k {
	case "j", "down":
		f.cursor = (f.cursor + 1) % len(f.options)
		return false, false
	case "k", "up":
		f.cursor = (f.cursor - 1 + len(f.options)) % len(f.options)
		return false, false
	case "enter":
	default:
		n, err := strconv.Atoi(k)
		if err != nil || n < 1 || n > len(f.options) {
			return false, false
		}
		f.cursor = n - 1
	}
	o := f.options[f.cursor]
	if f.param.Kind == model.ParamTime {
		f.set(f.param.Name, "", o.until)
	} else {
		f.set(f.param.Name, o.value, time.Time{})
	}
	if o.needs != "" {
		if i := slices.IndexFunc(f.action.Params, func(p model.Param) bool { return p.Name == o.needs }); i >= 0 {
			f.queue = append([]model.Param{f.action.Params[i]}, f.queue...)
		}
	}
	return f.finish(now)
}

// typed handles a key in a text input: Enter takes the text once non-empty;
// other keys edit it.
func (f *form) typed(msg tea.KeyPressMsg, now time.Time) (done, submit bool) {
	if msg.String() != "enter" {
		f.text.key(msg)
		return false, false
	}
	text := strings.TrimSpace(f.text.value())
	if text == "" {
		return false, false
	}
	f.set(f.param.Name, text, time.Time{})
	return f.finish(now)
}

// paste puts a paste into the text being asked for, if any.
func (f *form) paste(text string) {
	if f.param != nil && f.param.Kind == model.ParamText {
		f.text.paste(text)
	}
}

// finish moves on after a param is given: to the next step, or to submit.
func (f *form) finish(now time.Time) (done, submit bool) {
	if f.advance(now) {
		return false, false
	}
	return true, true
}

// set puts a param's value in the request under its API name.
func (f *form) set(name, value string, until time.Time) {
	switch name {
	case "until":
		f.req.Until = until
	case "on":
		f.req.On = model.WaitingOn(value)
	case "note":
		f.req.Note = value
	}
}

// timeOptions are the times a picker offers from now: soon, tonight,
// tomorrow morning, Monday morning.
func timeOptions(now time.Time) []option {
	at := func(day time.Time, hour int) time.Time {
		y, m, d := day.Date()
		return time.Date(y, m, d, hour, 0, 0, 0, now.Location())
	}
	opts := []option{
		{label: "in 1 hour", until: now.Add(time.Hour)},
		{label: "in 4 hours", until: now.Add(4 * time.Hour)},
	}
	if tonight := at(now, 20); now.Before(tonight.Add(-time.Hour)) {
		opts = append(opts, option{label: "tonight 20:00", until: tonight})
	}
	tomorrow := at(now.AddDate(0, 0, 1), 9)
	opts = append(opts, option{label: "tomorrow 09:00", until: tomorrow})
	days := (int(time.Monday) - int(now.Weekday()) + 7) % 7
	if days == 0 {
		days = 7
	}
	if monday := at(now.AddDate(0, 0, days), 9); !monday.Equal(tomorrow) {
		opts = append(opts, option{label: "Monday 09:00", until: monday})
	}
	return opts
}
