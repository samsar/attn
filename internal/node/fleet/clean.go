package fleet

import (
	"slices"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

// Bounds on a remote run's display text. The host is trusted, but a
// compromised or buggy one shouldn't put escapes or an unbounded title
// into the board or the CLI.
const (
	maxRemoteName   = 200
	maxRemoteCwd    = 4096
	maxRemoteDetail = 4000
	maxRemoteID     = 200
	maxRemoteModel  = 200
	maxRemoteVer    = 100
)

// cleanRun strips control and escape sequences from a remote run's text
// and bounds it. Arguments stay as they are: a resume carries them, and
// they never reach a display.
func cleanRun(r node.Run) node.Run {
	r.Harness = textutil.Clean(r.Harness, maxRemoteID)
	r.Kind = textutil.Clean(r.Kind, maxRemoteID)
	r.Name = textutil.Clean(r.Name, maxRemoteName)
	r.Cwd = textutil.Clean(r.Cwd, maxRemoteCwd)
	r.Detail = textutil.Clean(r.Detail, maxRemoteDetail)
	r.Version = textutil.Clean(r.Version, maxRemoteVer)
	r.Activity = model.Activity(textutil.Clean(string(r.Activity), maxRemoteID))
	r.Because = model.Because(textutil.Clean(string(r.Because), maxRemoteID))
	r.Conversation.SessionID = textutil.Clean(r.Conversation.SessionID, maxRemoteID)
	r.Conversation.Title = textutil.Clean(r.Conversation.Title, maxRemoteName)
	r.Conversation.Model = textutil.Clean(r.Conversation.Model, maxRemoteModel)
	r.Pending.Kind = model.PendingKind(textutil.Clean(string(r.Pending.Kind), maxRemoteID))
	r.Pending.Tool = textutil.Clean(r.Pending.Tool, maxRemoteName)
	r.Pending.Wants = textutil.Clean(r.Pending.Wants, maxRemoteDetail)
	r.Pane.SessionID = textutil.Clean(r.Pane.SessionID, maxRemoteID)
	return r
}

// unhooked is stand, how attn's hooks stand in a host's harnesses that don't run
// them, for those attn takes from it, in clean words.
func (f *Fleet) unhooked(stand map[string]model.Hooks) map[string]model.Hooks {
	out := map[string]model.Hooks{}
	for id, h := range stand {
		if slices.Contains(f.takes, id) {
			out[id] = model.Hooks{Waiting: textutil.Clean(h.Waiting, maxRemoteDetail), Unsure: textutil.Clean(h.Unsure, maxRemoteDetail)}
		}
	}
	return out
}
