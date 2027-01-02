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
	"testing/synctest"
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

func TestWorkflowCalendarRecoveryDuringRepeatedHour(t *testing.T) {
	graph := workflowScheduleExample()
	graph.CatchUpSeconds = 3600
	graph.Schedule = &config.Schedule{TimeZone: "America/New_York", Start: "01:30", End: "01:45",
		IncludeDates: []string{"2026-11-01", "2026-11-02"}}
	first := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)
	restart := first.Add(30 * time.Minute)
	nextDay := first.Add(25 * time.Hour)
	trigger := workflowRecoveryTrigger(t, graph, restart)
	trigger.restoreCursor(restart, workflowCheckpoint{Observed: first.Add(-time.Minute)})
	event, fired := trigger.poll(restart, status.Snapshot{})
	if !fired || !trigger.lastCatchUp || !trigger.LastScheduled.Equal(first) || !trigger.Next.Equal(nextDay) {
		t.Fatalf("expected recovery and a skip to the next service date: %s %+v", event.Payload, trigger)
	}
	// A second restart in the repeated 01:30 window must keep that skip.
	restart = first.Add(time.Hour)
	cursor := workflowCheckpoint{Observed: trigger.observed, Date: trigger.lastDate}
	trigger = workflowRecoveryTrigger(t, graph, restart)
	trigger.restoreCursor(restart, cursor)
	if _, fired := trigger.poll(restart, status.Snapshot{}); fired || !trigger.Next.Equal(nextDay) {
		t.Fatalf("repeated a recovered date after restart: %+v", trigger)
	}
	if _, fired := trigger.poll(nextDay, status.Snapshot{}); !fired || !trigger.Next.IsZero() || trigger.lastCatchUp {
		t.Fatalf("missing final scheduled event: %+v", trigger)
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
	graph.Schedule = &config.Schedule{TimeZone: "UTC", Start: "09:00", End: "10:00", Days: []string{"thu", "fri"},
		IncludeDates: []string{"2026-11-07", "2026-11-08"}, ExcludeDates: []string{"2026-11-19", "2026-11-20"}}
	now := time.Date(2026, 11, 12, 9, 23, 0, 0, time.UTC)
	trigger := workflowRecoveryTrigger(t, graph, now)
	for _, tc := range []struct {
		name   string
		change func(*workflowGraphDefinition)
		same   bool
	}{
		{"title", func(g *workflowGraphDefinition) { g.Name = "new name" }, true},
		{"reordered days", func(g *workflowGraphDefinition) { g.Schedule.Days = []string{"fri", "thu"} }, true},
		{"changed days", func(g *workflowGraphDefinition) { g.Schedule.Days = []string{"fri", "wed"} }, false},
		{"reordered inclusions", func(g *workflowGraphDefinition) { g.Schedule.IncludeDates = []string{"2026-11-08", "2026-11-07"} }, true},
		{"reordered exclusions", func(g *workflowGraphDefinition) { g.Schedule.ExcludeDates = []string{"2026-11-20", "2026-11-19"} }, true},
		{"changed exclusions", func(g *workflowGraphDefinition) { g.Schedule.ExcludeDates = []string{"2026-11-20"} }, false},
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

func TestWorkflowScheduleCheckpointRetirement(t *testing.T) {
	for _, mode := range []string{"pause", "delete", "disable", "replaced", "other revision", "link"} {
		t.Run(mode, func(t *testing.T) {
			s := testEditor(t)
			graph := workflowScheduleExample()
			graph.IntervalSeconds, graph.CatchUpSeconds = 86400, 60
			var revision uint64
			graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, http.StatusOK)
			s.gateway = &app.Gateway{}
			s.startWorkflowScheduler(t.Context())
			defer s.stopWorkflowScheduler()
			path := workflowCheckpointPath(s.path)
			state, err := readWorkflowCheckpoints(path)
			if err != nil || len(state.Graphs) != 1 {
				t.Fatal("missing active cursor", err)
			}
			revision++
			change := workflowGraphCommand{Operation: mode, ID: graph.ID, Revision: &revision}
			var keep []byte
			switch mode {
			case "replaced", "other revision":
				keep = []byte("replaced")
				if mode == "other revision" {
					state.Revision++
					keep, err = json.Marshal(state)
					if err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(path, keep, 0600); err != nil {
					t.Fatal(err)
				}
				change.Operation = "pause"
			case "link":
				keep, err = os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(path, path+".backup"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path+".backup", path); err != nil {
					t.Skip(err)
				}
				change.Operation = "pause"
			case "disable":
				graph.CatchUpSeconds = 0
				change = workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}
			}
			graphCommand(t, s, change, http.StatusOK)
			data, err := os.ReadFile(path)
			if keep != nil {
				if err != nil || string(data) != string(keep) {
					t.Fatal("removed an unrelated replacement")
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatal("retained a checkpoint after retiring its final schedule", err)
			}
		})
	}
}

func TestWorkflowCalendarHotPublishRetainsOneTimerAndCurrentCursors(t *testing.T) {
	s := testEditor(t)
	synctest.Test(t, func(t *testing.T) {
		s.gateway = &app.Gateway{}
		s.startWorkflowScheduler(t.Context())
		defer s.stopWorkflowScheduler()
		graph := workflowScheduleExample()
		graph.CatchUpSeconds = 3600
		today := time.Now().UTC()
		dates := []string{today.Add(-24 * time.Hour).Format(time.DateOnly), today.Format(time.DateOnly)}
		graph.Schedule = &config.Schedule{TimeZone: "UTC", Start: "00:01", End: "00:10",
			IncludeDates: dates}
		var revision uint64
		publish := func(command workflowGraphCommand) {
			t.Helper()
			command.Revision = &revision
			graphCommand(t, s, command, http.StatusOK)
			revision++
			synctest.Wait()
		}
		save := workflowGraphCommand{Operation: "save", Graph: &graph}
		worker := func() chan struct{} {
			s.workflowMu.Lock()
			defer s.workflowMu.Unlock()
			if (s.workflowSchedule.done == nil) != (s.workflowSchedule.wake == nil) {
				t.Fatal("inconsistent worker channels")
			}
			return s.workflowSchedule.done
		}
		publish(save)
		initial := worker()
		other := workflowScheduleExample()
		other.ID, other.IntervalSeconds, other.CatchUpSeconds = "other", 86400, 60
		publish(workflowGraphCommand{Operation: "save", Graph: &other})
		path := workflowCheckpointPath(s.path)
		if state, err := readWorkflowCheckpoints(path); err != nil || len(state.Graphs) != 2 {
			t.Fatal("expected both cursors in one checkpoint", err)
		}
		publish(workflowGraphCommand{Operation: "pause", ID: other.ID})
		state, err := readWorkflowCheckpoints(path)
		if err != nil || len(state.Graphs) != 1 || state.Graphs[graph.ID].Observed.IsZero() {
			t.Fatal("paused cursor was not pruned independently", err)
		}
		graph.Schedule.Start = "00:02"
		publish(save)
		time.Sleep(time.Minute)
		synctest.Wait()
		st := s.workflowScheduleStatus()[0]
		if initial == nil || worker() != initial || !st.Last.IsZero() || !st.Next.Equal(time.Now().Add(time.Minute)) {
			t.Fatalf("hot publication retained the old slot or replaced the worker: %+v", st)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		graph.Name = "renamed"
		publish(save)
		st = s.workflowScheduleStatus()[0]
		if st.Result != "completed" || !st.Next.IsZero() || worker() != nil || len(s.workflow.History()) != 1 {
			t.Fatalf("a metadata edit restarted an exhausted schedule: %+v", st)
		}
		time.Sleep(time.Second)
		graph.Schedule.IncludeDates = []string{dates[1], dates[0]}
		publish(save)
		if worker() != nil || len(s.workflow.History()) != 1 {
			t.Fatal("reordering dates restarted a dispatched service date")
		}
		publish(workflowGraphCommand{Operation: "resume", ID: other.ID})
		if worker() == nil {
			t.Fatal("new deadline failed to wake an idle scheduler")
		}
		publish(workflowGraphCommand{Operation: "pause", ID: other.ID})
		publish(workflowGraphCommand{Operation: "delete", ID: graph.ID})
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) || worker() != nil {
			t.Fatal("idle schedule retained a cursor or worker", err)
		}
	})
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
