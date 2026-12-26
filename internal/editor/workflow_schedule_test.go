package editor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/status"
)

func workflowScheduleExample() workflowGraphDefinition {
	return workflowGraphDefinition{ID: "sensor", Entry: "write", Nodes: []automation.GraphNode{
		{ID: "write", Action: "set_variable", Payload: json.RawMessage(`{"key":"last_event","type":"string","ttl_seconds":60}`), ValuePath: "/trigger"},
	}}
}

func TestWorkflowScheduleBoundariesAndAlertEdges(t *testing.T) {
	if app.Lite {
		t.Skip("Standard workflow")
	}
	start := time.Date(2026, 11, 1, 3, 0, 0, 0, time.UTC)
	graph := workflowScheduleExample()
	makeTrigger := func(g workflowGraphDefinition) *workflowTrigger {
		t.Helper()
		programs, err := compileEditorGraphs([]workflowGraphDefinition{g})
		if err != nil {
			t.Fatal(err)
		}
		return newWorkflowTrigger(g, programs[g.ID], start)
	}
	graph.IntervalSeconds = 5
	trigger := makeTrigger(graph)
	if _, ok := trigger.poll(start.Add(4*time.Second), status.Snapshot{}); ok {
		t.Fatal("premature tick")
	}
	if event, ok := trigger.poll(start.Add(23*time.Second), status.Snapshot{}); !ok || trigger.Skipped != 3 || trigger.Next != start.Add(25*time.Second) || event.Origin != "interval" {
		t.Fatalf("missed ticks must coalesce: %+v", trigger)
	}
	graph.IntervalSeconds = 0
	graph.Schedule = &config.Schedule{TimeZone: "America/New_York", Start: "23:00", End: "03:00", Days: []string{"sat"}, IncludeDates: []string{"2026-11-02"}, ExcludeDates: []string{"2026-11-07"}}
	trigger = makeTrigger(graph)
	for _, tc := range []struct {
		at   time.Time
		date string
	}{
		{start, "2026-10-31"}, {start.Add(2 * time.Hour), ""}, {start.Add(3 * time.Hour), ""},
		{time.Date(2026, 11, 3, 6, 0, 0, 0, time.UTC), "2026-11-02"}, {time.Date(2026, 11, 8, 6, 0, 0, 0, time.UTC), ""},
	} {
		event, fired := trigger.poll(tc.at, status.Snapshot{})
		if fired != (tc.date != "") || fired && !strings.Contains(string(event.Payload), tc.date) {
			t.Fatalf("calendar at %s: %v %s", tc.at, fired, event.Payload)
		}
	}
	graph.Schedule = nil
	graph.Alert = &workflowAlert{Source: "camera", Target: "registered", Reason: "registration_retry", Edge: "both"}
	trigger = makeTrigger(graph)
	alert := status.Alert{Source: "camera", Target: "registered", Reason: "registration_retry", Device: "not-a-workflow-field"}
	wrong := alert
	wrong.Target = "other"
	for i, tc := range []struct {
		running bool
		alerts  []status.Alert
		edge    string
	}{
		{true, []status.Alert{wrong}, ""}, {true, []status.Alert{alert}, "raised"}, {true, []status.Alert{alert}, ""},
		{false, nil, ""}, {true, nil, "cleared"}, {true, nil, ""},
	} {
		event, fired := trigger.poll(start.Add(time.Duration(i)*time.Second), status.Snapshot{Running: tc.running, Alerts: tc.alerts})
		if fired != (tc.edge != "") || fired && (!strings.Contains(string(event.Payload), tc.edge) || strings.Contains(string(event.Payload), alert.Device)) {
			t.Fatalf("unexpected edge %d, %s", i, event.Payload)
		}
	}
}

func TestWorkflowInvalidTriggersAndDirectorParameters(t *testing.T) {
	if app.Lite {
		t.Skip("Standard workflow")
	}
	for _, mutate := range []func(*workflowGraphDefinition){
		func(g *workflowGraphDefinition) {
			g.Alert = &workflowAlert{Source: "camera", Reason: "input_retry", Edge: "missing"}
		},
		func(g *workflowGraphDefinition) {
			g.Alert = &workflowAlert{Source: "camera", Reason: "registration_retry", Edge: "raised"}
		},
		func(g *workflowGraphDefinition) { g.Schedule = &config.Schedule{TimeZone: "Local"} },
		func(g *workflowGraphDefinition) { g.DebounceMS = 60001 },
		func(g *workflowGraphDefinition) { g.IntervalSeconds = 4 },
		func(g *workflowGraphDefinition) { g.IntervalSeconds = 86401 },
		func(g *workflowGraphDefinition) {
			g.IntervalSeconds = 5
			g.Alert = &workflowAlert{Source: "cam", Reason: "packet_loss", Edge: "raised"}
		},
		func(g *workflowGraphDefinition) {
			g.Nodes[0] = automation.GraphNode{ID: "write", Action: "director_scene", Payload: json.RawMessage(`{"source":"cam","filter":"f","action":"trigger","id":"test","scene":"fault","mode":"insert"}`)}
		},
	} {
		graph := workflowScheduleExample()
		mutate(&graph)
		if _, err := compileEditorGraphs([]workflowGraphDefinition{graph}); err == nil {
			t.Fatal("invalid graph accepted")
		}
	}
}

func TestWorkflowHTTPDebouncePauseRevisionAndShutdown(t *testing.T) {
	if app.Lite {
		t.Skip("Standard workflow")
	}
	s := testEditor(t)
	s.startWorkflowScheduler(t.Context())
	t.Cleanup(s.stopWorkflowScheduler)
	graph := workflowScheduleExample()
	graph.DebounceMS = 150
	graph.ReplayTTLSeconds = 10
	graph.IntervalSeconds = 5
	var rev uint64
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &rev}, 200)
	if len(s.workflowScheduleStatus()) != 0 {
		t.Fatal("automatic trigger running in standalone editor")
	}
	graphCommand(t, s, workflowGraphCommand{Operation: "trigger", ID: graph.ID, EventID: "obsolete", Revision: &rev}, 409)
	rev++
	post := func(event, data string, status int, reason string) {
		t.Helper()
		response := httptest.NewRecorder()
		request := workflowInputRequest(s, `{"node_id":"graph.sensor","event_id":"`+event+`","payload":{"trigger":"`+data+`"}}`)
		s.ServeHTTP(response, request)
		if response.Code != status || response.Header().Get("X-Workflow-Reason") != reason || strings.Contains(response.Body.String(), data) {
			t.Fatalf("bad HTTP reply %d %s", response.Code, response.Body.String())
		}
	}
	post("debounce-1", "sample-one", 202, "")
	post("debounce-2", "sample-two", 202, "")
	post("debounce-2", "sample-two", 409, "duplicate")
	store, err := s.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	checkIdle := func() {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
			s.workflowMu.Lock()
			idle := s.workflowSchedule.done == nil
			s.workflowMu.Unlock()
			if idle {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("scheduler did not release its worker")
	}
	checkIdle()
	v, ok, err := store.Get(variablePrincipal, variableNamespace, "last_event")
	if err != nil || !ok || string(v.JSON) != `"sample-two"` || len(s.workflow.History()) != 1 {
		t.Fatal("debounce didn't run only the final event")
	}
	history := s.workflow.History()[0]
	if history.Received.IsZero() || history.Started.Sub(history.Received) < 150*time.Millisecond || history.Origin != "http" {
		t.Fatalf("lost queue timing: %+v", history)
	}
	graphCommand(t, s, workflowGraphCommand{Operation: "replay", ID: graph.ID, EventID: "debounce-2", Revision: &rev}, 200)
	post("debounce-3", "sample-three", 202, "")
	graphCommand(t, s, workflowGraphCommand{Operation: "pause", ID: graph.ID, Revision: &rev}, 200)
	post("debounce-4", "sample-four", 409, "paused")
	checkIdle()
	if s.workflow.PendingCount() != 0 || len(s.workflow.History()) != 1 {
		t.Fatal("pause retained pending action")
	}
	request := workflowInputRequest(s, `{"event_id":99,"node_id":"graph.sensor"}`)
	request.Header.Set("X-Idempotency-Key", "fallback")
	response := httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatal("invalid event ID replaced by header")
	}
}

func TestWorkflowSchedulerReloadAlertAndCancel(t *testing.T) {
	if app.Lite {
		t.Skip("Standard workflow")
	}
	s := testEditor(t)
	var rev uint64
	graph := workflowScheduleExample()
	graph.Alert = &workflowAlert{Source: "camera", Reason: "input_retry", Edge: "raised"}
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &rev}, 200)
	rev++
	restarted, err := Listen(s.path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	restarted.gateway = &app.Gateway{}
	restarted.snapshot = func() status.Snapshot {
		return status.Snapshot{Running: true, Alerts: []status.Alert{{Source: "camera", Reason: "input_retry"}}}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	restarted.startWorkflowScheduler(ctx)
	defer restarted.stopWorkflowScheduler()
	workflow, err := restarted.workflowForEditor()
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(2 * time.Second); len(workflow.History()) == 0 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if len(workflow.History()) != 1 || workflow.History()[0].Origin != "alert" || !workflow.History()[0].Success {
		t.Fatalf("missing startup automation: %+v", workflow.History())
	}
	graph.Name = "changed"
	graphCommand(t, restarted, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &rev}, 200)
	schedules := restarted.workflowScheduleStatus()
	if len(schedules) != 1 || schedules[0].Result != "completed" {
		t.Fatal("metadata update discarded alert latch")
	}
	restarted.workflowMu.Lock()
	done := restarted.workflowSchedule.done
	restarted.workflowMu.Unlock()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("scheduler did not stop")
	}
}

func BenchmarkWorkflowIdleAlert(b *testing.B) {
	spec := &workflowAlert{Source: "camera", Reason: "input_retry", Edge: "both"}
	trigger := newWorkflowTrigger(workflowGraphDefinition{ID: "example", Alert: spec}, nil, time.Now())
	snapshot := status.Snapshot{Running: true}
	now := time.Now()
	b.ReportAllocs()
	for b.Loop() {
		now = now.Add(time.Second)
		trigger.poll(now, snapshot)
	}
}
