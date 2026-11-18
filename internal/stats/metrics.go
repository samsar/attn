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

	// The chief's card errands begun that day: how many, how each ended and why
	// it ran, their tokens, Claude's cost estimate in millionths of a dollar,
	// and the fields they wrote and left to you.
	MetricErrands             = "errands"
	MetricErrandsDone         = "errands_done"
	MetricErrandsFailed       = "errands_failed"
	MetricErrandsStale        = "errands_stale"
	MetricErrandsSkipped      = "errands_skipped"
	MetricErrandsTurn         = "errands_turn"
	MetricErrandsOpened       = "errands_opened"
	MetricErrandsTripwire     = "errands_tripwire"
	MetricErrandTokensIn      = "errand_tokens_in"
	MetricErrandTokensOut     = "errand_tokens_out" //nolint:gosec // G101: a metric's name, not a credential
	MetricErrandTokensCached  = "errand_tokens_cached"
	MetricErrandCostMicroUSD  = "errand_cost_micro_usd"
	MetricErrandFieldsWritten = "errand_fields_written"
	MetricErrandFieldsYours   = "errand_fields_yours"

	// Memory's errands begun that day, booked to the desk's agent: its
	// compactions and handoffs, with their tokens and what they made.
	MetricErrandsCompact   = "errands_compact"
	MetricErrandsHandoff   = "errands_handoff"
	MetricCompactTokensIn  = "compact_tokens_in"
	MetricCompactTokensOut = "compact_tokens_out"
	MetricHandoffTokensIn  = "handoff_tokens_in"
	MetricHandoffTokensOut = "handoff_tokens_out"
	MetricMemoryMade       = "memory_made"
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
		MetricErrands, MetricErrandsDone, MetricErrandsFailed, MetricErrandsStale, MetricErrandsSkipped, MetricErrandsTurn,
		MetricErrandsOpened, MetricErrandsTripwire, MetricErrandTokensIn, MetricErrandTokensOut, MetricErrandTokensCached,
		MetricErrandCostMicroUSD, MetricErrandFieldsWritten, MetricErrandFieldsYours,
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
