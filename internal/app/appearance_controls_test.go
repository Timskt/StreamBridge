//go:build !lite && !liteweb

package app

import (
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestAppearanceCancelPreservesFirstDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rule := &config.AppearanceRule{ID: "welcome", Mode: "live_start", DurationSeconds: 5}
		mask := config.FilterLayer{Type: "mask", FullFrame: true}
		spec := config.Filter{ID: "main", Layers: []config.FilterLayer{mask, {Type: "clock", Appearance: rule}}}
		g, in := detectionGateway(t, spec)
		v := in.variants[spec.ID]
		command := AppearanceCommand{Source: "cam", Filter: spec.ID, Rule: rule.ID}
		apply := func(action string) DirectorStatus {
			t.Helper()
			command.Action = action
			state, err := g.Appearance(command)
			if err != nil || len(state.Appearances) != 1 {
				t.Fatalf("%s: %+v, %v", action, state.Appearances, err)
			}
			return state
		}
		assertNoOp := func(before DirectorStatus) {
			t.Helper()
			after := apply("cancel")
			if !slices.Equal(before.Events, after.Events) || after.Appearances[0].State != before.Appearances[0].State ||
				after.Appearances[0].Reason != before.Appearances[0].Reason {
				t.Fatalf("idle cancel changed the rule: before=%+v after=%+v events=%+v", before.Appearances[0], after.Appearances[0], after.Events)
			}
		}
		assertNoOp(apply("pause"))
		assertNoOp(apply("resume"))
		assertNoOp(apply("resume"))
		sub := v.output.Subscribe(t.Context())
		defer sub.Stop()
		fixture := liveAppearanceFixture{t, g, in, v, spec}
		fixture.write(media.DeliveryTarget{Protocol: "rtsp", ID: "/live"}, sub)
		synctest.Wait()
		state, err := g.AppearanceStatus("cam", spec.ID)
		if err != nil || len(state.Appearances) != 1 || state.Appearances[0].State != "active" ||
			state.Appearances[0].TodayRuns != 1 || len(v.applied.Layers) != 2 {
			t.Fatalf("first delivery did not activate welcome: %+v, %v", state.Appearances, err)
		}
		cancelled := apply("cancel")
		if cancelled.Appearances[0].Reason != "cancelled" || !slices.Equal(v.applied.Layers, []config.FilterLayer{mask}) {
			t.Fatalf("active cancel did not restore the baseline mask: %+v", cancelled.Appearances[0])
		}
		cancels := 0
		for _, event := range cancelled.Events {
			if event.ID == rule.ID && event.Action == "appearance_cancel" {
				cancels++
			}
		}
		if cancels != 1 {
			t.Fatalf("want one effective cancellation, got %d", cancels)
		}
		assertNoOp(cancelled)
	})
}

func TestAppearanceCancelClearsPendingEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rule := &config.AppearanceRule{ID: "notice", Mode: "event", Event: "input", DebounceMS: 100, DurationSeconds: 1}
		spec := config.Filter{ID: "main", Layers: []config.FilterLayer{{Type: "clock", Appearance: rule}}}
		g, _ := detectionGateway(t, spec)
		command := AppearanceCommand{Source: "cam", Filter: spec.ID, Rule: rule.ID, Action: "trigger", Event: rule.Event}
		state, err := g.Appearance(command)
		if err != nil || len(state.Appearances) != 1 || state.Appearances[0].State != "pending" {
			t.Fatalf("trigger did not queue event: %+v, %v", state.Appearances, err)
		}
		command.Action, command.Event = "cancel", ""
		state, err = g.Appearance(command)
		if err != nil || len(state.Appearances) != 1 || state.Appearances[0].Reason != "cancelled" || len(state.Pending) != 0 {
			t.Fatalf("cancel did not clear pending event: %+v, %v", state.Appearances, err)
		}
		time.Sleep(200 * time.Millisecond)
		synctest.Wait()
		after, err := g.Appearance(command)
		if err != nil || len(after.Appearances) != 1 || after.Appearances[0].TodayRuns != 0 || !slices.Equal(state.Events, after.Events) {
			t.Fatalf("pending event fired after cancellation: %+v, %v", after.Appearances, err)
		}
	})
}

func TestAppearanceOperatorPausesAndSkipsWithoutCatchingUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		anchor := time.Now().Add(time.Second)
		mask := config.FilterLayer{Type: "mask", FullFrame: true}
		interval := &config.AppearanceRule{ID: "every", Mode: "interval", StartAt: anchor.Format(time.RFC3339),
			IntervalSeconds: 3, DurationSeconds: 2}
		once := &config.AppearanceRule{ID: "single", Mode: "once", StartAt: anchor.Add(time.Second).Format(time.RFC3339), DurationSeconds: 1}
		spec := config.Filter{ID: "main", Layers: []config.FilterLayer{mask,
			{Type: "text", Text: "interval", Appearance: interval}, {Type: "text", Text: "once", Appearance: once}}}
		g, input := detectionGateway(t, spec)
		v := input.variants[spec.ID]
		output := v.output
		apply := func(rule, action string) {
			t.Helper()
			if _, err := g.Appearance(AppearanceCommand{Source: "cam", Filter: spec.ID, Rule: rule, Action: action}); err != nil {
				t.Fatal(err)
			}
		}
		status := func(rule, state, reason string, runs uint32, armed bool) AppearanceStatus {
			t.Helper()
			synctest.Wait()
			g.mu.Lock()
			defer g.mu.Unlock()
			current := v.directorStatus(time.Now())
			index := slices.IndexFunc(current.Appearances, func(entry AppearanceStatus) bool { return entry.ID == rule })
			if index < 0 {
				t.Fatalf("missing rule %s", rule)
			}
			entry := current.Appearances[index]
			if entry.State != state || reason != "" && entry.Reason != reason || entry.TodayRuns != runs || entry.SkipNext != armed {
				t.Fatalf("want %s/%s %d starts armed=%v: %+v", state, reason, runs, armed, entry)
			}
			if v.output != output || len(v.applied.Layers) == 0 || v.applied.Layers[0] != mask {
				t.Fatal("operator command replaced output or removed mask")
			}
			return entry
		}
		apply(once.ID, "pause")
		time.Sleep(time.Second)
		status(interval.ID, "active", "interval", 1, false)
		apply(interval.ID, "skip_next")
		status(interval.ID, "active", "skip_armed", 1, true)
		apply(interval.ID, "pause")
		if got := status(interval.ID, "paused", "paused", 1, true); !got.NextAt.IsZero() || !got.ExpiresAt.IsZero() {
			t.Fatalf("paused rule kept a deadline: %+v", got)
		}
		if v.director.timer != nil || len(v.applied.Layers) != 1 {
			t.Fatal("pause retained a timer or an active layer")
		}
		time.Sleep(4 * time.Second) // Miss the once rule and the second fixed point.
		apply(once.ID, "resume")
		if got := status(once.ID, "finished", "resumed", 0, false); got.CanSkip {
			t.Fatal("expired once rule advertised a future slot")
		}
		apply(interval.ID, "resume")
		if got := status(interval.ID, "waiting", "resumed", 1, true); !got.NextAt.Equal(anchor.Add(6 * time.Second)) {
			t.Fatalf("resume queued a stale slot: %+v", got)
		}
		time.Sleep(2 * time.Second)
		status(interval.ID, "waiting", "skipped", 1, false)
		apply(interval.ID, "skip_next")
		apply(interval.ID, "undo_skip")
		time.Sleep(3 * time.Second)
		status(interval.ID, "active", "interval", 2, false)
	})
}

func TestAppearanceOperatorSkipHonorsDebounceAndCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rule := &config.AppearanceRule{ID: "event", Mode: "event", Event: "alarm", DebounceMS: 100,
			CooldownMS: 2000, DurationSeconds: 1}
		spec := config.Filter{ID: "main", Layers: []config.FilterLayer{{Type: "clock", Appearance: rule}}}
		g, _ := detectionGateway(t, spec)
		command := AppearanceCommand{Source: "cam", Filter: spec.ID, Rule: rule.ID}
		apply := func(action string, event string) (AppearanceStatus, error) {
			t.Helper()
			command.Action, command.Event = action, event
			status, err := g.Appearance(command)
			if len(status.Appearances) != 1 {
				t.Fatalf("missing appearance status after %s: %v", action, err)
			}
			return status.Appearances[0], err
		}
		if value, err := apply("trigger", rule.Event); err != nil || value.State != "pending" || value.TodayRuns != 0 {
			t.Fatalf("first event: %+v %v", value, err)
		}
		if value, err := apply("pause", ""); err != nil || value.State != "paused" {
			t.Fatalf("pause cancelled pending event: %+v %v", value, err)
		}
		if _, err := apply("trigger", rule.Event); !errors.Is(err, ErrAppearancePaused) {
			t.Fatalf("event accepted while paused: %v", err)
		}
		time.Sleep(time.Second)
		if value, err := apply("resume", ""); err != nil || value.State != "waiting" || value.TodayRuns != 0 {
			t.Fatalf("resume replayed the cancelled event: %+v %v", value, err)
		}
		apply("trigger", rule.Event)
		apply("skip_next", "")
		if value, err := apply("trigger", rule.Event); err != nil || value.State != "pending" || !value.SkipNext {
			t.Fatalf("duplicate consumed the future skip: %+v %v", value, err)
		}
		time.Sleep(1100 * time.Millisecond)
		if value, err := apply("trigger", rule.Event); err == nil || value.TodayRuns != 1 || !value.SkipNext {
			t.Fatalf("cooldown hit consumed the future skip: %+v %v", value, err)
		}
		time.Sleep(time.Second)
		if value, err := apply("trigger", rule.Event); err != nil || value.State != "pending" || !value.SkipNext {
			t.Fatalf("skip was consumed before qualification: %+v %v", value, err)
		}
		time.Sleep(100 * time.Millisecond)
		if value, err := apply("resume", ""); err != nil || value.Reason != "skipped" || value.TodayRuns != 1 || value.SkipNext {
			t.Fatalf("eligible event was not skipped after debounce: %+v %v", value, err)
		}
	})
}

func TestAppearanceOperatorSkipWaitsForStableVariable(t *testing.T) {
	plan, err := config.CompileAppearance(config.AppearanceRule{ID: "sensor", Mode: "variable", DebounceMS: 100,
		Variable: &config.AppearanceCondition{Key: "business:present", Operator: "eq", Value: "true"}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	value := map[string]AppearanceValue{"business:present": {JSON: []byte("true"), ExpiresAt: now.Add(time.Second)}}
	state := appearanceState{plan: plan, skipNext: true}
	nextEpoch := func() uint64 { return 1 }
	state.advance(now, value, nextEpoch)
	state.advance(now.Add(50*time.Millisecond), nil, nextEpoch)
	if !state.skipNext || !state.ready.IsZero() {
		t.Fatal("an unstable condition consumed a skip or retained a deadline")
	}
	state.advance(now.Add(150*time.Millisecond), value, nextEpoch)
	state.advance(now.Add(250*time.Millisecond), value, nextEpoch)
	if state.skipNext || state.active || state.reason != "skipped" || !state.ready.IsZero() {
		t.Fatal("a stable condition did not consume exactly one skip")
	}
}

func TestAppearanceOperatorLocalDayCounters(t *testing.T) {
	plan, err := config.CompileAppearance(config.AppearanceRule{ID: "daily", Mode: "calendar", Calendar: &config.Schedule{
		TimeZone: "Asia/Shanghai", Start: "09:00", End: "18:00", Days: []string{"mon"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	state := appearanceState{plan: plan}
	midnight := time.Date(2026, 12, 28, 16, 0, 0, 0, time.UTC)
	state.recordStart(midnight.Add(-time.Nanosecond))
	if day, count := state.runsToday(midnight); day != "2026-12-29" || count != 0 {
		t.Fatalf("calendar's local date did not roll over: %s %d", day, count)
	}
	state.recordStart(midnight)
	state.recordStart(midnight.Add(time.Second))
	if day, count := state.runsToday(midnight); day != "2026-12-29" || count != 2 {
		t.Fatalf("wrong current day: %s %d", day, count)
	}
	if day, count := state.runsToday(midnight.Add(-time.Second)); day != "2026-12-28" || count != 1 {
		t.Fatalf("short backwards wall-clock correction lost prior day: %s %d", day, count)
	}
	rolled := midnight.AddDate(0, 0, appearanceRecordedDays)
	state.recordStart(rolled)
	if _, count := state.runsToday(midnight); count != 0 {
		t.Fatalf("run count outlived the fixed-size daily buckets: %d", count)
	}
}

func TestAppearanceOperatorLivePauseReleasesClockAndSkipConsumesSlot(t *testing.T) {
	for _, continuity := range []string{"cumulative", "continuous"} {
		t.Run(continuity, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fixture := newLiveAppearance(t, config.AppearanceLiveDuration{AfterSeconds: 2, Repeat: "interval",
					IntervalSeconds: 2, MaxRuns: 2, Continuity: continuity}, 1)
				output := fixture.variant.output
				viewer := output.Subscribe(t.Context())
				defer viewer.Stop()
				target := media.DeliveryTarget{Protocol: "rtsp", ID: "/live"}
				send := func() { fixture.write(target, viewer) }
				tick := func() { time.Sleep(time.Second); send() }
				apply := func(action string) AppearanceStatus {
					t.Helper()
					status, err := fixture.app.Appearance(AppearanceCommand{Source: "cam", Filter: fixture.spec.ID, Rule: "notice", Action: action})
					if err != nil {
						t.Fatal(err)
					}
					return status.Appearances[0]
				}
				send()
				tick()
				fixture.status("waiting", 1, 0)
				apply("pause")
				frozen := 1
				if continuity == "continuous" {
					frozen = 0
				}
				clock := fixture.status("paused", frozen, 0)
				if clock.PauseReason != "rule_paused" || fixture.variant.director.liveClock != nil || fixture.variant.appearanceWatch != nil {
					t.Fatal("paused live rule retained delivery tracking or its watcher")
				}
				for range 5 {
					tick()
				}
				fixture.status("paused", frozen, 0)
				apply("resume")
				apply("skip_next")
				send()
				for range 2 - frozen {
					tick()
				}
				fixture.status("waiting", 0, 0)
				state := fixture.variant.appearances["notice"]
				if state.skipNext || state.live.skipped != 1 || state.reason != "skipped" {
					t.Fatal("first live slot did not consume the skip exactly once")
				}
				tick()
				tick()
				fixture.status("active", 0, 1)
				if entry := apply("resume"); entry.TodayRuns != 1 || entry.CanSkip {
					t.Fatalf("started plus skipped slot must exhaust limit: %+v", entry)
				}
				tick()
				fixture.status("finished", 0, 1)
				if fixture.variant.output != output || fixture.variant.director.liveClock != nil || fixture.variant.appearanceWatch != nil {
					t.Fatal("spent rule changed output or retained tracking resources")
				}
			})
		})
	}
}
