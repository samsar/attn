package antigravity

import (
	"log/slog"

	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/procutil"
)

// trouble logs what keeps failing: each cause once, and once that it works
// again. It is asked about at every look, every few seconds, and one that fails
// alone is nothing to tell of, unless atOnce says that the next is far off. Each
// belongs to what it is about.
type trouble struct {
	atOnce bool
	// failed and worked are how many looks in a row did, one of them zero.
	failed, worked int
	told           map[string]bool
}

// worksAgain is how many looks in a row work before a trouble counts as over.
// Where things are slow, looks fail and work by turns, which is one trouble.
const worksAgain = 100

// noAnswer is the cause of every look that brought no answer, one cause among
// them, since a call that hangs is slow first and stuck then.
const noAnswer = "it doesn't answer in time"

// note takes in that a look at what, named in args where that helps, failed
// with err, or with nil that it didn't.
func (t *trouble) note(log *slog.Logger, what string, err error, args ...any) {
	if err == nil {
		t.failed, t.worked = 0, t.worked+1
		if len(t.told) > 0 && (t.atOnce || t.worked >= worksAgain) {
			log.Info("attn can look at "+what+" again", args...)
			t.told = nil
		}
		return
	}
	why := procutil.ExitCause(cause(err))
	if looks.Unanswered(err) {
		why = noAnswer
	}
	t.failed, t.worked = t.failed+1, 0
	if t.failed < 2 && !t.atOnce || t.told[why] {
		return
	}
	if t.told == nil {
		t.told = map[string]bool{}
	}
	t.told[why] = true
	log.Warn("attn can't look at "+what, append([]any{"err", why}, args...)...)
}
