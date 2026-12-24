//go:build !lite && !liteweb

package app

import (
	"testing"
	"time"

	"streambridge/internal/automation"
	"streambridge/internal/config"
)

func scheduledDirectorGateway(t *testing.T, cooldownMS int) (*Gateway, *input, time.Time, time.Time) {
	t.Helper()
	startDate := time.Now().UTC().AddDate(0, 1, 0)
	for startDate.Weekday() == time.Saturday || startDate.Weekday() == time.Sunday {
		startDate = startDate.AddDate(0, 0, 1)
	}
	start := time.Date(startDate.Year(), startDate.Month(), startDate.Day(), 12, 0, 0, 0, time.UTC)
	end := start.Add(2 * time.Hour)
	schedule := config.Schedule{TimeZone: "UTC", Start: "12:00", End: "14:00", Days: []string{scheduleWeekday(start.Weekday())}}
	spec := config.Filter{ID: "main", Layers: []config.FilterLayer{{Type: "mask", FullFrame: true}}, DirectorScenes: []config.DirectorScene{{
		ID: "scheduled", Audio: "mute", Priority: 80, CooldownMS: cooldownMS, TriggerSchedule: &schedule,
		Layers: []config.FilterLayer{{Type: "text", Text: "scheduled", X: 16, Y: 16}},
	}}}
	gateway, in := detectionGateway(t, spec)
	return gateway, in, start, end
}

func scheduleWeekday(day time.Weekday) string {
	return [...]string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}[day]
}

func syncSchedule(g *Gateway, at time.Time) {
	g.mu.Lock()
	g.syncScheduledScenes(at)
	g.mu.Unlock()
}

func TestScheduledDirectorSceneActivatesOnceCancelsAndRestores(t *testing.T) {
	gateway, in, start, end := scheduledDirectorGateway(t, 0)
	v := in.variants["main"]
	output := v.output
	syncSchedule(gateway, start.Add(-time.Second))
	if current := v.director.engine.Snapshot(start); current.Scene != nil {
		t.Fatalf("scheduled scene activated before its window: %+v", current)
	}

	syncSchedule(gateway, start)
	syncSchedule(gateway, start.Add(time.Minute))
	current := v.director.engine.Snapshot(start.Add(time.Minute))
	if current.Scene == nil || current.Scene.ID != "schedule-scheduled" || current.Scene.Mode != automation.DirectorFault {
		t.Fatalf("scene did not activate for its schedule: %+v", current)
	}
	if len(v.director.events) != 1 || v.director.events[0].Result != "applied" {
		t.Fatalf("the active occurrence was retriggered: %+v", v.director.events)
	}
	if v.output != output {
		t.Fatal("schedule activation replaced the rendition fanout")
	}

	if _, err := gateway.DirectScene(DirectorCommand{Source: "cam", Filter: "main", Action: "cancel", ID: "schedule-scheduled"}); err != nil {
		t.Fatal(err)
	}
	syncSchedule(gateway, start.Add(90*time.Minute))
	if current = v.director.engine.Snapshot(start.Add(90 * time.Minute)); current.Scene != nil {
		t.Fatalf("manual cancellation did not suppress this occurrence: %+v", current)
	}
	syncSchedule(gateway, end)
	syncSchedule(gateway, start.AddDate(0, 0, 7))
	if current = v.director.engine.Snapshot(start.AddDate(0, 0, 7)); current.Scene == nil {
		t.Fatal("a later scheduled occurrence did not activate")
	}
}

func TestDateOnlyDirectorScheduleUsesOneIncludedLocalDate(t *testing.T) {
	start := time.Date(2026, time.December, 22, 12, 0, 0, 0, time.UTC)
	schedule := config.Schedule{
		TimeZone: "UTC", Start: "12:00", End: "14:00", IncludeDates: []string{"2026-12-22"},
	}
	spec := config.Filter{ID: "main", Layers: []config.FilterLayer{{Type: "mask", FullFrame: true}}, DirectorScenes: []config.DirectorScene{{
		ID: "calendar", Audio: "mute", Priority: 80, TriggerSchedule: &schedule,
		Layers: []config.FilterLayer{{Type: "text", Text: "calendar", X: 16, Y: 16}},
	}}}
	gateway, in := detectionGateway(t, spec)
	syncSchedule(gateway, start.Add(-time.Second))
	if director := in.variants["main"].director; director != nil {
		if current := director.engine.Snapshot(start.Add(-time.Second)); current.Scene != nil {
			t.Fatal("date-only scene activated before its included local date")
		}
	}
	syncSchedule(gateway, start)
	if current := in.variants["main"].director.engine.Snapshot(start); current.Scene == nil || current.Scene.ID != "schedule-calendar" {
		t.Fatalf("date-only scene did not activate at its local start time: %+v", current)
	}
	syncSchedule(gateway, start.AddDate(0, 0, 1))
	if current := in.variants["main"].director.engine.Snapshot(start.AddDate(0, 0, 1)); current.Scene != nil {
		t.Fatalf("date-only scene continued on the following date: %+v", current)
	}
}

func TestScheduledDirectorWaitsForCooldownDeadlineWithoutEventFlood(t *testing.T) {
	gateway, in, start, _ := scheduledDirectorGateway(t, 30000)
	syncSchedule(gateway, start.Add(-time.Minute))
	director := in.variants["main"].director
	manual := automation.DirectorAction{ID: "manual", SceneID: "scheduled", Mode: automation.DirectorFault, Priority: 10, Cooldown: 30 * time.Second}
	if _, err := director.engine.Trigger(manual, start.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := director.engine.Cancel(manual.ID, start.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}

	syncSchedule(gateway, start)
	syncSchedule(gateway, start.Add(10*time.Second))
	state := director.schedules["scheduled"]
	if !state.retryAt.Equal(start.Add(29 * time.Second)) {
		t.Fatalf("cooldown retry did not use the arbiter deadline: %v", state.retryAt)
	}
	if len(director.events) != 1 || director.events[0].Result != "rejected" {
		t.Fatalf("cooldown rejection was repeated in event history: %+v", director.events)
	}
	syncSchedule(gateway, start.Add(28*time.Second))
	if len(director.events) != 1 {
		t.Fatal("schedule retried before cooldown elapsed")
	}
	syncSchedule(gateway, start.Add(29*time.Second))
	if current := director.engine.Snapshot(start.Add(29 * time.Second)); current.Scene == nil || current.Scene.ID != "schedule-scheduled" {
		t.Fatalf("schedule did not retry at the cooldown deadline: %+v", current)
	}
	if len(director.events) != 2 || director.events[1].Result != "applied" {
		t.Fatalf("activation after cooldown was not recorded exactly once: %+v", director.events)
	}
}

func TestScheduledDirectorConflictRetriesAreBoundedAndCancellationStopsRetry(t *testing.T) {
	gateway, in, start, _ := scheduledDirectorGateway(t, 0)
	syncSchedule(gateway, start.Add(-time.Minute))
	director := in.variants["main"].director
	manual := automation.DirectorAction{ID: "manual", SceneID: "scheduled", Mode: automation.DirectorFault}
	if _, err := director.engine.Trigger(manual, start.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	syncSchedule(gateway, start)
	syncSchedule(gateway, start.Add(time.Second))
	syncSchedule(gateway, start.Add(2*time.Second))
	if state := director.schedules["scheduled"]; state.retries != 3 {
		t.Fatalf("same-scene conflict was not retried a bounded number of times: %+v", state)
	}
	if len(director.events) != 1 {
		t.Fatalf("repeated conflict produced an event flood: %+v", director.events)
	}
	if _, err := gateway.DirectScene(DirectorCommand{Source: "cam", Filter: "main", Action: "cancel", ID: "schedule-scheduled"}); err != nil {
		t.Fatal(err)
	}
	if !director.schedules["scheduled"].suppressed {
		t.Fatal("cancel did not latch the scheduled occurrence")
	}
	if _, err := director.engine.Cancel(manual.ID, start.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	syncSchedule(gateway, start.Add(4*time.Second))
	if current := director.engine.Snapshot(start.Add(4 * time.Second)); current.Scene != nil {
		t.Fatalf("manual cancellation did not stop conflict retries: %+v", current)
	}
	scheduledEvents := 0
	for _, event := range director.events {
		if event.Action == "schedule_trigger" {
			scheduledEvents++
		}
	}
	if scheduledEvents != 1 {
		t.Fatalf("cancelled schedule produced another trigger event: %+v", director.events)
	}
}

func TestScheduledDirectorCrossMidnightOccurrenceUsesStartingWeekday(t *testing.T) {
	schedule := config.Schedule{TimeZone: "UTC", Start: "22:00", End: "02:00", Days: []string{"mon"}}
	matcher, err := config.CompileSchedule(schedule)
	if err != nil {
		t.Fatal(err)
	}
	state := &directorScheduleState{spec: schedule, matcher: matcher, location: time.UTC, endMinute: 120}
	start := time.Date(2026, time.December, 21, 22, 0, 0, 0, time.UTC)
	occurrence := state.activeOccurrence(start.Add(3 * time.Hour))
	if !occurrence.Equal(time.Date(2026, time.December, 21, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("after-midnight interval was assigned to the wrong weekday: %v", occurrence)
	}
	if !state.activeOccurrence(start).Equal(occurrence) || !state.activeOccurrence(start.Add(4*time.Hour)).IsZero() {
		t.Fatal("cross-midnight interval boundaries were not respected")
	}
}
