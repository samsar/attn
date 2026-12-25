package stats

import (
	"encoding/json"
	"maps"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// day0 is the first day the tests count, at its local midnight.
var day0 = time.Date(2026, 10, 5, 0, 0, 0, 0, time.Local)

// at is h hours and m minutes into the day d days after day0.
func at(d, h, m int) time.Time {
	return day0.AddDate(0, 0, d).Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute)
}

func ev(agent string, when time.Time, source store.Source, typ string, payload string) store.Event {
	if payload == "" {
		payload = "{}"
	}
	return store.Event{At: when, Source: source, Type: typ, AgentID: agent, Payload: json.RawMessage(payload)}
}

func activity(agent string, when time.Time, a model.Activity, why model.Because) store.Event {
	return ev(agent, when, store.SourceHook, store.EventActivity, `{"activity":"`+string(a)+`","because":"`+string(why)+`"}`)
}

func adopted(agent string, when time.Time, a model.Activity, why model.Because) store.Event {
	return ev(agent, when, store.SourcePoll, store.EventAdopted, `{"run":"pid:1:1","activity":"`+string(a)+`","because":"`+string(why)+`"}`)
}

func intent(agent string, when time.Time, source store.Source, from, to model.Intent) store.Event {
	return ev(agent, when, source, store.EventIntent, `{"from":{"intent":"`+string(from)+`"},"to":{"intent":"`+string(to)+`"}}`)
}

const (
	hour   = 3600
	minute = 60
)

// TestCount checks each agent's daily numbers, table by table: time per
// status, waits, agents begun and ended, and what you did.
func TestCount(t *testing.T) {
	tests := []struct {
		name    string
		events  []store.Event
		errands []model.Errand
		span    Span
		want    map[DayAgent]Numbers
	}{
		{
			name: "a day of a run: two turns, a wait you ended by looking, its process ended without you",
			events: []store.Event{
				adopted("a", at(0, 10, 0), model.ActivityRunning, ""),
				activity("a", at(0, 11, 0), model.ActivityNeedsYou, model.BecauseTurnDone),
				ev("a", at(0, 11, 30), store.SourceYou, store.EventSeen, ""),
				activity("a", at(0, 12, 0), model.ActivityRunning, ""),
				ev("a", at(0, 13, 0), store.SourcePoll, store.EventRunEnded, `{"run":"pid:1:1"}`),
			},
			want: map[DayAgent]Numbers{{Day: "2026-10-05", Agent: "a"}: {
				MetricRunningS: 2 * hour, MetricNeedsYouS: hour, "needs_turn_done_s": hour, MetricTurns: 2, "needs_turn_done": 1,
				MetricWaits: 1, MetricWaitS: 30 * minute, MetricWaitLongestS: 30 * minute, MetricWaitLongestAt: at(0, 11, 30).UnixMilli(),
				MetricWaits15To60m: 1, MetricBegun: 1, MetricSeen: 1, MetricLeftEnded: 1,
			}},
		},
		{
			name: "a stretch across midnight counts on each day, and a wait on the day it ended",
			events: []store.Event{
				adopted("a", at(0, 23, 0), model.ActivityNeedsYou, model.BecauseApproval),
				activity("a", at(1, 0, 30), model.ActivityRunning, ""),
			},
			span: Span{Until: at(1, 1, 0)},
			want: map[DayAgent]Numbers{
				{Day: "2026-10-05", Agent: "a"}: {MetricNeedsYouS: hour, "needs_approval_s": hour, "needs_approval": 1, MetricBegun: 1},
				{Day: "2026-10-06", Agent: "a"}: {
					MetricNeedsYouS: 30 * minute, "needs_approval_s": 30 * minute, MetricRunningS: 30 * minute, MetricTurns: 1,
					MetricWaits: 1, MetricWaitS: 90 * minute, MetricWaitLongestS: 90 * minute, MetricWaitLongestAt: at(1, 0, 30).UnixMilli(),
					MetricWaits1To4h: 1,
				},
			},
		},
		{
			name: "every why, then waiting and paused, which you set, ending the wait open",
			events: []store.Event{
				adopted("a", at(0, 1, 0), model.ActivityNeedsYou, model.BecauseQuestion),
				activity("a", at(0, 2, 0), model.ActivityNeedsYou, model.BecauseDialog),
				activity("a", at(0, 3, 0), model.ActivityNeedsYou, model.BecauseError),
				intent("a", at(0, 4, 0), store.SourceYou, model.IntentActive, model.IntentWaiting),
				intent("a", at(0, 5, 0), store.SourceYou, model.IntentWaiting, model.IntentPaused),
				activity("a", at(0, 5, 30), model.ActivityUnknown, ""),
				intent("a", at(0, 6, 0), store.SourceYou, model.IntentPaused, model.IntentActive),
			},
			span: Span{Until: at(0, 7, 0)},
			want: map[DayAgent]Numbers{{Day: "2026-10-05", Agent: "a"}: {
				MetricNeedsYouS: 3 * hour, "needs_question_s": hour, "needs_dialog_s": hour, "needs_error_s": hour,
				MetricWaitingS: hour, MetricPausedS: hour, MetricUnknownS: hour, "needs_question": 1,
				MetricWaits: 1, MetricWaitS: 3 * hour, MetricWaitLongestS: 3 * hour, MetricWaitLongestAt: at(0, 4, 0).UnixMilli(), MetricWaits1To4h: 1,
				MetricBegun: 1, MetricIntents: 3,
			}},
		},
		{
			name: "a process that ended without you needs you; your look ends the wait; done leaves the board",
			events: []store.Event{
				adopted("a", at(0, 9, 0), model.ActivityRunning, ""),
				ev("a", at(0, 10, 0), store.SourcePoll, store.EventRunEnded, `{"run":"pid:1:1","exit":"closed"}`),
				ev("a", at(0, 10, 0).Add(20*time.Second), store.SourceYou, store.EventSeen, ""),
				intent("a", at(0, 11, 0), store.SourceYou, model.IntentActive, model.IntentDone),
			},
			span: Span{Until: at(0, 12, 0)},
			want: map[DayAgent]Numbers{{Day: "2026-10-05", Agent: "a"}: {
				MetricRunningS: hour, MetricNeedsYouS: hour, "needs_exited_s": hour, MetricTurns: 1, "needs_exited": 1,
				MetricWaits: 1, MetricWaitS: 20, MetricWaitLongestS: 20, MetricWaitLongestAt: at(0, 10, 0).Add(20 * time.Second).UnixMilli(),
				MetricWaitsUnder1m: 1, MetricBegun: 1, MetricSeen: 1, MetricIntents: 1, MetricLeftDone: 1, MetricLeftEnded: 1,
			}},
		},
		{
			name: "an end you made (/exit) leaves done, not ended; a dropped agent and a failed resume count",
			events: []store.Event{
				adopted("a", at(0, 9, 0), model.ActivityNeedsYou, model.BecauseTurnDone),
				ev("a", at(0, 9, 10), store.SourcePoll, store.EventRunEnded, `{"run":"pid:1:1","exit":"on_purpose"}`),
				intent("a", at(0, 9, 10), store.SourceHook, model.IntentActive, model.IntentDone),
				adopted("b", at(0, 9, 0), model.ActivityRunning, ""),
				ev("b", at(0, 9, 30), store.SourcePoll, store.EventRunEnded, `{"run":"pid:2:2","exit":"vanished"}`),
				ev("b", at(0, 9, 40), store.SourcePoll, store.EventResumeFailed, `{"why":"its folder is gone"}`),
				intent("b", at(0, 10, 0), store.SourceYou, model.IntentActive, model.IntentDropped),
			},
			span: Span{Until: at(0, 11, 0)},
			want: map[DayAgent]Numbers{
				{Day: "2026-10-05", Agent: "a"}: {
					MetricNeedsYouS: 10 * minute, "needs_turn_done_s": 10 * minute, "needs_turn_done": 1, MetricWaits: 1,
					MetricWaitS: 10 * minute, MetricWaitLongestS: 10 * minute, MetricWaitLongestAt: at(0, 9, 10).UnixMilli(), MetricWaits5To15m: 1,
					MetricBegun: 1, MetricLeftDone: 1,
				},
				{Day: "2026-10-05", Agent: "b"}: {
					MetricRunningS: 30 * minute, MetricTurns: 1, MetricNeedsYouS: 30 * minute, "needs_exited_s": 30 * minute, "needs_exited": 1,
					MetricWaits: 1, MetricWaitS: 30 * minute, MetricWaitLongestS: 30 * minute, MetricWaitLongestAt: at(0, 10, 0).UnixMilli(),
					MetricWaits15To60m: 1, MetricBegun: 1, MetricLeftEnded: 1, MetricResumeFailed: 1, MetricIntents: 1, MetricLeftDropped: 1,
				},
			},
		},
		{
			name: "what you and the chief did, and what attn did for you",
			events: []store.Event{
				adopted("a", at(0, 9, 0), model.ActivityRunning, ""),
				ev("a", at(0, 9, 1), store.SourceYou, store.EventCard, `{"version":1,"fields":["goal"]}`),
				ev("a", at(0, 9, 2), store.SourceChief, store.EventCard, `{"version":2,"fields":["stands"]}`),
				ev("a", at(0, 9, 3), store.SourceYou, store.EventReplySent, `{"operation":"o-1"}`),
				ev("a", at(0, 9, 4), store.SourcePoll, store.EventResumed, `{"run":"r-1"}`),
				ev("a", at(0, 9, 5), store.SourcePoll, store.EventRestarted, `{"operation":"o-2"}`),
				ev("a", at(0, 9, 6), store.SourcePoll, store.EventMoved, `{"operation":"o-3"}`),
				ev("a", at(0, 9, 7), store.SourceYou, store.EventSeen, ""),
				intent("a", at(0, 9, 8), store.SourceTimer, model.IntentPaused, model.IntentActive),
			},
			span: Span{Until: at(0, 9, 10)},
			want: map[DayAgent]Numbers{{Day: "2026-10-05", Agent: "a"}: {
				MetricRunningS: 10 * minute, MetricTurns: 1, MetricBegun: 1, MetricCardWritesYou: 1, MetricCardWritesChief: 1,
				MetricReplies: 1, MetricResumes: 1, MetricRestarts: 1, MetricMoves: 1, MetricSeen: 1,
			}},
		},
		{
			name: "a restart's end leaves it unknown until its new run says what it does; a time come for an ended agent needs you",
			events: []store.Event{
				adopted("a", at(0, 9, 0), model.ActivityRunning, ""),
				ev("a", at(0, 10, 0), store.SourcePoll, store.EventRunEnded, `{"run":"pid:1:1","restart":true}`),
				ev("a", at(0, 10, 5), store.SourcePoll, store.EventRunStarted, `{"run":"pid:3:3","activity":"needs_you","because":"turn_done"}`),
				intent("a", at(0, 11, 0), store.SourceYou, model.IntentActive, model.IntentPaused),
				ev("a", at(0, 11, 30), store.SourcePoll, store.EventRunEnded, `{"run":"pid:3:3"}`),
				intent("a", at(0, 12, 0), store.SourceTimer, model.IntentPaused, model.IntentActive),
			},
			span: Span{Until: at(0, 13, 0)},
			want: map[DayAgent]Numbers{{Day: "2026-10-05", Agent: "a"}: {
				MetricRunningS: hour, MetricTurns: 1, MetricUnknownS: 5 * minute, MetricNeedsYouS: 55*minute + hour,
				"needs_turn_done_s": 55 * minute, "needs_exited_s": hour, "needs_turn_done": 1, "needs_exited": 1,
				MetricWaits: 1, MetricWaitS: 55 * minute, MetricWaitLongestS: 55 * minute, MetricWaitLongestAt: at(0, 11, 0).UnixMilli(),
				MetricWaits15To60m: 1, MetricPausedS: hour, MetricBegun: 1, MetricIntents: 1,
			}},
		},
		{
			name: "an agent whose earlier events are gone: its intent from its first intent event, else its row; its activity unknown until one says",
			events: []store.Event{
				activity("old", at(0, 8, 0), model.ActivityRunning, ""),
				intent("old", at(0, 9, 0), store.SourceYou, model.IntentPaused, model.IntentActive),
				ev("held", at(0, 8, 0), store.SourceYou, store.EventSeen, ""),
			},
			span: Span{Until: at(0, 10, 0), Intents: map[string]model.Intent{"held": model.IntentWaiting, "old": model.IntentDone}},
			want: map[DayAgent]Numbers{
				{Day: "2026-10-05", Agent: "old"}:  {MetricPausedS: hour, MetricRunningS: hour, MetricTurns: 1, MetricIntents: 1},
				{Day: "2026-10-05", Agent: "held"}: {MetricWaitingS: 2 * hour, MetricSeen: 1},
			},
		},
		{
			name: "only the span counts: nothing before From or from Until on, a wait ending after it uncounted",
			events: []store.Event{
				adopted("a", at(-1, 22, 0), model.ActivityRunning, ""),
				activity("a", at(0, 2, 0), model.ActivityNeedsYou, model.BecauseApproval),
				activity("a", at(0, 5, 0), model.ActivityRunning, ""),
			},
			span: Span{From: at(0, 1, 0), Until: at(0, 4, 0)},
			want: map[DayAgent]Numbers{{Day: "2026-10-05", Agent: "a"}: {
				MetricRunningS: hour, MetricNeedsYouS: 2 * hour, "needs_approval_s": 2 * hour, "needs_approval": 1,
			}},
		},
		{
			name:   "errands count on the day each began, by how it ended and why it ran",
			events: nil,
			errands: []model.Errand{
				{Agent: "a", Why: model.ErrandAfterTurn, State: model.ErrandDone, TokensIn: 100, TokensOut: 10, TokensCached: 50, CostUSD: 0.0125,
					Wrote: []string{model.FieldStands, model.FieldNextStep, model.FieldHealth}, Yours: []string{model.FieldGoal}, StartedAt: at(0, 9, 0)},
				{Agent: "a", Why: model.ErrandTripwire, State: model.ErrandFailed, StartedAt: at(0, 10, 0)},
				{Agent: "a", Why: model.ErrandOpened, State: model.ErrandStale, StartedAt: at(0, 11, 0)},
				{Agent: "a", Why: model.ErrandAfterTurn, State: model.ErrandRunning, StartedAt: at(0, 12, 0)},
				{Agent: "a", Why: model.ErrandAfterTurn, State: model.ErrandSkipped, StartedAt: at(0, 13, 0)},
				{Agent: "a", Why: model.ErrandAfterTurn, State: model.ErrandSkipped, StartedAt: at(1, 9, 0)},
			},
			span: Span{Until: at(1, 0, 0)},
			want: map[DayAgent]Numbers{{Day: "2026-10-05", Agent: "a"}: {
				MetricErrands: 4, MetricErrandsDone: 1, MetricErrandsFailed: 1, MetricErrandsStale: 1, MetricErrandsTurn: 2,
				MetricErrandsTripwire: 1, MetricErrandsOpened: 1, MetricErrandTokensIn: 100, MetricErrandTokensOut: 10,
				MetricErrandTokensCached: 50, MetricErrandCostMicroUSD: 12500, MetricErrandFieldsWritten: 3, MetricErrandFieldsYours: 1,
			}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			span := tt.span
			span.Loc = time.Local
			if span.From.IsZero() {
				span.From = day0
			}
			if span.Until.IsZero() {
				span.Until = day0.AddDate(0, 0, 1)
			}
			for i := range tt.events {
				tt.events[i].Seq = int64(i + 1)
			}
			got := Count(tt.events, tt.errands, span)
			if !maps.EqualFunc(got, tt.want, maps.Equal) {
				for k, n := range got {
					if !maps.Equal(n, tt.want[k]) {
						t.Errorf("%v: got %v\n want %v", k, n, tt.want[k])
					}
				}
				for k := range tt.want {
					if _, ok := got[k]; !ok {
						t.Errorf("%v: none, want %v", k, tt.want[k])
					}
				}
			}
		})
	}
}

// A daylight saving change's day is as long as it is: 23 or 25 hours.
func TestCountAcrossAClockChange(t *testing.T) {
	loc, err := time.LoadLocation("Europe/London")
	if err != nil {
		t.Skip("no zone information:", err)
	}
	start := time.Date(2026, 10, 24, 12, 0, 0, 0, loc)
	events := []store.Event{adopted("a", start, model.ActivityRunning, "")}
	got := Count(events, nil, Span{Loc: loc, From: start, Until: time.Date(2026, 10, 26, 12, 0, 0, 0, loc)})
	if n := got[DayAgent{Day: "2026-10-25", Agent: "a"}][MetricRunningS]; n != 25*hour {
		t.Errorf("the day the clocks go back: %ds running, want 25h", n)
	}
}

// Memory's errands are booked to the desk's agent, by kind, with their
// tokens and what they made; the chief's answer reads them by day.
func TestCountMemoryErrands(t *testing.T) {
	errands := []model.Errand{
		{Agent: "a-desk", Kind: model.ErrandCompact, Why: model.ErrandDue, State: model.ErrandDone, TokensIn: 5000, TokensOut: 2500, Made: 30, StartedAt: at(0, 9, 0)},
		{Agent: "a-desk", Kind: model.ErrandHandoff, Why: model.ErrandShift, State: model.ErrandDone, TokensIn: 12000, TokensOut: 800, Made: 4,
			CostUSD: 0.05, StartedAt: at(0, 10, 0)},
		{Agent: "a-1", Kind: model.ErrandCard, Why: model.ErrandAfterTurn, State: model.ErrandDone, TokensIn: 9000, StartedAt: at(0, 11, 0)},
	}
	got := Count(nil, errands, Span{Loc: time.Local, From: day0, Until: day0.AddDate(0, 0, 1)})
	days := memoryDays(counted{numbers: got}, map[string]bool{"a-desk": true})
	want := []model.MemoryDay{{Day: day0.Format(time.DateOnly), Compactions: 1, Handoffs: 1, CompactIn: 5000, CompactOut: 2500,
		HandoffIn: 12000, HandoffOut: 800, CostUSD: 0.05, Made: 34}}
	if len(days) != 1 || days[0] != want[0] {
		t.Errorf("memory's days %+v, want %+v", days, want)
	}
	if n := got[DayAgent{Day: day0.Format(time.DateOnly), Agent: "a-1"}]; n[MetricErrandsCompact] != 0 || n[MetricErrands] != 1 {
		t.Errorf("a card errand's numbers: %v", n)
	}
}
