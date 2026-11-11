package state

import (
	"slices"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

var everyState = []model.State{
	model.StateNeedsYou, model.StateRunning, model.StateUnknown, model.StateWaiting,
	model.StatePaused, model.StateDone, model.StateDropped, model.StateEnded,
}

// registry lists every action in the order clients show them; clients draw
// keys, labels and forms from it. Which actions apply to an agent now is its
// view's Actions. No action pauses an agent until a time, but attn.db may
// still hold such a pause; it ends at its time as a wait does (Expire).
var registry = []model.Action{
	statusAction(model.ActionPark, "Park", "p", except(model.StatePaused)),
	statusAction(model.ActionWait, "Waiting on…", "w", everyState,
		model.Param{Name: "on", Kind: model.ParamChoice, Label: "waiting on", Required: true, Choices: []model.Choice{
			{Value: string(model.WaitingOnCI), Label: "CI"},
			{Value: string(model.WaitingOnReview), Label: "review"},
			{Value: string(model.WaitingOnAgent), Label: "another agent"},
			{Value: string(model.WaitingOnQuota), Label: "quota"},
			{Value: string(model.WaitingOnTime), Label: "a time…", Needs: "until"},
			{Value: string(model.WaitingOnOther), Label: "something else…", Needs: "note"},
		}},
		model.Param{Name: "until", Kind: model.ParamTime, Label: "waiting until"},
		model.Param{Name: "note", Kind: model.ParamText, Label: "waiting on what"},
	),
	statusAction(model.ActionResume, "Resume", "u", []model.State{
		model.StateNeedsYou, model.StateWaiting, model.StatePaused, model.StateDone, model.StateDropped, model.StateEnded,
	}),
	statusAction(model.ActionDone, "Done", "D", except(model.StateDone)),
	confirmed(statusAction(model.ActionDrop, "Drop", "X", except(model.StateDropped))),
	readAction(model.ActionSeen, "Mark read"),
	readAction(model.ActionUnread, "Mark unread"),
	{
		Name: model.ActionEdit, Label: "Edit card", Group: model.GroupCard, Key: "e", States: everyState,
		Nav: model.NavInPlace, Executes: "server", Params: []model.Param{
			{Name: "title", Kind: model.ParamText, Label: "title"},
			{Name: "goal", Kind: model.ParamText, Label: "goal"},
			{Name: "done_when", Kind: model.ParamText, Label: "done when"},
		},
	},
}

func statusAction(name, label, key string, states []model.State, params ...model.Param) model.Action {
	return model.Action{
		Name: name, Label: label, Group: model.GroupStatus, Key: key, States: states,
		Nav: model.NavInPlace, Executes: "server", Params: params,
	}
}

// readAction marks an agent read or unread. Neither has a key: going to an
// agent marks it read, so marking by hand isn't needed on the board.
func readAction(name, label string) model.Action {
	return model.Action{Name: name, Label: label, Group: model.GroupRead, States: everyState, Nav: model.NavInPlace, Executes: "server"}
}

func confirmed(a model.Action) model.Action {
	a.Confirm = true
	return a
}

func except(s model.State) []model.State {
	return slices.DeleteFunc(slices.Clone(everyState), func(t model.State) bool { return t == s })
}

func Actions() []model.Action {
	out := slices.Clone(registry)
	for i := range out {
		out[i].States = slices.Clone(out[i].States)
		out[i].Params = slices.Clone(out[i].Params)
	}
	return out
}

// actionsFor names the actions that apply to an agent in state st, given its
// read state, whether its process lives, and whether its conversation can be
// resumed in the node's runtime.
func actionsFor(st model.State, rec store.Agent, live, resumable bool) []string {
	unread := rec.AttentionSeq > rec.SeenThrough
	names := make([]string, 0, len(registry))
	for _, a := range registry {
		switch {
		case !slices.Contains(a.States, st):
			continue
		case a.Name == model.ActionSeen && !unread, a.Name == model.ActionUnread && unread:
			continue
		case a.Name == model.ActionResume && !resumes(st, live, resumable):
			continue
		}
		names = append(names, a.Name)
	}
	return names
}

// resumes reports whether resume applies in state st: a held or archived
// agent whose process lives goes back to active; one whose process has ended
// comes back only if attn can resume its conversation.
func resumes(st model.State, live, resumable bool) bool {
	if !live {
		return resumable
	}
	return st != model.StateNeedsYou && st != model.StateEnded
}

// NeedsProcess reports whether action needs the agent's process to live.
// Resume does: an agent whose process has ended can only come back by
// resuming its conversation (BeginResume). Setting it active instead would
// drop it off the board as ended, losing how it left or why you held it.
func NeedsProcess(action string) bool { return action == model.ActionResume }
