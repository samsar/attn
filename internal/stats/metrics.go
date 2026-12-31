package stats

import "github.com/samsar/attn/internal/model"

// An agent's numbers for a day, by name, as agent_days keeps them (a row
// per number) and sql's description lists them: seconds (_s), counts, and
// Unix milliseconds (_at). A new number needs a new name.
const (
	// Time in each status the board shows, in seconds.
	MetricRunningS  = "running_s"
	MetricNeedsYouS = "needs_you_s"
	MetricWaitingS  = "waiting_s"
	MetricPausedS   = "paused_s"
	MetricUnknownS  = "unknown_s"
	// MetricTurns is turns begun: times the agent started running.
	MetricTurns = "turns"

	// Waits on you, counted on the day each ended: how many, their total,
	// the longest and when it ended, and how many in each band.
	MetricWaits         = "waits"
	MetricWaitS         = "wait_s"
	MetricWaitLongestS  = "wait_longest_s"
	MetricWaitLongestAt = "wait_longest_at"
	MetricWaitsUnder1m  = "waits_under_1m"
	MetricWaits1To5m    = "waits_1_5m"
	MetricWaits5To15m   = "waits_5_15m"
	MetricWaits15To60m  = "waits_15_60m"
	MetricWaits1To4h    = "waits_1_4h"
	MetricWaitsOver4h   = "waits_over_4h"

	// Agents begun and how each left, and what you did.
	MetricBegun           = "begun"
	MetricLeftDone        = "left_done"
	MetricLeftDropped     = "left_dropped"
	MetricLeftEnded       = "left_ended"
	MetricResumeFailed    = "resume_failed"
	MetricSeen            = "seen"
	MetricIntents         = "intents"
	MetricCardWritesYou   = "card_writes_you"
	MetricCardWritesChief = "card_writes_chief"
	MetricReplies         = "replies"
	MetricResumes         = "resumes"
	MetricRestarts        = "restarts"
	MetricMoves           = "moves"
)

// whys are the reasons an agent needs you, each with its time and count
// metrics: needs_approval_s and needs_approval, and so on.
var whys = []model.Because{
	model.BecauseApproval, model.BecauseQuestion, model.BecauseDialog, model.BecauseTurnDone, model.BecauseError, model.BecauseExited,
}

// needsS is the metric of the seconds an agent needed you for why; needs is
// its count.
func needsS(why model.Because) string { return "needs_" + string(why) + "_s" }
func needs(why model.Because) string  { return "needs_" + string(why) }

// Metrics lists every metric name, in the order sql's description gives
// them.
func Metrics() []string {
	names := []string{MetricRunningS, MetricNeedsYouS}
	for _, w := range whys {
		names = append(names, needsS(w))
	}
	names = append(names, MetricWaitingS, MetricPausedS, MetricUnknownS, MetricTurns)
	for _, w := range whys {
		names = append(names, needs(w))
	}
	return append(names,
		MetricWaits, MetricWaitS, MetricWaitLongestS, MetricWaitLongestAt, MetricWaitsUnder1m, MetricWaits1To5m,
		MetricWaits5To15m, MetricWaits15To60m, MetricWaits1To4h, MetricWaitsOver4h,
		MetricBegun, MetricLeftDone, MetricLeftDropped, MetricLeftEnded, MetricResumeFailed, MetricSeen, MetricIntents,
		MetricCardWritesYou, MetricCardWritesChief, MetricReplies, MetricResumes, MetricRestarts, MetricMoves,
	)
}

type Numbers map[string]int64

// add adds o's numbers to n's. The longest wait is the longer of the two,
// not the sum, and keeps its end time.
func (n Numbers) add(o Numbers) {
	for k, v := range o {
		switch k {
		case MetricWaitLongestAt:
		case MetricWaitLongestS:
			if v > n[k] {
				n[k], n[MetricWaitLongestAt] = v, o[MetricWaitLongestAt]
			}
		default:
			n[k] += v
		}
	}
}
