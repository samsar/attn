package stats

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite"
)

func BenchmarkStats30DayDB(b *testing.B) {
	ctx := b.Context()
	base := time.Date(2026, 9, 10, 9, 0, 0, 0, time.UTC)
	curNow := base.AddDate(0, 0, 29).Add(6 * time.Hour)
	db, err := sqlite.Open(ctx, filepath.Join(b.TempDir(), "attn.db"), "", curNow)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { db.Close() })
	// Populate 29 closed days of archived agents (10 agents/day * 20 events/agent = 5,800 events)
	// plus 10 active agents on day 30 (today).
	svc := New(Options{Store: db, HomeDir: "/Users/test", Loc: time.UTC, Now: func() time.Time { return curNow }})

	err = db.Write(ctx, func(tx store.Tx) error {
		for day := range 29 {
			dayStart := base.AddDate(0, 0, day)
			for i := range 10 {
				id := fmt.Sprintf("a-old-%02d-%02d", day, i)
				a := agentRow(id, fmt.Sprintf("/Users/test/proj-%d", i%5), id)
				a.Intent = store.Intent{Kind: model.IntentDone, At: dayStart.Add(2 * time.Hour)}
				if err := tx.PutAgent(a); err != nil {
					return err
				}
				if err := tx.PutConversation(fmt.Sprintf("ses-%s", id), id, dayStart); err != nil {
					return err
				}
				if _, err := tx.Append(adopted(id, dayStart, model.ActivityRunning, "")); err != nil {
					return err
				}
				for step := 1; step <= 18; step++ {
					act := model.ActivityRunning
					why := model.Because("")
					if step%2 == 1 {
						act, why = model.ActivityNeedsYou, model.BecauseTurnDone
					}
					if _, err := tx.Append(activity(id, dayStart.Add(time.Duration(step)*5*time.Minute), act, why)); err != nil {
						return err
					}
				}
				if _, err := tx.Append(ev(id, dayStart.Add(2*time.Hour), store.SourceYou, store.EventIntent, `{"from":{"intent":"active"},"to":{"intent":"done"}}`)); err != nil {
					return err
				}
			}
		}
		todayStart := base.AddDate(0, 0, 29)
		for i := range 10 {
			id := fmt.Sprintf("a-live-%02d", i)
			if err := tx.PutAgent(agentRow(id, fmt.Sprintf("/Users/test/proj-%d", i%5), id)); err != nil {
				return err
			}
			if err := tx.PutConversation(fmt.Sprintf("ses-%s", id), id, todayStart); err != nil {
				return err
			}
			if err := tx.AddTokens(store.Tokens{SessionID: fmt.Sprintf("ses-%s", id), Day: todayStart.Format(time.DateOnly), Model: "claude-opus", Responses: 5, Input: 1000, Output: 200}); err != nil {
				return err
			}
			if _, err := tx.Append(adopted(id, todayStart, model.ActivityRunning, "")); err != nil {
				return err
			}
			if _, err := tx.Append(activity(id, todayStart.Add(time.Hour), model.ActivityNeedsYou, model.BecauseTurnDone)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		b.Fatal(err)
	}
	if _, err := svc.RollUp(ctx); err != nil {
		b.Fatal(err)
	}

	b.Run("Time7DaysEndingToday", func(b *testing.B) {
		for b.Loop() {
			got, err := svc.Time(ctx, model.StatsQuery{})
			if err != nil || len(got.Rows) == 0 {
				b.Fatalf("Time: %+v, %v", got, err)
			}
		}
	})

	b.Run("Tokens7DaysEndingToday", func(b *testing.B) {
		for b.Loop() {
			got, err := svc.Tokens(ctx, model.StatsQuery{})
			if err != nil || len(got.Rows) == 0 {
				b.Fatalf("Tokens: %+v, %v", got, err)
			}
		}
	})
}

func TestEventsForWindowMatchesFullReplay(t *testing.T) {
	f := newFixture(t, dayEvents()...)
	ctx := t.Context()
	// Also add a cleanly ended-on-purpose agent and a done agent before day 2.
	err := f.db.Write(ctx, func(tx store.Tx) error {
		ended := agentRow("a-ended", "/Users/test/p", "ended")
		if err := tx.PutAgent(ended); err != nil {
			return err
		}
		done := agentRow("a-done", "/Users/test/p", "done")
		done.Intent = store.Intent{Kind: model.IntentDone, At: at(0, 12, 0)}
		if err := tx.PutAgent(done); err != nil {
			return err
		}
		for _, e := range []store.Event{
			adopted("a-ended", at(0, 9, 0), model.ActivityRunning, ""),
			ev("a-ended", at(0, 10, 0), store.SourcePoll, store.EventRunEnded, `{"exit":"on_purpose"}`),
			adopted("a-done", at(0, 9, 0), model.ActivityRunning, ""),
			ev("a-done", at(0, 12, 0), store.SourceYou, store.EventIntent, `{"from":{"intent":"active"},"to":{"intent":"done"}}`),
		} {
			if _, err := tx.Append(e); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	agents, _, err := f.s.agents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	intents := intentsOf(agents)
	span := Span{Loc: time.UTC, From: day0.AddDate(0, 0, 2), Until: now, Intents: intents}

	fullEvents, err := f.db.EventsSince(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	winEvents, hasAny, err := f.db.EventsForWindow(ctx, span.From)
	if err != nil || !hasAny {
		t.Fatalf("EventsForWindow: hasAny=%v err=%v", hasAny, err)
	}
	if len(winEvents) >= len(fullEvents) {
		t.Errorf("expected EventsForWindow (%d) to load fewer events than full EventsSince (%d)", len(winEvents), len(fullEvents))
	}
	want := Count(fullEvents, nil, span)
	got := Count(winEvents, nil, span)
	if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Errorf("Count mismatch:\n got %+v\nwant %+v", got, want)
	}
}
