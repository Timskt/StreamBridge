//go:build !lite && !liteweb

package editor

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/status"
)

func readWorkflowHistory(t *testing.T, s *Server) (string, []workflowHistoryView) {
	t.Helper()
	response := httptest.NewRecorder()
	s.ServeHTTP(response, workflowRequest(s, http.MethodGet, ""))
	var view struct {
		State string                `json:"history_persistence"`
		Runs  []workflowHistoryView `json:"retained_history"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &view) != nil {
		t.Fatalf("invalid workflow status %d", response.Code)
	}
	return view.State, view.Runs
}

func openWorkflowHistoryGateway(t *testing.T, path string) *Server {
	t.Helper()
	s, err := Listen(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	s.gateway = &app.Gateway{}
	s.startWorkflowScheduler(t.Context())
	t.Cleanup(func() { s.stopWorkflowScheduler(); s.Close() })
	return s
}

func TestWorkflowHistoryPreservesSummaryAndIsolatedOriginalRevision(t *testing.T) {
	const privateValue = "synthetic-private-sample"
	const privateID = "synthetic-private-event-id"
	configured := testEditor(t)
	path := workflowHistoryPath(configured.path)
	if state, records := readWorkflowHistory(t, configured); state != "" || len(records) != 0 {
		t.Fatalf("standalone editor opened history: %s", state)
	}
	graph := workflowScheduleExample()
	graph.IntervalSeconds = 86400
	graph.HistoryTTLSeconds, graph.ReplayTTLSeconds, graph.PersistScheduleSamples = 120, 60, true
	graph.Entry = "derive"
	graph.Nodes[0].ValuePath = "/label"
	graph.Nodes = append([]automation.GraphNode{{ID: "derive", Next: "write", Script: `label = read("/trigger")`}}, graph.Nodes...)
	var revision uint64
	graphCommand(t, configured, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, http.StatusOK)
	first := openWorkflowHistoryGateway(t, configured.path)
	if state, records := readWorkflowHistory(t, first); state != "ready" || len(records) != 0 || first.workflowHistory.timer != nil {
		t.Fatalf("empty opted-in archive state %q with %d records", state, len(records))
	}
	event := automation.WorkflowEvent{ID: "auto.interval.sensor.synthetic", NodeID: "graph.sensor", Origin: "interval", Payload: []byte(`{"trigger":"interval","at":1}`)}
	if _, err := first.triggerWorkflowGraph(t.Context(), event, graph.ID, nil); err != nil {
		t.Fatal(err)
	}
	request := workflowInputRequest(first, `{"event_id":"`+privateID+`","node_id":"graph.sensor","payload":{"value":"`+privateValue+`"}}`)
	httpRun := httptest.NewRecorder()
	first.ServeHTTP(httpRun, request)
	state, records := readWorkflowHistory(t, first)
	if httpRun.Code != http.StatusUnprocessableEntity || state != "ready" || len(records) != 2 {
		t.Fatalf("HTTP %d, history %q with %d records", httpRun.Code, state, len(records))
	}
	if records[0].Origin != "http" || records[0].Success || records[0].Replay != nil || len(records[0].Trace) != 1 || records[0].Trace[0].Line != 1 {
		t.Fatal("failed HTTP workflow did not yield a summary without a replay sample")
	}
	if records[1].Origin != "interval" || !records[1].Success || records[1].Replay == nil || len(records[1].Trace) != 2 {
		t.Fatal("scheduled workflow did not retain an isolated sample and successful steps")
	}
	command := workflowGraphCommand{Operation: "replay", ID: graph.ID, Revision: &records[1].Revision, RecordID: records[1].ID}
	revision = 1
	graph.Paused = true
	graph.Nodes[0].Script = `label = read("/missing-from-original-event")`
	graphCommand(t, first, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, http.StatusOK)
	first.stopWorkflowScheduler()
	first.Close()
	persisted, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(persisted), privateValue) || strings.Contains(string(persisted), privateID) || strings.Contains(string(persisted), "issue") {
		t.Fatal("private archive unavailable or contained external event details")
	}
	second := openWorkflowHistoryGateway(t, configured.path)
	state, restored := readWorkflowHistory(t, second)
	if state != "ready" || len(restored) != 2 || restored[1].ID != records[1].ID || !restored[1].ExpiresAt.Equal(records[1].ExpiresAt) || restored[1].Replay == nil {
		t.Fatal("archive did not preserve identity, sample, and original expiry across restart")
	}
	body, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		auth, origin string
		status       int
	}{
		{"", second.Address(), http.StatusUnauthorized},
		{second.Code(), "https://foreign.invalid", http.StatusForbidden},
	} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			req := workflowRequest(second, method, string(body))
			if method == http.MethodPost {
				req.URL.Path = "/api/workflow/graphs"
			}
			req.Header.Set("Authorization", "Bearer "+tc.auth)
			req.Header.Set("Origin", tc.origin)
			response := httptest.NewRecorder()
			second.ServeHTTP(response, req)
			if response.Code != tc.status || strings.Contains(response.Body.String(), records[1].ID) {
				t.Fatalf("archive access %s received %d, want %d", method, response.Code, tc.status)
			}
		}
	}
	response := graphCommand(t, second, command, http.StatusOK)
	if !strings.Contains(response.Body.String(), `"valid":true`) || !strings.Contains(response.Body.String(), `"side_effects":false`) || strings.Contains(response.Body.String(), `"trigger"`) {
		t.Fatal("archived replay did not walk the original version in isolation")
	}
	vars, err := second.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	if _, found, _ := vars.Get(variablePrincipal, variableNamespace, "last_event"); found || len(second.workflow.History()) != 0 {
		t.Fatal("replay performed a live write or logged another execution")
	}
	command.EventID = "ambiguous"
	graphCommand(t, second, command, http.StatusBadRequest)
	command.EventID, command.RecordID = "", records[0].ID
	graphCommand(t, second, command, http.StatusNotFound)
	revision = 2
	graph.PersistScheduleSamples = false
	graphCommand(t, second, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, http.StatusOK)
	command.RecordID = records[1].ID
	graphCommand(t, second, command, http.StatusNotFound)
	if _, kept := readWorkflowHistory(t, second); len(kept) != 2 || kept[1].Replay != nil {
		t.Fatal("revoking schedule samples should remove replay while preserving summaries")
	}
	revision++
	graph.HistoryTTLSeconds = 0
	graphCommand(t, second, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, http.StatusOK)
	if state, kept := readWorkflowHistory(t, second); state != "disabled" || len(kept) != 0 {
		t.Fatalf("disabling did not release the archive: %q, %d records", state, len(kept))
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("disabled archive remains on disk")
	}
}

func TestWorkflowHistorySchedulerSampleSchema(t *testing.T) {
	now := time.Date(2026, 12, 24, 9, 30, 0, 0, time.UTC)
	calendar := &config.Schedule{TimeZone: "UTC", Start: "09:00", End: "10:00", Days: []string{"thu"}}
	for _, tc := range []struct {
		kind          string
		graph         workflowGraphDefinition
		wantScheduled bool
	}{
		{kind: "interval", graph: workflowGraphDefinition{IntervalSeconds: 60}},
		{kind: "interval", graph: workflowGraphDefinition{IntervalSeconds: 60, CatchUpSeconds: 60}, wantScheduled: true},
		{kind: "calendar", graph: workflowGraphDefinition{Schedule: calendar}},
		{kind: "calendar", graph: workflowGraphDefinition{Schedule: calendar, CatchUpSeconds: 60}, wantScheduled: true},
		{kind: "calendar_interval", graph: workflowGraphDefinition{IntervalSeconds: 60, Schedule: calendar}, wantScheduled: true},
	} {
		graph := tc.graph
		graph.ID = "sensor"
		program := &workflowGraphProgram{}
		if err := program.compileTrigger(graph); err != nil {
			t.Fatal(err)
		}
		trigger := newWorkflowTrigger(graph, program, now.Add(-time.Minute))
		event, due := trigger.poll(now, status.Snapshot{})
		if !due || event.Origin != tc.kind {
			t.Fatalf("%s did not schedule at %v", tc.kind, now)
		}
		replay := workflowReplaySample{workflowReplayRef: workflowReplayRef{At: now, ExpiresAt: now.Add(time.Minute)}, payload: event.Payload}
		sample := captureWorkflowScheduleSample(graph, event.Origin, replay, now.Add(time.Hour), now)
		if sample == nil || sample.At != now.Unix() || (sample.ScheduledAt != nil) != tc.wantScheduled || (sample.CatchUp != nil) != tc.wantScheduled || sample.CatchUp != nil && *sample.CatchUp {
			t.Fatalf("%s incorrect retained schedule sample", tc.kind)
		}
		if graph.Schedule != nil && sample.Date != now.Format(time.DateOnly) {
			t.Fatalf("%s lost service date", tc.kind)
		}
		for _, external := range []string{"manual", "http", "mqtt", "alert"} {
			if captureWorkflowScheduleSample(graph, external, replay, now.Add(time.Hour), now) != nil {
				t.Fatalf("%s persisted a replay sample", external)
			}
		}
	}
}

func TestWorkflowHistoryKeepsUnsafeFilesUntouched(t *testing.T) {
	for _, kind := range []string{"malformed", "public", "link", "contention"} {
		t.Run(kind, func(t *testing.T) {
			if kind == "public" && runtime.GOOS == "windows" {
				t.Skip("private ACL set by deployment")
			}
			first := testEditor(t)
			graph := workflowScheduleExample()
			graph.HistoryTTLSeconds, graph.Paused = 60, true
			var revision uint64
			graphCommand(t, first, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, http.StatusOK)
			path := workflowHistoryPath(first.path)
			casePath := path
			const original = "test-original-file"
			switch kind {
			case "malformed", "public":
				mode := os.FileMode(0600)
				if kind == "public" {
					mode = 0644
				}
				if err := os.WriteFile(path, []byte(original), mode); err != nil {
					t.Fatal(err)
				}
			case "link":
				casePath = path + ".separate"
				if err := os.WriteFile(casePath, []byte(original), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(casePath, path); err != nil {
					t.Skip(err)
				}
			case "contention":
				openWorkflowHistoryGateway(t, first.path)
			}
			live := openWorkflowHistoryGateway(t, first.path)
			if state, runs := readWorkflowHistory(t, live); state != "unavailable" || len(runs) != 0 {
				t.Fatalf("archive opened unsafe path, state %s", state)
			}
			if kind != "contention" {
				found, err := os.ReadFile(casePath)
				if err != nil || string(found) != original {
					t.Fatal("unavailable archive was changed")
				}
			}
		})
	}
}

func TestWorkflowHistoryOptOutCleansInterruptedFirstWrite(t *testing.T) {
	configured := testEditor(t)
	path := workflowHistoryPath(configured.path)
	if err := os.WriteFile(path+".pending", []byte("interrupted write"), 0600); err != nil {
		t.Fatal(err)
	}
	s := openWorkflowHistoryGateway(t, configured.path)
	if state, runs := readWorkflowHistory(t, s); state != "disabled" || len(runs) != 0 {
		t.Fatalf("unexpected archive state %q with %d runs", state, len(runs))
	}
	if _, err := os.Lstat(path + ".pending"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("first interrupted archive write left behind after opt-out: %v", err)
	}
	disk, err := openWorkflowDisk(path)
	if err != nil {
		t.Fatal("empty disabled archive held its instance lock")
	}
	disk.close()
}

func TestWorkflowHistoryLimitsEvictOldestAndLimitCannotExtend(t *testing.T) {
	configured := testEditor(t)
	graph := workflowScheduleExample()
	graph.IntervalSeconds, graph.HistoryTTLSeconds, graph.ReplayTTLSeconds, graph.PersistScheduleSamples = 60, 120, 90, true
	graph.Paused = true
	var revision uint64
	graphCommand(t, configured, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, http.StatusOK)
	live := openWorkflowHistoryGateway(t, configured.path)
	trace := make([]automation.WorkflowGraphTrace, automation.WorkflowGraphMaxNodes)
	for i := range trace {
		trace[i] = automation.WorkflowGraphTrace{ID: fmt.Sprintf("%s%02d", strings.Repeat("n", 46), i), Outcome: "completed", Line: 1000, Attempts: 3}
	}
	at := time.Now().Add(-time.Second).UTC()
	sample := workflowReplaySample{workflowReplayRef: workflowReplayRef{Revision: 1, At: at, ExpiresAt: at.Add(90 * time.Second)},
		payload: fmt.Appendf(nil, `{"trigger":"interval","at":%d}`, at.Unix())}
	live.workflowMu.Lock()
	live.retainWorkflowExecution(graph, graph, "interval", sample, trace, true)
	first := live.workflowHistory.records[0].ID
	for range workflowHistoryCount + 3 {
		live.retainWorkflowExecution(graph, graph, "interval", sample, trace, true)
	}
	records := live.workflowHistory.records
	if len(records) != workflowHistoryCount || records[0].ID == first {
		live.workflowMu.Unlock()
		t.Fatal("count limit did not evict the oldest execution")
	}
	newest := records[len(records)-1].ID
	live.commitWorkflowHistoryLocked()
	retained := len(live.workflowHistory.records)
	live.workflowMu.Unlock()
	data, err := os.ReadFile(workflowHistoryPath(configured.path))
	if err != nil || retained == 0 || retained >= workflowHistoryCount || len(data) > workflowHistoryLimit {
		t.Fatalf("byte limit retained %d records and %d bytes: %v", retained, len(data), err)
	}
	var disk workflowHistoryDiskState
	if json.Unmarshal(data, &disk) != nil || len(disk.Records) != retained || disk.Records[retained-1].ID != newest {
		t.Fatal("byte limit did not keep the newest execution or disk and in-memory counts diverged")
	}
	graph.HistoryTTLSeconds, graph.ReplayTTLSeconds = 40, 20
	revision = 1
	graphCommand(t, live, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, http.StatusOK)
	revision++
	graph.HistoryTTLSeconds, graph.ReplayTTLSeconds = 120, 90
	graphCommand(t, live, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, http.StatusOK)
	_, remaining := readWorkflowHistory(t, live)
	if len(remaining) != retained || remaining[0].Replay == nil || !remaining[0].ExpiresAt.Equal(at.Add(40*time.Second)) ||
		!remaining[0].Replay.ExpiresAt.Equal(at.Add(20*time.Second)) {
		t.Fatal("retention was extended after shortening the policy")
	}
	for i := range workflowGraphVersionLimit {
		revision++
		graph.Name = fmt.Sprintf("Version %d", i)
		graphCommand(t, live, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, http.StatusOK)
	}
	if _, remaining := readWorkflowHistory(t, live); len(remaining) != 0 {
		t.Fatal("old executions survived their graph revision")
	}
	if _, err := os.Stat(workflowHistoryPath(configured.path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("archive remained on disk after version eviction")
	}
}

func TestWorkflowHistoryRetriesCleanupAndClosesDisabledArchive(t *testing.T) {
	configured := testEditor(t)
	graph := workflowScheduleExample()
	graph.HistoryTTLSeconds = 120
	var revision uint64
	graphCommand(t, configured, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, http.StatusOK)
	live := openWorkflowHistoryGateway(t, configured.path)
	path := workflowHistoryPath(configured.path)
	event := automation.WorkflowEvent{ID: "synthetic", NodeID: "graph.sensor", Origin: "manual", Payload: []byte(`{"trigger":"manual"}`)}
	if _, err := live.triggerWorkflowGraph(t.Context(), event, graph.ID, nil); err != nil {
		t.Fatal(err)
	}
	live.workflowMu.Lock()
	live.commitWorkflowHistoryLocked()
	live.workflowMu.Unlock()
	if err := os.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	graph.HistoryTTLSeconds = 0
	revision++
	graphCommand(t, live, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, http.StatusOK)
	if state, records := readWorkflowHistory(t, live); state != "write_failed" || len(records) != 0 {
		t.Fatalf("expected a failed cleanup without published records, got %q and %d records", state, len(records))
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".saved", path); err != nil {
		t.Fatal(err)
	}
	live.workflowMu.Lock()
	history := &live.workflowHistory
	retryScheduled := history.timer != nil && !history.flushAt.IsZero()
	history.flushAt = time.Now()
	live.restrictWorkflowHistoryLocked(live.workflowGraphs)
	released := history.disk == nil && history.timer == nil
	live.workflowMu.Unlock()
	if state, _ := readWorkflowHistory(t, live); !retryScheduled || !released || state != "disabled" {
		t.Fatal("retry did not remove records and release disabled archive resources")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("disabled archive was not removed after a successful retry")
	}
}
