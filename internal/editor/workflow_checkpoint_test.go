//go:build !lite && !liteweb

package editor

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/config"
	"streambridge/internal/status"
)

func workflowRecoveryTrigger(t *testing.T, graph workflowGraphDefinition, now time.Time) *workflowTrigger {
	t.Helper()
	programs, err := compileEditorGraphs([]workflowGraphDefinition{graph})
	if err != nil {
		t.Fatal(err)
	}
	return newWorkflowTrigger(graph, programs[graph.ID], now)
}

func TestWorkflowScheduleRecoveryInterval(t *testing.T) {
	now := time.Date(2026, 11, 12, 14, 0, 31, 0, time.UTC)
	graph := workflowScheduleExample()
	graph.IntervalSeconds, graph.CatchUpSeconds = 30, 8
	cursor := workflowCheckpoint{Observed: now.Add(-157 * time.Second), Next: now.Add(-127 * time.Second)}
	trigger := workflowRecoveryTrigger(t, graph, now)
	trigger.restoreCursor(now, cursor)
	event, fired := trigger.poll(now, status.Snapshot{})
	var fields struct {
		At        int64 `json:"at"`
		Scheduled int64 `json:"scheduled_at"`
		CatchUp   bool  `json:"catch_up"`
	}
	if !fired || json.Unmarshal(event.Payload, &fields) != nil || !fields.CatchUp || fields.At != now.Unix() ||
		fields.Scheduled != now.Unix()-7 || trigger.Skipped != 4 || !trigger.Next.Equal(now.Add(23*time.Second)) {
		t.Fatalf("bad coalesced recovery: %s %+v", event.Payload, trigger)
	}
	if _, fired := trigger.poll(now, status.Snapshot{}); fired {
		t.Fatal("recovered the same slot twice")
	}
	graph.CatchUpSeconds = 6
	trigger = workflowRecoveryTrigger(t, graph, now)
	trigger.restoreCursor(now, cursor)
	if _, fired := trigger.poll(now, status.Snapshot{}); fired || trigger.Skipped != 5 || !trigger.recover.IsZero() {
		t.Fatalf("expired slot should drop: %+v", trigger)
	}
	for _, tc := range []struct {
		name   string
		cursor workflowCheckpoint
	}{
		{"future checkpoint", workflowCheckpoint{Observed: now.Add(time.Second), Next: now.Add(31 * time.Second)}},
		{"forged long interval", workflowCheckpoint{Observed: now.Add(-time.Second), Next: now.Add(time.Hour)}},
		{"old observation without a slot", workflowCheckpoint{Observed: now.Add(-time.Second)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trigger := workflowRecoveryTrigger(t, graph, now)
			trigger.restoreCursor(now, tc.cursor)
			if !trigger.Next.Equal(now.Add(30*time.Second)) || !trigger.recover.IsZero() {
				t.Fatal("invalid cursor affected scheduling")
			}
		})
	}
}

func TestWorkflowScheduleRecoveryCalendar(t *testing.T) {
	graph := workflowScheduleExample()
	graph.CatchUpSeconds = 86400
	graph.Schedule = &config.Schedule{TimeZone: "UTC", Start: "09:00", End: "09:05", Days: []string{"wed", "thu"}}
	now := time.Date(2026, 11, 12, 8, 59, 0, 0, time.UTC)
	cursor := workflowCheckpoint{Observed: now.Add(-24 * time.Hour)}
	trigger := workflowRecoveryTrigger(t, graph, now)
	trigger.restoreCursor(now, cursor)
	event, fired := trigger.poll(now, status.Snapshot{})
	if !fired || !strings.Contains(string(event.Payload), `"catch_up":true`) || !strings.Contains(string(event.Payload), `"date":"2026-11-11"`) ||
		!trigger.Next.Equal(now.Add(time.Minute)) {
		t.Fatalf("missing recovery before next window: %s %+v", event.Payload, trigger)
	}
	now = now.Add(2 * time.Minute)
	trigger = workflowRecoveryTrigger(t, graph, now)
	trigger.restoreCursor(now, cursor)
	event, fired = trigger.poll(now, status.Snapshot{})
	if !fired || !strings.Contains(string(event.Payload), `"catch_up":false`) || !strings.Contains(string(event.Payload), `"date":"2026-11-12"`) {
		t.Fatalf("current calendar window must win: %s", event.Payload)
	}
	cursor = workflowCheckpoint{Observed: now, Date: "2026-11-12"}
	trigger = workflowRecoveryTrigger(t, graph, now.Add(time.Minute))
	trigger.restoreCursor(now.Add(time.Minute), cursor)
	if _, fired := trigger.poll(now.Add(time.Minute), status.Snapshot{}); fired {
		t.Fatal("restarted the same calendar service date")
	}
	graph.Schedule = &config.Schedule{TimeZone: "America/New_York", Start: "01:30", End: "01:45", Days: []string{"sun"}}
	first := time.Date(2026, 11, 1, 5, 35, 0, 0, time.UTC)
	second := first.Add(time.Hour)
	trigger = workflowRecoveryTrigger(t, graph, second)
	trigger.restoreCursor(second, workflowCheckpoint{Observed: first, Date: "2026-11-01"})
	if _, fired := trigger.poll(second, status.Snapshot{}); fired {
		t.Fatal("restarted in second DST interval for the same service date")
	}
	graph.Schedule = &config.Schedule{TimeZone: "UTC", Start: "23:55", End: "00:05", Days: []string{"wed"}}
	now = time.Date(2026, 11, 12, 0, 10, 0, 0, time.UTC)
	cursor = workflowCheckpoint{Observed: now.Add(-10 * time.Minute)}
	trigger = workflowRecoveryTrigger(t, graph, now)
	trigger.restoreCursor(now, cursor)
	event, fired = trigger.poll(now, status.Snapshot{})
	if !fired || !strings.Contains(string(event.Payload), `"date":"2026-11-11"`) || !trigger.LastScheduled.Equal(now.Add(-15*time.Minute)) {
		t.Fatalf("cross-midnight recovery lost service date: %s", event.Payload)
	}
}

func TestWorkflowCalendarIntervalRecovery(t *testing.T) {
	graph := workflowScheduleExample()
	graph.IntervalSeconds, graph.CatchUpSeconds = 600, 3600
	graph.Schedule = &config.Schedule{TimeZone: "UTC", Start: "09:00", End: "10:00", Days: []string{"thu", "fri"}}
	opening := time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		observed  time.Time
		first     time.Time
		restart   time.Time
		wantSlot  time.Time
		wantNext  time.Time
		recovered bool
	}{
		{"current window wins", opening.Add(-time.Minute), opening, opening.Add(43 * time.Minute),
			opening.Add(40 * time.Minute), opening.Add(50 * time.Minute), true},
		{"opening at restart is normal", opening.Add(-time.Minute), opening, opening, opening, opening.Add(10 * time.Minute), false},
		{"closed window catches latest", opening.Add(-time.Minute), opening, opening.Add(65 * time.Minute),
			opening.Add(50 * time.Minute), opening.Add(24 * time.Hour), true},
		{"expired", opening.Add(-time.Minute), opening, opening.Add(111 * time.Minute),
			time.Time{}, opening.Add(24 * time.Hour), false},
		{"no duplicate after late dispatch", opening.Add(43 * time.Minute), opening.Add(50 * time.Minute), opening.Add(45 * time.Minute),
			time.Time{}, opening.Add(50 * time.Minute), false},
		{"invalid cursor starts fresh", opening.Add(-time.Minute), opening.Add(3 * time.Minute), opening.Add(43 * time.Minute),
			time.Time{}, opening.Add(50 * time.Minute), false},
		{"new opening wins over previous service date", opening.Add(-24*time.Hour - time.Minute), opening.Add(-24 * time.Hour), opening.Add(24 * time.Hour),
			opening.Add(24 * time.Hour), opening.Add(24*time.Hour + 10*time.Minute), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trigger := workflowRecoveryTrigger(t, graph, tc.restart)
			trigger.restoreCursor(tc.restart, workflowCheckpoint{Observed: tc.observed, Next: tc.first})
			event, fired := trigger.poll(tc.restart, status.Snapshot{})
			if fired == tc.wantSlot.IsZero() || !trigger.Next.Equal(tc.wantNext) {
				t.Fatalf("unexpected event due=%v payload=%s next=%v", fired, event.Payload, trigger.Next)
			}
			if fired {
				var sample calendarIntervalSample
				if json.Unmarshal(event.Payload, &sample) != nil || sample.Scheduled != tc.wantSlot.Unix() || sample.CatchUp == nil || *sample.CatchUp != tc.recovered {
					t.Fatalf("unexpected recovery sample %s", event.Payload)
				}
			}
			if _, fired := trigger.poll(tc.restart, status.Snapshot{}); fired {
				t.Fatal("recovered the same slot twice")
			}
		})
	}
}

func TestWorkflowCalendarIntervalRevision(t *testing.T) {
	graph := workflowScheduleExample()
	graph.IntervalSeconds, graph.CatchUpSeconds = 600, 3600
	graph.Schedule = &config.Schedule{TimeZone: "UTC", Start: "09:00", End: "10:00", Days: []string{"thu"}}
	now := time.Date(2026, 11, 12, 9, 23, 0, 0, time.UTC)
	trigger := workflowRecoveryTrigger(t, graph, now)
	for _, tc := range []struct {
		name   string
		change func(*workflowGraphDefinition)
		same   bool
	}{
		{"title", func(g *workflowGraphDefinition) { g.Name = "new name" }, true},
		{"period", func(g *workflowGraphDefinition) { g.IntervalSeconds = 900 }, false},
		{"window", func(g *workflowGraphDefinition) { g.Schedule.End = "11:00" }, false},
		{"recovery", func(g *workflowGraphDefinition) { g.CatchUpSeconds = 0 }, false},
		{"only interval", func(g *workflowGraphDefinition) { g.Schedule = nil }, false},
		{"only calendar", func(g *workflowGraphDefinition) { g.IntervalSeconds = 0 }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			updated, schedule := graph, *graph.Schedule
			updated.Schedule = &schedule
			tc.change(&updated)
			if trigger.sameTrigger(updated) != tc.same {
				t.Fatalf("unexpected cursor retention for %s", tc.name)
			}
		})
	}
	graph.Schedule = nil
	standalone := workflowRecoveryTrigger(t, graph, now)
	graph.Schedule = trigger.schedule
	if standalone.sameTrigger(graph) {
		t.Fatal("adding a calendar did not replace the standalone interval cursor")
	}
}

func TestWorkflowScheduleRecoveryRejectsInvalidCheckpoint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cursor.json")
	for _, data := range []string{"garbage", strings.Repeat(" ", workflowCheckpointLimit+1), `{"schema":2}`} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readWorkflowCheckpoints(path); !errors.Is(err, errWorkflowCheckpoint) {
			t.Fatalf("invalid checkpoint accepted: %v", err)
		}
	}
	other := filepath.Join(t.TempDir(), "link.json")
	if err := os.Symlink(path, other); err == nil {
		if _, err := readWorkflowCheckpoints(other); !errors.Is(err, errWorkflowCheckpoint) {
			t.Fatalf("checkpoint link accepted: %v", err)
		}
	}
}

func TestWorkflowScheduleRecoveryDoesNotReplacePublicCheckpoint(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows storage uses inherited directory ACLs")
	}
	s := testEditor(t)
	graph := workflowScheduleExample()
	graph.IntervalSeconds, graph.CatchUpSeconds = 30, 60
	var revision uint64
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
	path := workflowCheckpointPath(s.path)
	const original = "public file at the reserved path"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	s.gateway = &app.Gateway{}
	s.startWorkflowScheduler(t.Context())
	t.Cleanup(s.stopWorkflowScheduler)
	if data, err := os.ReadFile(path); err != nil || string(data) != original {
		t.Fatalf("startup replaced an unsafe checkpoint: %v", err)
	}
	if schedules := s.workflowScheduleStatus(); len(schedules) != 1 || schedules[0].Checkpoint != "unavailable" {
		t.Fatalf("unsafe checkpoint did not block durable scheduling: %+v", schedules)
	}
}

func TestWorkflowScheduleRecoveryValidatesYAML(t *testing.T) {
	const definition = "schema: streambridge-workflows/v1\ngraphs:\n  - id: sensor\n    paused: false\n    entry: write\n    %s\n    catch_up_seconds: %s\n    nodes:\n      - id: write\n        action: set_variable\n        payload: {key: input, type: bool, value: true, ttl_seconds: 60}\n"
	for _, tc := range []struct {
		trigger string
		window  string
		valid   bool
	}{
		{"interval_seconds: 30", "86400", true},
		{"schedule: {time_zone: UTC, start: '09:00', end: '10:00', days: [mon]}", "1", true},
		{"interval_seconds: 30\n    schedule: {time_zone: UTC, start: '09:00', end: '10:00', days: [mon]}", "3600", true},
		{"interval_seconds: 30", "86401", false},
		{"interval_seconds: 30", "-1", false},
		{"interval_seconds: 0", "60", false},
		{"alert: {source: camera, reason: input_retry, edge: raised}", "60", false},
	} {
		data := fmt.Appendf(nil, definition, tc.trigger, tc.window)
		collection, _, err := parseWorkflowSet(data, false)
		if (err == nil) != tc.valid {
			t.Fatalf("trigger %s with window %s: %v", tc.trigger, tc.window, err)
		}
		if tc.valid && (len(collection.Graphs) != 1 || collection.Graphs[0].CatchUpSeconds <= 0 || collection.Graphs[0].Paused) {
			t.Fatalf("YAML dropped the recovery option or explicit activation: %+v", collection)
		}
	}
}

func TestWorkflowScheduleRecoveryLiveEditorRestart(t *testing.T) {
	editor := testEditor(t)
	revision := uint64(0)
	graph := workflowScheduleExample()
	graph.IntervalSeconds, graph.CatchUpSeconds = 30, 86400
	graph.Nodes[0].ValuePath = "/catch_up"
	graph.Nodes[0].Payload = json.RawMessage(`{"key":"last_event","type":"bool","ttl_seconds":60}`)
	graphCommand(t, editor, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
	current := editor.workflowGraphs.Current
	seed := func(revision uint64) {
		t.Helper()
		now := time.Now()
		checkpoint := workflowCheckpoints{Schema: 1, Revision: revision, Saved: current.Saved,
			Graphs: map[string]workflowCheckpoint{graph.ID: {Observed: now.Add(-91 * time.Second), Next: now.Add(-61 * time.Second)}}}
		data, err := json.Marshal(checkpoint)
		if err != nil || atomicPrivateWrite(workflowCheckpointPath(editor.path), data) != nil {
			t.Fatal("cannot seed scheduled cursor")
		}
	}
	start := func() (*Server, func()) {
		t.Helper()
		s, err := Listen(editor.path, 0)
		if err != nil {
			t.Fatal(err)
		}
		s.gateway = &app.Gateway{}
		s.startWorkflowScheduler(t.Context())
		return s, func() { s.stopWorkflowScheduler(); s.Close() }
	}
	seed(current.Revision)
	first, stop := start()
	func() {
		defer stop()
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
			if st := first.workflowScheduleStatus()[0]; st.CatchUps == 1 && st.Result == "completed" {
				store, err := first.variableStoreForEditor()
				if err != nil {
					t.Fatal(err)
				}
				value, ok, err := store.Get(variablePrincipal, variableNamespace, "last_event")
				if err != nil || !ok || string(value.JSON) != "true" {
					t.Fatalf("scheduled action did not run: %v %v", ok, err)
				}
				reply := httptest.NewRecorder()
				first.ServeHTTP(reply, workflowRequest(first, http.MethodGet, ""))
				if reply.Code != 200 || !strings.Contains(reply.Body.String(), `"catch_ups":1`) {
					t.Fatalf("scheduled status unavailable in API: %d %s", reply.Code, reply.Body.String())
				}
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("compensation action failed: %+v", first.workflowScheduleStatus())
	}()
	unchanged, stop := start()
	if st := unchanged.workflowScheduleStatus()[0]; st.CatchUps != 0 || !st.Last.IsZero() || !st.Next.After(time.Now()) {
		stop()
		t.Fatalf("same slot remained due after restart: %+v", st)
	}
	stop()
	seed(current.Revision + 1)
	changed, stop := start()
	defer stop()
	if st := changed.workflowScheduleStatus()[0]; st.CatchUps != 0 || !st.Last.IsZero() || st.Next.Before(time.Now().Add(25*time.Second)) {
		t.Fatalf("recovered a slot owned by another revision: %+v", st)
	}
}

func TestWorkflowScheduleRecoveryWriteFailureSkipsAction(t *testing.T) {
	s := testEditor(t)
	graph := workflowScheduleExample()
	graph.IntervalSeconds, graph.CatchUpSeconds = 30, 60
	var revision uint64
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
	path := workflowCheckpointPath(s.path)
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	s.gateway = &app.Gateway{}
	s.startWorkflowScheduler(t.Context())
	t.Cleanup(s.stopWorkflowScheduler)
	forceDue := func() {
		s.workflowMu.Lock()
		defer s.workflowMu.Unlock()
		s.workflowSchedule.triggers[graph.ID].Next = time.Now()
		s.wakeWorkflowLocked()
	}
	waitFor := func(result string) workflowTriggerStatus {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
			if st := s.workflowScheduleStatus()[0]; st.Result == result {
				return st
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("result %s not reached: %+v", result, s.workflowScheduleStatus())
		return workflowTriggerStatus{}
	}
	forceDue()
	failed := waitFor("checkpoint_error")
	workflow, err := s.workflowForEditor()
	if err != nil || failed.Checkpoint != "unavailable" || failed.Skipped != 1 || len(workflow.History()) != 0 {
		t.Fatalf("checkpoint failure dispatched an action: %+v, %v", failed, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	forceDue()
	completed := waitFor("completed")
	if completed.Checkpoint != "ready" || completed.CatchUps != 0 || completed.Skipped != 1 || len(workflow.History()) != 1 {
		t.Fatalf("repair should allow the next slot without retrying the previous: %+v", completed)
	}
}
