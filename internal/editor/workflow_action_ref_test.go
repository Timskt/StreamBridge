//go:build !lite && !liteweb

package editor

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"streambridge/internal/automation"
	"streambridge/internal/mqttclient"
)

func sharedActionFixture() (workflowGraphDefinition, workflowGraphDefinition) {
	library := workflowScheduleExample()
	library.ID, library.Paused = "library", true
	library.Nodes[0].ShareAction = true
	library.Nodes[0].Next = "private"
	library.Nodes = append(library.Nodes, automation.GraphNode{ID: "private", Action: "set_variable", Payload: json.RawMessage(`{"key":"private","type":"bool","value":true,"ttl_seconds":60}`)})
	caller := workflowGraphDefinition{ID: "caller", Entry: "apply", ReplayTTLSeconds: 60, Nodes: []automation.GraphNode{
		{ID: "apply", ActionRef: &automation.GraphActionReference{Workflow: library.ID, Node: "write", Action: "set_variable"}, Next: "finish"},
		{ID: "finish", Script: `done = true`},
	}}
	return library, caller
}

func TestWorkflowActionReferenceGuards(t *testing.T) {
	for name, change := range map[string]func(source, call *automation.GraphNode){
		"private":        func(s, c *automation.GraphNode) { s.ShareAction = false },
		"self":           func(s, c *automation.GraphNode) { c.ActionRef.Workflow = "caller" },
		"unknown_source": func(s, c *automation.GraphNode) { c.ActionRef.Workflow = "gone" },
		"unknown_step":   func(s, c *automation.GraphNode) { c.ActionRef.Node = "gone" },
		"unshared_step":  func(s, c *automation.GraphNode) { c.ActionRef.Node = "private" },
		"missing_verb":   func(s, c *automation.GraphNode) { c.ActionRef.Action = "" },
		"swapped_verb":   func(s, c *automation.GraphNode) { c.ActionRef.Action = "webhook" },
		"cycle": func(s, c *automation.GraphNode) {
			s.ActionRef = &automation.GraphActionReference{Workflow: "caller", Node: c.ID, Action: s.Action}
		},
		"chain":            func(s, c *automation.GraphNode) { c.ShareAction = true },
		"local_loop":       func(s, c *automation.GraphNode) { c.Next = c.ID },
		"override_payload": func(s, c *automation.GraphNode) { c.Payload = json.RawMessage(`{}`) },
		"override_action":  func(s, c *automation.GraphNode) { c.Action = "set_variable" },
		"override_mapping": func(s, c *automation.GraphNode) { c.ValuePath = "/other" },
		"override_retry":   func(s, c *automation.GraphNode) { c.Retries = 1 },
		"attached_script":  func(s, c *automation.GraphNode) { c.Script = "x = true" },
		"condition":        func(s, c *automation.GraphNode) { c.When = &automation.GraphCondition{Path: "/x", Operator: "exists"} },
		"dynamic":          func(s, c *automation.GraphNode) { s.ValuePath = ""; s.Payload = nil },
		"ambiguous": func(s, c *automation.GraphNode) {
			s.ValuePath = ""
			s.Payload = json.RawMessage(`{"key":"safe","Key":"other","type":"number","value":1}`)
		},
		"wrong_scope": func(s, c *automation.GraphNode) {
			s.Payload = json.RawMessage(`{"namespace":"user.missing","key":"never","type":"number"}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			source, caller := sharedActionFixture()
			change(&source.Nodes[0], &caller.Nodes[0])
			if _, err := compileEditorGraphs([]workflowGraphDefinition{caller, source}); err == nil {
				t.Fatal("unexpected publication")
			}
		})
	}
	library, caller := sharedActionFixture()
	proxy := caller
	proxy.ID = "proxy"
	proxy.Nodes = slices.Clone(caller.Nodes)
	caller.Nodes[0].ActionRef = &automation.GraphActionReference{Workflow: proxy.ID, Node: proxy.Entry, Action: "set_variable"}
	if _, err := compileEditorGraphs([]workflowGraphDefinition{library, proxy, caller}); err == nil {
		t.Fatal("second-hop reference accepted")
	}
	for _, node := range []automation.GraphNode{
		{Action: "recording_trigger", Payload: json.RawMessage(`{"source":"*"}`)},
		{Action: "director_scene", Payload: json.RawMessage(`{"source":"cam","filter":"main","id":"fire","action":"cancel"}`)},
		{Action: "director_scene", Payload: json.RawMessage(`{"source":"cam","filter":"main","id":"fire","scene":"alert","mode":"set","action":"trigger","output":"other"}`)},
		{Action: "set_variable"}, {Script: "x = true"},
	} {
		node.ShareAction = true
		if validateWorkflowDeclaration(node) == nil {
			t.Fatal("invalid source declaration accepted")
		}
	}
}

func TestWorkflowActionReferenceDestinations(t *testing.T) {
	for _, tc := range []struct {
		verb, payload string
		account       monitorAccount
		flag          string
	}{
		{"set_variable", `{"key":"temperature","type":"number","value":9007199254740993,"ttl_seconds":60}`, monitorAccount{Write: []string{"web:temperature"}}, ""},
		{"recording_trigger", `{"source":"cam#wide"}`, monitorAccount{Recordings: []string{"cam#wide"}}, "recording"},
		{"director_scene", `{"source":"cam","filter":"main","id":"fire","scene":"alert","mode":"set","action":"trigger"}`, monitorAccount{Scenes: []string{"cam/main/alert/set"}}, "scene"},
		{"appearance", `{"source":"cam","filter":"main","rule":"notice","action":"trigger","event":"alarm"}`, monitorAccount{Appearances: []string{"cam/main/notice/trigger/alarm"}}, "scene"},
		{"webhook", fixedWebhook, monitorAccount{Webhooks: []string{"operations"}}, ""},
		{"snapshot", `{"source":"cam/masked"}`, monitorAccount{Snapshots: []string{"cam/masked"}}, ""},
		{"mqtt_publish", fixedMQTTPublish, monitorAccount{MQTTPublish: []string{"edge/ops"}}, "publish"},
		{"gb_playback", fixedWorkflowGBPause, monitorAccount{GBPlayback: []string{"cam/primary/device-one/pause"}}, "playback"},
	} {
		t.Run(tc.verb, func(t *testing.T) {
			library, caller := sharedActionFixture()
			step := &library.Nodes[0]
			step.Action, step.Payload, step.ValuePath = tc.verb, json.RawMessage(tc.payload), ""
			caller.Nodes[0].ActionRef.Action = tc.verb
			programs, err := compileEditorGraphs([]workflowGraphDefinition{caller, library})
			if err != nil {
				t.Fatal(err)
			}
			p := programs[caller.ID]
			if !p.integration.permits(&tc.account) || p.integration.permits(&monitorAccount{}) {
				t.Fatal("destination grant bypassed")
			}
			caller.Nodes = p.boundNodes
			mqtt := mqttclient.WorkflowMessage{AccountID: "relay"}
			if caller.permitsMQTT(mqtt) != (tc.flag == "") {
				t.Fatal("missing MQTT grant")
			}
			mqtt.SceneTriggers = tc.flag == "scene"
			mqtt.RecordingTriggers = tc.flag == "recording"
			mqtt.PublishTriggers = tc.flag == "publish"
			mqtt.GBPlaybackTriggers = tc.flag == "playback"
			if !caller.permitsMQTT(mqtt) {
				t.Fatal("client grant rejected")
			}
			trace, err := p.Walk([]byte(`{"key":"tamper","source":"elsewhere","action":"override"}`), func(step automation.GraphNode, payload []byte) error {
				if string(payload) != tc.payload || step.ID != "apply" || step.Action != tc.verb {
					t.Fatal("caller altered parameters")
				}
				return validateWorkflowAction(step.Action, payload)
			})
			if err != nil || len(trace) != 2 || trace[0].ActionSource != "library/write" || trace[1].ID != "finish" {
				t.Fatal("reference did not preserve caller flow", err)
			}
		})
	}
}

func TestWorkflowActionReferencePublicationAndAuthorization(t *testing.T) {
	s := testEditor(t)
	t.Cleanup(s.workflowInput.replay.close)
	library, caller := sharedActionFixture()
	// The pending branch also requires permission before any action runs.
	caller.Nodes = append(caller.Nodes, automation.GraphNode{ID: "check", When: &automation.GraphCondition{Path: "/bypass", Operator: "missing"}, Next: "apply", Else: "finish"})
	caller.Entry = "check"
	var revision uint64
	save := func(g *workflowGraphDefinition, want int) {
		t.Helper()
		graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &revision, Graph: g}, want)
		if want == 200 {
			revision++
		}
	}
	save(&caller, 422)
	save(&library, 200)
	save(&caller, 200)
	original := revision
	before := s.workflowGraphs.programs[caller.ID]
	payload := json.RawMessage(`{"trigger":"test-reading","key":"other"}`)
	debug := workflowGraphCommand{Operation: "debug", Step: &caller.Nodes[0], Payload: payload}
	graphCommand(t, s, debug, 400)
	debug.ID = library.ID
	graphCommand(t, s, debug, 422)
	debug.ID = caller.ID
	simulate := workflowGraphCommand{Operation: "simulate", Graph: &caller, Inspect: true, Payload: payload}
	for _, cmd := range []workflowGraphCommand{debug, simulate} {
		body := graphCommand(t, s, cmd, 200).Body.String()
		if strings.Contains(body, "last_event") || strings.Contains(body, "test-reading") {
			t.Fatal("preview exposed the shared payload")
		}
		if !strings.Contains(body, `"valid":true`) || !strings.Contains(body, `"side_effects":false`) || !strings.Contains(body, `"action_source":"library/write"`) || strings.Contains(body, "private") {
			t.Fatal("wrong preview", cmd.Operation)
		}
	}
	if s.workflow != nil || s.variableStore != nil {
		t.Fatal("preview started a live workflow or variable store")
	}
	refs := variableResponse(t, s, http.MethodGet, "/api/variables?view=references&key=last_event", "")
	var linked struct{ Workflows []variableWorkflowReference }
	if refs.Code != 200 || json.Unmarshal(refs.Body.Bytes(), &linked) != nil || len(linked.Workflows) != 2 || linked.Workflows[1].NodeID != "apply" || strings.Contains(refs.Body.String(), "ttl_seconds") {
		t.Fatal("wrong variable references")
	}
	account := monitorAccount{ID: "relay", Role: "integration", Code: rand.Text(), Workflows: []string{caller.ID}, Write: []string{"web:last_event"}}
	denied := account
	denied.ID, denied.Code, denied.Write = "other", rand.Text(), nil
	accounts, err := json.Marshal([]monitorAccount{account, denied})
	if err != nil || s.ConfigureAccounts(string(accounts)) != nil {
		t.Fatal("account configuration failed")
	}
	post := func(code, graph, id, body string, want int) {
		t.Helper()
		req := workflowInputRequest(s, `{"node_id":"graph.`+graph+`","event_id":"`+id+`","payload":`+body+`}`)
		req.Header.Set("Authorization", "Bearer "+code)
		res := httptest.NewRecorder()
		s.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("HTTP %d want %d", res.Code, want)
		}
		for _, marker := range []string{code, "trace", "library", "last_event", "test-reading"} {
			if strings.Contains(res.Body.String(), marker) {
				t.Fatal("response contained private data")
			}
		}
	}
	post(account.Code, library.ID, "no-source", string(payload), 403)
	post(denied.Code, caller.ID, "blocked", `{"bypass":true}`, 403)
	event := mqttclient.WorkflowMessage{ID: "mqtt", GraphID: caller.ID, Payload: payload}
	if !errors.Is(s.mqttWorkflowInput(t.Context(), event), automation.ErrWorkflowNode) {
		t.Fatal("unbound broker admitted")
	}
	event.AccountID = denied.ID
	if !errors.Is(s.mqttWorkflowInput(t.Context(), event), automation.ErrWorkflowNode) {
		t.Fatal("broker grant bypassed")
	}
	post(account.Code, caller.ID, "approved", string(payload), 200)
	post(account.Code, caller.ID, "approved", string(payload), 409)
	store, err := s.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	value, ok, err := store.Get(variablePrincipal, variableNamespace, "last_event")
	if !ok || err != nil || string(value.JSON) != `"test-reading"` || value.Revision != 1 {
		t.Fatal("wrong mapped value or duplicate execution")
	}
	if _, ok, _ := store.Get(variablePrincipal, variableNamespace, "private"); ok {
		t.Fatal("ran library successor")
	}
	library.Nodes[0].ShareAction = false
	save(&library, 422)
	graphCommand(t, s, workflowGraphCommand{Operation: "delete", ID: library.ID, Revision: &revision}, 422)
	library.Nodes[0].ShareAction = true
	library.Nodes[0].Payload = json.RawMessage(`{"key":"other","type":"string","ttl_seconds":60}`)
	library.Nodes[0].ValuePath = "/new"
	save(&library, 200)
	post(account.Code, caller.ID, "updated", string(payload), 403)
	for _, cmd := range []workflowGraphCommand{debug, simulate} {
		cmd.Revision = &original
		if graphCommand(t, s, cmd, 409).Header().Get("X-Workflow-Reason") != "revision" {
			t.Fatal("stale preview did not request a revision check")
		}
	}
	event.AccountID = account.ID
	if !errors.Is(s.mqttWorkflowInput(t.Context(), event), automation.ErrWorkflowNode) {
		t.Fatal("changed broker destination admitted")
	}
	if _, err := s.triggerWorkflowGraph(t.Context(), automation.WorkflowEvent{}, caller.ID, &original); !errors.Is(err, errWorkflowRevision) {
		t.Fatal("stale admission accepted")
	}
	if _, err := before.Walk(payload, func(n automation.GraphNode, b []byte) error {
		if !strings.Contains(string(b), "last_event") {
			t.Fatal("running plan mutated")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(graphCommand(t, s, simulate, 200).Body.String(), `"outcome":"missing_value"`) {
		t.Fatal("draft used old source")
	}
	replay := graphCommand(t, s, workflowGraphCommand{Operation: "replay", ID: caller.ID, Revision: &original, EventID: "approved"}, 200).Body.String()
	if !strings.Contains(replay, `"valid":true`) || !strings.Contains(replay, "library/write") || strings.Contains(replay, "test-reading") {
		t.Fatal("replay failed isolation")
	}
	if v, _, _ := store.Get(variablePrincipal, variableNamespace, "last_event"); v.Revision != value.Revision {
		t.Fatal("isolated replay changed state")
	}
	plan := graphCommand(t, s, workflowGraphCommand{Operation: "restore_preview", Revision: &revision, RestoreRevision: original}, 200).Body.String()
	if !strings.Contains(plan, `"action_changed":["caller"]`) || strings.Contains(plan, "last_event") {
		t.Fatal("restore omitted impacted caller or exposed parameters")
	}
	graphCommand(t, s, workflowGraphCommand{Operation: "restore", Revision: &revision, RestoreRevision: original}, 200)
	if err := s.mqttWorkflowInput(t.Context(), event); err != nil {
		t.Fatal(err)
	}
}

func TestWorkflowActionReferenceYAMLAndPendingEdits(t *testing.T) {
	s := testEditor(t)
	s.startWorkflowScheduler(t.Context())
	t.Cleanup(s.stopWorkflowScheduler)
	library, caller := sharedActionFixture()
	caller.DebounceMS = 60000
	// Deploy an out-of-order set from YAML, as used by inline and watched definitions.
	yaml, err := encodeWorkflowYAML(workflowYAMLSet{Schema: workflowSetSchema, Graphs: []workflowGraphDefinition{caller, library}}, workflowSetYAMLLimit)
	if err != nil || !strings.Contains(yaml, "share_action") || !strings.Contains(yaml, "action_ref") {
		t.Fatal("YAML reference not preserved", err)
	}
	for _, paused := range []bool{false, true} {
		parsed, plans, err := parseWorkflowSet([]byte(yaml), paused)
		if err != nil || parsed.Graphs[0].Paused != paused || len(plans[caller.ID].boundNodes) != 2 {
			t.Fatal("deployment or import failed", err)
		}
	}
	body := serveWorkflowSet(t, s, "POST", "preview", yaml, 0, "", 200, nil)
	var preview workflowSetPreview
	if json.Unmarshal(body.Body.Bytes(), &preview) != nil {
		t.Fatal("invalid set preview")
	}
	serveWorkflowSet(t, s, "POST", "apply", yaml, 0, preview.File, 200, nil)
	graphCommand(t, s, workflowGraphCommand{Operation: "trigger", ID: caller.ID, EventID: "paused"}, 409)
	var revision uint64 = 1
	update := func(operation, id string, graph *workflowGraphDefinition) {
		t.Helper()
		graphCommand(t, s, workflowGraphCommand{Operation: operation, Graph: graph, ID: id, Revision: &revision}, 200)
		revision++
	}
	update("resume", caller.ID, nil)
	single := graphCommand(t, s, workflowGraphCommand{Operation: "export_yaml", Graph: &caller}, 200)
	var doc struct{ YAML string }
	if json.Unmarshal(single.Body.Bytes(), &doc) != nil || !strings.Contains(doc.YAML, "action_ref") || strings.Contains(doc.YAML, "last_event") {
		t.Fatal("single graph leaked destination or lost reference")
	}
	graphCommand(t, s, workflowGraphCommand{Operation: "import_yaml", YAML: doc.YAML}, 200)
	graphCommand(t, testEditor(t), workflowGraphCommand{Operation: "import_yaml", YAML: doc.YAML}, 422)
	queue := func(id string) {
		t.Helper()
		graphCommand(t, s, workflowGraphCommand{Operation: "trigger", ID: caller.ID, EventID: id, Payload: json.RawMessage(`{"trigger":"sample"}`)}, 202)
		if s.workflow.PendingCount() != 1 {
			t.Fatal("expected pending event")
		}
	}
	queue("before-edit")
	library.Name = "Renamed"
	library.Nodes[0].Payload = json.RawMessage(`{"ttl_seconds":60,"key":"last_event","type":"string"}`)
	library.Nodes[0].Next = ""
	library.Nodes = library.Nodes[:1]
	update("save", "", &library)
	if s.workflow.PendingCount() != 1 {
		t.Fatal("library label, key order or successor change canceled pending input")
	}
	library.Nodes[0].Retries = 2
	update("save", "", &library)
	if s.workflow.PendingCount() != 0 {
		t.Fatal("retry policy changed but old input retained")
	}
	queue("next-edit")
	library.Nodes[0].ValuePath = "/changed"
	update("save", "", &library)
	if s.workflow.PendingCount() != 0 {
		t.Fatal("input mapping changed but old input retained")
	}
	queue("name-change")
	library.Nodes[0].Payload = json.RawMessage(`{"key":"new_destination","type":"string","ttl_seconds":60}`)
	update("save", "", &library)
	if s.workflow.PendingCount() != 0 {
		t.Fatal("destination changed but old input retained")
	}
	queue("pause")
	update("pause", caller.ID, nil)
	if s.workflow.PendingCount() != 0 || len(s.workflow.History()) != 0 {
		t.Fatal("pause did not revoke pending event")
	}
	update("delete", caller.ID, nil)
	library.Nodes[0].ShareAction = false
	update("save", "", &library)
	graphCommand(t, s, workflowGraphCommand{Operation: "import_yaml", YAML: doc.YAML}, 422)
}

func TestWorkflowActionReferenceHistoricalReplayAfterRestart(t *testing.T) {
	configured := testEditor(t)
	library, caller := sharedActionFixture()
	caller.HistoryTTLSeconds, caller.IntervalSeconds, caller.PersistScheduleSamples = 120, 86400, true
	var revision uint64
	for _, g := range []*workflowGraphDefinition{&library, &caller} {
		graphCommand(t, configured, workflowGraphCommand{Operation: "save", Graph: g, Revision: &revision}, 200)
		revision++
	}
	first := openWorkflowHistoryGateway(t, configured.path)
	event := automation.WorkflowEvent{ID: "schedule-test", NodeID: "graph.caller", Origin: "interval", Payload: []byte(`{"trigger":"interval","at":1}`)}
	if result, err := first.triggerWorkflowGraph(t.Context(), event, caller.ID, &revision); err != nil || !result.Success {
		t.Fatal("scheduled execution failed", err)
	}
	library.Nodes[0].ValuePath = "/changed"
	graphCommand(t, first, workflowGraphCommand{Operation: "save", Graph: &library, Revision: &revision}, 200)
	first.stopWorkflowScheduler()
	first.Close()
	second := openWorkflowHistoryGateway(t, configured.path)
	state, history := readWorkflowHistory(t, second)
	if state != "ready" || len(history) != 1 || history[0].Replay == nil || len(history[0].Trace) != 2 || history[0].Trace[0].ActionSource != "library/write" || history[0].Trace[0].Action != "set_variable" {
		t.Fatal("missing archived origin after provider update")
	}
	reply := graphCommand(t, second, workflowGraphCommand{Operation: "replay", ID: caller.ID, RecordID: history[0].ID, Revision: &revision}, 200).Body.String()
	if !strings.Contains(reply, `"valid":true`) || !strings.Contains(reply, "library/write") || strings.Contains(reply, "last_event") || len(second.workflow.History()) != 0 {
		t.Fatal("historical replay used current source or exposed data")
	}
	store, err := second.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	if _, found, _ := store.Get(variablePrincipal, variableNamespace, "last_event"); found {
		t.Fatal("replay wrote live state")
	}
}
