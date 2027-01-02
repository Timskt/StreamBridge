package editor

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/enhance"
	"streambridge/internal/status"
)

func workflowScheduleExample() workflowGraphDefinition {
	return workflowGraphDefinition{ID: "sensor", Entry: "write", Nodes: []automation.GraphNode{
		{ID: "write", Action: "set_variable", Payload: json.RawMessage(`{"key":"last_event","type":"string","ttl_seconds":60}`), ValuePath: "/trigger"},
	}}
}

func TestWorkflowSampleClockAndSchedulePreview(t *testing.T) {
	if app.Lite {
		t.Skip("Standard workflow")
	}
	s := testEditor(t)
	graph := workflowScheduleExample()
	graph.Nodes = append([]automation.GraphNode{{ID: "clock", Script: `trigger = choose(fresh("/at", 60), "live", "expired")`, Next: graph.Entry}}, graph.Nodes...)
	graph.Entry = "clock"
	at := time.Unix(1704067200, 0).UTC()
	for _, mode := range []string{"simulate", "debug"} {
		command := workflowGraphCommand{Operation: mode, Payload: json.RawMessage(`{"at":1704067200}`)}
		if mode == "simulate" {
			command.Graph, command.Inspect = &graph, true
		} else {
			command.Step = &graph.Nodes[0]
		}
		for _, tc := range []struct {
			offset int
			want   string
		}{{-1, "expired"}, {0, "live"}, {59, "live"}, {60, "expired"}} {
			now := at.Add(time.Duration(tc.offset) * time.Second)
			command.SampleAt = &now
			result := graphCommand(t, s, command, http.StatusOK).Body.String()
			if !strings.Contains(result, `"trigger":"`+tc.want+`"`) || !strings.Contains(result, `"side_effects":false`) ||
				!strings.Contains(result, now.Format(time.RFC3339)) {
				t.Fatalf("%s at offset %d: %s", mode, tc.offset, result)
			}
		}
	}
	for _, operation := range []string{"save", "trigger", "replay", "pause"} {
		graphCommand(t, s, workflowGraphCommand{Operation: operation, SampleAt: &at}, http.StatusBadRequest)
	}
	command := workflowGraphCommand{Operation: "schedule_preview", Graph: &graph, SampleAt: &at}
	graphCommand(t, s, command, http.StatusBadRequest)
	graph.IntervalSeconds = 1
	graphCommand(t, s, command, http.StatusUnprocessableEntity)
	graph.IntervalSeconds = 1800
	preview := func() []workflowScheduleSample {
		t.Helper()
		body := graphCommand(t, s, command, http.StatusOK).Body
		var reply struct {
			Samples []workflowScheduleSample `json:"samples"`
			At      time.Time                `json:"sample_at"`
		}
		if err := json.Unmarshal(body.Bytes(), &reply); err != nil || !reply.At.Equal(at) || !strings.Contains(body.String(), `"side_effects":false`) {
			t.Fatalf("schedule preview at %s: %s", at, body)
		}
		return reply.Samples
	}
	if slots := preview(); len(slots) != 5 || !slots[0].At.Equal(at.Add(30*time.Minute)) || !slots[4].At.Equal(at.Add(150*time.Minute)) {
		t.Fatalf("interval starts after one period: %v", slots)
	}
	graph.Schedule = &config.Schedule{TimeZone: "Asia/Shanghai", Start: "23:00", End: "01:00", IncludeDates: []string{"2024-01-01"}}
	at = time.Date(2024, 1, 1, 15, 35, 0, 0, time.UTC)
	slots := preview()
	if len(slots) != 2 || !slots[0].At.Equal(at.Add(25*time.Minute)) || !slots[1].At.Equal(at.Add(55*time.Minute)) ||
		!strings.Contains(string(slots[1].Payload), `"date":"2024-01-01"`) {
		t.Fatalf("overnight service date: %v", slots)
	}
	graph.IntervalSeconds = 0
	graph.CatchUpSeconds = 1800
	if slots = preview(); len(slots) != 1 || !slots[0].At.Equal(at) || !strings.Contains(string(slots[0].Payload), `"catch_up":false`) {
		t.Fatalf("calendar opened while active: %v", slots)
	}
	at = at.Add(2 * time.Hour)
	if slots = preview(); len(slots) != 0 {
		t.Fatalf("expired one-time date still offered: %v", slots)
	}
	at = time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC)
	graph.Schedule = &config.Schedule{TimeZone: "America/New_York", Start: "01:00", End: "01:30", IncludeDates: []string{"2026-11-01"}}
	if slots = preview(); len(slots) != 1 || !slots[0].At.Equal(at.Add(time.Hour)) {
		t.Fatalf("repeated hour duplicated the calendar event: %v", slots)
	}
	graph.IntervalSeconds = 1800
	if slots = preview(); len(slots) != 2 || !slots[1].At.Equal(at.Add(2*time.Hour)) {
		t.Fatalf("missing repeated-hour interval slots: %v", slots)
	}
	at = time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC)
	graphCommand(t, s, command, http.StatusBadRequest)
	vars, err := s.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	if _, exists, err := vars.Get(variablePrincipal, variableNamespace, "last_event"); err != nil || exists || s.workflow != nil || s.workflowSchedule.done != nil {
		t.Fatal("clock preview changed live state")
	}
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
		func(g *workflowGraphDefinition) {
			g.Alert = &workflowAlert{Source: "camera", Reason: "quality_low", Edge: "raised"}
		},
		func(g *workflowGraphDefinition) {
			g.Alert = &workflowAlert{Source: "camera", Filter: "enhanced", Target: "target", Reason: "quality_low", Edge: "raised"}
		},
		func(g *workflowGraphDefinition) {
			g.Alert = &workflowAlert{Source: "camera#detail", Filter: "enhanced", Reason: "quality_low", Edge: "raised"}
		},
		func(g *workflowGraphDefinition) {
			g.Alert = &workflowAlert{Source: "camera", Filter: "enhanced", Reason: "packet_loss", Edge: "raised"}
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
			g.Schedule = &config.Schedule{TimeZone: "UTC", Start: "09:00", End: "18:00", Days: []string{"mon"}}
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

func TestWorkflowQualityAlertEdgesAndYAML(t *testing.T) {
	if app.Lite {
		t.Skip("Standard workflow")
	}
	graph := workflowScheduleExample()
	graph.Alert = &workflowAlert{Source: "camera#detail", Filter: "virtual-camera-detail", Reason: "quality_low", Edge: "both"}
	data, err := marshalWorkflowYAML(graph)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := parseWorkflowYAML(data)
	if err != nil || parsed.Alert == nil || *parsed.Alert != *graph.Alert {
		t.Fatalf("YAML round trip: %v %+v", err, parsed.Alert)
	}
	programs, err := compileEditorGraphs([]workflowGraphDefinition{parsed})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	trigger := newWorkflowTrigger(parsed, programs[parsed.ID], start)
	raised := enhance.QualityAlert{Known: true, Raised: true, Score: 0, Threshold: 60, SampledAt: start}
	cleared := enhance.QualityAlert{Known: true, Score: 73, Threshold: 60, SampledAt: start}
	for i, tc := range []struct {
		quality     enhance.QualityAlert
		edge, state string
	}{
		{enhance.QualityAlert{}, "", "waiting"}, {cleared, "", "clear"}, {raised, "raised", "raised"}, {raised, "", "raised"},
		{enhance.QualityAlert{}, "", "held"}, {raised, "", "raised"}, {cleared, "cleared", "clear"}, {cleared, "", "clear"}, {raised, "raised", "raised"},
	} {
		trigger.quality = tc.quality
		event, fired := trigger.poll(start.Add(time.Duration(i)*time.Second), status.Snapshot{})
		if fired != (tc.edge != "") {
			t.Fatalf("unexpected edge %d, %s", i, event.Payload)
		}
		q := trigger.status().Quality
		if q == nil || q.State != tc.state || q.Source != graph.Alert.Source || q.Filter != graph.Alert.Filter ||
			(q.Score != nil) != tc.quality.Known || q.Score != nil && *q.Score != tc.quality.Score ||
			q.Threshold != tc.quality.Threshold || q.SampledAt != tc.quality.SampledAt {
			t.Fatalf("invalid alert observation %d: %+v", i, q)
		}
		if !fired {
			continue
		}
		var fields struct {
			workflowAlert
			Score, Threshold int
		}
		if err := json.Unmarshal(event.Payload, &fields); err != nil || event.Origin != "alert" ||
			fields.Filter != parsed.Alert.Filter || fields.Source != parsed.Alert.Source || fields.Target != "" || fields.Reason != "quality_low" ||
			fields.Edge != tc.edge || fields.Threshold != tc.quality.Threshold || fields.Score != tc.quality.Score {
			t.Fatalf("unexpected alert payload %d, %s", i, event.Payload)
		}
	}
}

func TestWorkflowQualityAlertObservationAccess(t *testing.T) {
	if app.Lite {
		t.Skip("Standard workflow")
	}
	s := testEditor(t)
	graph := workflowScheduleExample()
	graph.Alert = &workflowAlert{Source: "camera", Filter: "quality", Reason: "quality_low", Edge: "both"}
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: new(uint64)}, 200)
	now := time.Now()
	trigger := newWorkflowTrigger(graph, nil, now)
	trigger.quality = enhance.QualityAlert{Known: true, Raised: true, Score: 0, Threshold: 70, SampledAt: now}
	trigger.poll(now, status.Snapshot{})
	s.workflowSchedule.triggers = map[string]*workflowTrigger{graph.ID: trigger}
	s.readOnlyCode = rand.Text()
	viewer, sensor := rand.Text(), rand.Text()
	accounts, err := json.Marshal([]monitorAccount{
		{ID: "desk", Role: "viewer", Streams: []string{"camera/quality"}, Code: viewer},
		{ID: "sensor", Role: "integration", Workflows: []string{graph.ID}, Code: sensor},
	})
	if err != nil || s.ConfigureAccounts(string(accounts)) != nil {
		t.Fatal("account setup failed")
	}
	read := func(code, origin string, want int) string {
		t.Helper()
		r := workflowRequest(s, http.MethodGet, "")
		r.Header.Set("Authorization", "Bearer "+code)
		r.Header.Set("Origin", origin)
		response := httptest.NewRecorder()
		s.ServeHTTP(response, r)
		if response.Code != want || want != http.StatusOK && strings.Contains(response.Body.String(), "quality") {
			t.Fatalf("unexpected workflow monitor access: HTTP %d, want %d", response.Code, want)
		}
		return response.Body.String()
	}
	for _, code := range []string{s.readOnlyCode, viewer, sensor} {
		read(code, s.Address(), http.StatusForbidden)
	}
	read(s.Code(), "https://other.invalid", http.StatusForbidden)
	if body := read(s.Code(), s.Address(), http.StatusOK); !strings.Contains(body, `"score":0`) || !strings.Contains(body, `"state":"raised"`) {
		t.Fatal("missing zero-score alert")
	}
	trigger.quality = enhance.QualityAlert{}
	trigger.poll(now.Add(time.Second), status.Snapshot{})
	if body := read(s.Code(), s.Address(), http.StatusOK); !strings.Contains(body, `"state":"held"`) || strings.Contains(body, `"score":`) || strings.Contains(body, `"sampled_at":`) {
		t.Fatal("stale quality evidence retained after the meter stopped")
	}
}

type calendarIntervalSample struct {
	Trigger   string `json:"trigger"`
	Date      string `json:"date"`
	At        int64  `json:"at"`
	Scheduled int64  `json:"scheduled_at"`
	CatchUp   *bool  `json:"catch_up"`
}

func TestWorkflowCalendarIntervalBoundaries(t *testing.T) {
	if app.Lite {
		t.Skip("Standard workflow")
	}
	graph := workflowScheduleExample()
	graph.IntervalSeconds = 1800
	graph.Schedule = &config.Schedule{TimeZone: "UTC", Start: "09:00", End: "18:00",
		Days: []string{"mon", "tue", "wed", "thu", "fri"}, IncludeDates: []string{"2026-12-26"}, ExcludeDates: []string{"2026-12-28"}}
	friday := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	programs, err := compileEditorGraphs([]workflowGraphDefinition{graph})
	if err != nil {
		t.Fatal(err)
	}
	trigger := newWorkflowTrigger(graph, programs[graph.ID], friday.Add(-time.Hour))
	for _, tc := range []struct {
		at, slot, next time.Time
		date           string
	}{
		{friday.Add(-time.Nanosecond), time.Time{}, friday, ""},
		{friday, friday, friday.Add(30 * time.Minute), "2026-12-25"},
		{friday.Add(74 * time.Minute), friday.Add(time.Hour), friday.Add(90 * time.Minute), "2026-12-25"},
		{friday.Add(9 * time.Hour), time.Time{}, friday.Add(24 * time.Hour), ""},
		{friday.Add(24 * time.Hour), friday.Add(24 * time.Hour), friday.Add(24*time.Hour + 30*time.Minute), "2026-12-26"},
		{friday.Add(33 * time.Hour), time.Time{}, friday.Add(96 * time.Hour), ""},
		{friday.Add(72 * time.Hour), time.Time{}, friday.Add(96 * time.Hour), ""},
	} {
		event, fired := trigger.poll(tc.at, status.Snapshot{})
		if fired == tc.slot.IsZero() || !trigger.Next.Equal(tc.next) {
			t.Fatalf("at %v: due=%v next=%v want slot=%v next=%v", tc.at, fired, trigger.Next, tc.slot, tc.next)
		}
		if fired {
			var sample calendarIntervalSample
			if json.Unmarshal(event.Payload, &sample) != nil || sample.At != tc.at.Unix() || sample.Scheduled != tc.slot.Unix() ||
				sample.Date != tc.date || event.Origin != "calendar_interval" || sample.Trigger != event.Origin || sample.CatchUp == nil || *sample.CatchUp {
				t.Fatalf("unexpected planned event: %s", event.Payload)
			}
		}
	}
	if trigger.Skipped != 3 {
		t.Fatalf("expected coalescing and closed-window skips, got %d", trigger.Skipped)
	}
	midWindow := friday.Add(time.Minute)
	if enabled := newWorkflowTrigger(graph, programs[graph.ID], midWindow); !enabled.Next.Equal(friday.Add(30 * time.Minute)) {
		t.Fatalf("mid-window enable replayed a slot: next %v", enabled.Next)
	}
}

func TestWorkflowCalendarIntervalOvernightAndDST(t *testing.T) {
	if app.Lite {
		t.Skip("Standard workflow")
	}
	for _, tc := range []struct {
		name     string
		schedule config.Schedule
		period   int
		slots    []string
		date     string
	}{
		{"overnight", config.Schedule{TimeZone: "UTC", Start: "23:50", End: "00:20", Days: []string{"fri"}}, 900,
			[]string{"2026-12-25T23:50:00Z", "2026-12-26T00:05:00Z", "2027-01-01T23:50:00Z"}, "2026-12-25"},
		{"spring", config.Schedule{TimeZone: "America/New_York", Start: "01:30", End: "04:00", Days: []string{"sun"}}, 1800,
			[]string{"2026-03-08T06:30:00Z", "2026-03-08T07:00:00Z", "2026-03-08T07:30:00Z", "2026-03-15T05:30:00Z"}, "2026-03-08"},
		{"fall", config.Schedule{TimeZone: "America/New_York", Start: "01:30", End: "01:45", Days: []string{"sun"}}, 600,
			[]string{"2026-11-01T05:30:00Z", "2026-11-01T05:40:00Z", "2026-11-01T06:30:00Z", "2026-11-01T06:40:00Z", "2026-11-08T06:30:00Z"}, "2026-11-01"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			graph := workflowScheduleExample()
			graph.IntervalSeconds, graph.Schedule = tc.period, &tc.schedule
			programs, err := compileEditorGraphs([]workflowGraphDefinition{graph})
			if err != nil {
				t.Fatal(err)
			}
			first, _ := time.Parse(time.RFC3339, tc.slots[0])
			trigger := newWorkflowTrigger(graph, programs[graph.ID], first.Add(-time.Nanosecond))
			for _, value := range tc.slots[:len(tc.slots)-1] {
				slot, _ := time.Parse(time.RFC3339, value)
				if !trigger.Next.Equal(slot) {
					t.Fatalf("expected %v, got %v", slot, trigger.Next)
				}
				event, fired := trigger.poll(slot, status.Snapshot{})
				if !fired || !strings.Contains(string(event.Payload), tc.date) {
					t.Fatalf("slot %v lost service date: %s", slot, event.Payload)
				}
				if _, fired := trigger.poll(slot, status.Snapshot{}); fired {
					t.Fatalf("repeated instant %v", slot)
				}
			}
			if next := trigger.Next.UTC().Format(time.RFC3339); next != tc.slots[len(tc.slots)-1] {
				t.Fatalf("unexpected slot after window: %v", next)
			}
		})
	}
}

func TestWorkflowCalendarLiveMatchesPreview(t *testing.T) {
	if app.Lite {
		t.Skip("Standard workflow")
	}
	for _, tc := range []struct {
		name, zone, start, end string
		dates                  []string
		period, catchUp        int
		first                  string
		minutes                []int
	}{
		{"spring gap", "America/New_York", "02:30", "03:30", []string{"2026-03-08"},
			0, 0, "2026-03-08T07:00:00Z", []int{0}},
		{"fall repeated service date", "America/New_York", "01:30", "01:45", []string{"2026-11-01", "2026-11-02"},
			0, 3600, "2026-11-01T05:30:00Z", []int{0, 25 * 60}},
		{"half-hour rollback", "Australia/Lord_Howe", "01:45", "01:56", []string{"2026-04-05"},
			600, 0, "2026-04-04T14:45:00Z", []int{0, 10, 30, 40}},
		{"overnight", "Asia/Shanghai", "23:50", "00:20", []string{"2026-05-01"},
			900, 3600, "2026-05-01T15:50:00Z", []int{0, 15}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testEditor(t)
			synctest.Test(t, func(t *testing.T) {
				first, err := time.Parse(time.RFC3339, tc.first)
				if err != nil {
					t.Fatal(err)
				}
				at := first.Add(-97 * time.Second)
				time.Sleep(time.Until(at))
				graph := workflowScheduleExample()
				graph.IntervalSeconds, graph.CatchUpSeconds = tc.period, tc.catchUp
				graph.Schedule = &config.Schedule{TimeZone: tc.zone, Start: tc.start, End: tc.end, IncludeDates: tc.dates}
				reply := graphCommand(t, s, workflowGraphCommand{Operation: "schedule_preview", SampleAt: &at, Graph: &graph}, http.StatusOK)
				var preview struct{ Samples []workflowScheduleSample }
				if err := json.Unmarshal(reply.Body.Bytes(), &preview); err != nil || len(preview.Samples) != len(tc.minutes) {
					t.Fatalf("unexpected schedule preview: %s", reply.Body)
				}
				var revision uint64
				graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, http.StatusOK)
				s.gateway = &app.Gateway{}
				s.startWorkflowScheduler(t.Context())
				defer s.stopWorkflowScheduler()
				read := func(count int) workflowTriggerStatus {
					t.Helper()
					synctest.Wait()
					out := httptest.NewRecorder()
					s.ServeHTTP(out, workflowRequest(s, http.MethodGet, ""))
					var view struct {
						Schedules []workflowTriggerStatus
						History   []automation.WorkflowExecution
					}
					if out.Code != http.StatusOK || json.Unmarshal(out.Body.Bytes(), &view) != nil || len(view.Schedules) != 1 || len(view.History) != count {
						t.Fatalf("expected %d executions, got %d and %d schedules (HTTP %d)", count, len(view.History), len(view.Schedules), out.Code)
					}
					return view.Schedules[0]
				}
				st := read(0)
				for i, minutes := range tc.minutes {
					slot := first.Add(time.Duration(minutes) * time.Minute)
					if st.TimeZone != tc.zone || !st.Next.Equal(slot) || !preview.Samples[i].At.Equal(slot) {
						t.Errorf("zone %s, planned %v, preview %v, expected %v", st.TimeZone, st.Next, preview.Samples[i].At, slot)
					}
					time.Sleep(time.Until(slot))
					st = read(i + 1)
					if !st.LastScheduled.Equal(slot) || !st.Last.Equal(slot) || st.Result != "completed" {
						t.Errorf("slot %v, got %+v", slot, st)
					}
				}
				s.workflowMu.Lock()
				idle := s.workflowSchedule.done == nil && s.workflowSchedule.wake == nil
				s.workflowMu.Unlock()
				if !st.Next.IsZero() || !idle {
					t.Fatalf("worker still scheduled after final dispatch: %+v", st)
				}
			})
		})
	}
}

// Another graph's alert or debounce can wake the shared worker. A calendar
// whose next opening is in the future should only compare its deadline.
func BenchmarkWorkflowCalendarBeforeDeadline(b *testing.B) {
	if app.Lite {
		b.Skip("Standard workflow")
	}
	graph := workflowScheduleExample()
	graph.Schedule = &config.Schedule{TimeZone: "America/New_York", Start: "01:30", End: "01:45", Days: []string{"sun"}}
	now := time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC)
	var program workflowGraphProgram
	if err := program.compileTrigger(graph); err != nil {
		b.Fatal(err)
	}
	trigger := newWorkflowTrigger(graph, &program, now)
	b.ReportAllocs()
	for b.Loop() {
		if _, due := trigger.poll(now, status.Snapshot{}); due {
			b.Fatal("premature calendar dispatch")
		}
	}
}

func TestWorkflowCalendarIntervalReleasesWorkerAfterFinalDate(t *testing.T) {
	if app.Lite {
		t.Skip("Standard workflow")
	}
	s := testEditor(t)
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC()
		start := now.Truncate(time.Minute).Add(time.Minute)
		end := start.Add(time.Minute)
		graph := workflowScheduleExample()
		graph.IntervalSeconds = 30
		graph.Schedule = &config.Schedule{TimeZone: "UTC", Start: start.Format("15:04"), End: end.Format("15:04"),
			IncludeDates: []string{start.Format(time.DateOnly)}}
		var revision uint64
		graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
		s.gateway = &app.Gateway{}
		s.startWorkflowScheduler(t.Context())
		defer s.stopWorkflowScheduler()
		s.workflowMu.Lock()
		done := s.workflowSchedule.done
		s.workflowMu.Unlock()
		if done == nil {
			t.Fatal("calendar worker never started")
		}
		time.Sleep(time.Until(end))
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("calendar worker remained active after its final date")
		}
		s.workflowMu.Lock()
		idle := s.workflowSchedule.done == nil && s.workflowSchedule.wake == nil
		s.workflowMu.Unlock()
		statuses := s.workflowScheduleStatus()
		if !idle || len(statuses) != 1 || !statuses[0].Next.IsZero() || statuses[0].Result != "completed" ||
			!statuses[0].LastScheduled.Equal(start.Add(30*time.Second)) {
			t.Fatalf("worker idle=%v, final calendar status=%+v", idle, statuses)
		}
		workflow, err := s.workflowForEditor()
		if err != nil {
			t.Fatal(err)
		}
		if executions := workflow.History(); len(executions) != 2 || !executions[0].Success || !executions[1].Success {
			t.Fatalf("expected two completed calendar slots, got %+v", executions)
		}
	})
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
