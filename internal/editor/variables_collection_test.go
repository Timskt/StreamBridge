//go:build !lite && !liteweb

package editor

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/mqttclient"
)

func collectionAccounts(t *testing.T, s *Server) (monitorAccount, monitorAccount, monitorAccount) {
	t.Helper()
	grants := []string{"web:queue", "business:temp"}
	both := monitorAccount{ID: "both", Role: "integration", Code: rand.Text(), Read: grants, Write: grants, Workflows: []string{"collect", "reuse"}}
	writer, reader := both, both
	writer.ID, writer.Code, writer.Read = "writer", rand.Text(), nil
	reader.ID, reader.Code, reader.Write = "reader", rand.Text(), nil
	data, err := json.Marshal([]monitorAccount{both, reader, writer})
	if err != nil || s.ConfigureAccounts(string(data)) != nil {
		t.Fatal("collection fixture account initialization")
	}
	return both, writer, reader
}

func TestVariablesCollectionScopedReadAndWrite(t *testing.T) {
	s := testEditor(t)
	both, writer, reader := collectionAccounts(t, s)
	call := func(user monitorAccount, path, body string, want int) string {
		t.Helper()
		method := http.MethodPost
		if body == "" {
			method = http.MethodGet
		}
		req := variableRequest(s, method, "/api/variables"+path, body)
		req.Header.Set("Authorization", "Bearer "+user.Code)
		resp := httptest.NewRecorder()
		s.ServeHTTP(resp, req)
		if resp.Code != want || resp.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected status %d want %d", resp.Code, want)
		}
		if want != 200 && strings.Contains(resp.Body.String(), "9007199254740993") {
			t.Fatal("rejected request included the exact value")
		}
		return resp.Body.String()
	}
	const push = `{"operation":"queue_push","key":"queue","capacity":1,"type":"number","value":9007199254740993,"ttl_seconds":60,"expected_revision":0}`
	const pop = `{"operation":"queue_pop","key":"queue","ttl_seconds":60}`
	const window = `{"operation":"window_add","namespace":"business","key":"temp","capacity":300,"window_seconds":300,"type":"number","value":9007199254740993.1,"ttl_seconds":600}`
	call(both, "", push, 200)
	call(both, "", push, 409)
	call(both, "", strings.Replace(push, `,"expected_revision":0`, "", 1), 409)
	for _, user := range []monitorAccount{writer, reader} {
		for _, operation := range []string{push, pop, window} {
			call(user, "", operation, 403)
		}
	}
	call(writer, "?key=queue", "", 403)
	call(both, "", strings.Replace(pop, `"queue"`, `"other"`, 1), 403)
	call(both, "", strings.Replace(pop, "}", `,"expected_revision":2}`, 1), 409)
	if body := call(both, "", pop, 200); !strings.Contains(body, `"popped_json":"9007199254740993"`) || !strings.Contains(body, `"value_json":"[]"`) {
		t.Fatal("FIFO response lost the exact item or the new queue")
	}
	if body := call(both, "", pop, 200); strings.Contains(body, "popped") || !strings.Contains(body, `"applied":false`) {
		t.Fatal("empty pop returned a value")
	}
	call(both, "", window, 200)
	call(writer, "?namespace=business&key=temp", "", 403)
	call(reader, "?namespace=business&key=temp&view=changes", "", 403)
	if body := call(reader, "?namespace=business&key=temp", "", 200); !strings.Contains(body, `"average":"9007199254740993.1"`) || !strings.Contains(body, `"count":1`) {
		t.Fatal("window summary missing or rounded")
	}
	if body := call(writer, "", `{"operation":"set","key":"queue","type":"array","value":[null],"ttl_seconds":60}`, 200); strings.TrimSpace(body) != `{"accepted":true}` {
		t.Fatal("legacy write-only response changed")
	}
	if body := call(both, "", pop, 200); !strings.Contains(body, `"popped_json":"null"`) || !strings.Contains(body, `"popped":null`) {
		t.Fatal("null pop was mistaken for an empty queue")
	}
}

func TestVariablesCollectionRejectsInvalidCommandsAndOversize(t *testing.T) {
	s := testEditor(t)
	const path = "/api/variables"
	for _, invalid := range []string{
		`{"operation":"set","capacity":3,"type":"number","value":0}`,
		`{"operation":"queue_push","type":"string","value":"x"}`,
		`{"operation":"set_remove","capacity":0,"type":"number","value":1}`,
		`{"operation":"queue_pop","type":"number","value":1}`,
		`{"operation":"queue_pop","capacity":1}`,
		`{"operation":"set_add","capacity":0,"type":"number","value":1}`,
		`{"operation":"set_add","capacity":1,"type":"object","value":{}}`,
		`{"operation":"ring_push","capacity":301,"type":"number","value":1}`,
		`{"operation":"ring_push","capacity":1,"type":"number","value":1,"window_seconds":2}`,
		`{"operation":"window_add","capacity":1,"type":"number","value":1}`,
		`{"operation":"window_add","capacity":1,"type":"number","value":1,"window_seconds":86401}`,
		`{"operation":"window_add","capacity":1,"type":"number","value":1,"window_seconds":300,"at":0}`,
		`{"operation":"window_add","capacity":1,"type":"string","value":"10","window_seconds":3}`,
	} {
		body := strings.TrimSuffix(invalid, "}") + `,"key":"input","ttl_seconds":60}`
		if response := variableResponse(t, s, http.MethodPost, path, body); response.Code != 400 && response.Code != 422 {
			t.Fatal("invalid command accepted", invalid, response.Code)
		}
	}
	const huge = `{"operation":"ring_push","capacity":4,"type":"string","key":"input","ttl_seconds":60,"value":"`
	write := huge + strings.Repeat("x", 2048) + `"}`
	if response := variableResponse(t, s, http.MethodPost, path, write); response.Code != 200 || !strings.Contains(response.Body.String(), `"revision_text":"1"`) {
		t.Fatal("invalid commands modified the variable")
	}
	if response := variableResponse(t, s, http.MethodPost, path, write); response.Code != 413 || !strings.Contains(response.Body.String(), "4 KiB") {
		t.Fatal("byte exhaustion was not reported", response.Code)
	}
	if result := variableResponse(t, s, http.MethodGet, path+"?key=input", ""); !strings.Contains(result.Body.String(), `"revision_text":"1"`) {
		t.Fatal("oversize write changed revision")
	}
}

func TestVariablesCollectionPrivateSnapshotRestart(t *testing.T) {
	cfg := config.Config{VariablePersistence: new(true)}
	s := testEditor(t)
	stop := startVariableStore(t, s, cfg)
	const path = "/api/variables"
	const reading = `{"operation":"window_add","key":"samples","capacity":3,"window_seconds":300,"type":"number","value":29.125,"ttl_seconds":600}`
	for _, body := range []string{
		`{"operation":"history_persistence","namespace":"web","enabled":true}`,
		`{"operation":"set","key":"jobs","type":"array","value":[9007199254740993],"ttl_seconds":600}`,
		`{"operation":"ring_push","key":"jobs","type":"string","value":"camera","capacity":2,"ttl_seconds":600}`,
		reading,
	} {
		if resp := variableResponse(t, s, http.MethodPost, path, body); resp.Code != http.StatusOK {
			t.Fatal("snapshot write failed", resp.Code)
		}
	}
	stop()
	restored, err := Listen(s.path, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { restored.Close() })
	startVariableStore(t, restored, cfg)
	if body := variableResponse(t, restored, http.MethodGet, path+"?view=changes&namespace=web", "").Body.String(); !strings.Contains(body, `"operation":"window_add"`) || !strings.Contains(body, `"operation":"ring_push"`) {
		t.Fatal("collection history lost across snapshot restart")
	}
	pop := `{"operation":"queue_pop","key":"jobs","expected_revision":2,"ttl_seconds":600}`
	if body := variableResponse(t, restored, http.MethodPost, path, pop).Body.String(); !strings.Contains(body, `"popped_json":"9007199254740993"`) {
		t.Fatal("array CAS, order or precision lost on restart")
	}
	if body := variableResponse(t, restored, http.MethodPost, path, reading).Body.String(); !strings.Contains(body, `"sum":"58.25"`) || !strings.Contains(body, `"count":2`) {
		t.Fatal("restored samples were not combined with the new reading")
	}
}

func TestWorkflowCollectionYAMLIngressAndReplay(t *testing.T) {
	s := testEditor(t)
	both, writer, reader := collectionAccounts(t, s)
	const yaml = `id: collect
entry: sample
replay_ttl_seconds: 60
nodes:
  - id: sample
    action: collect_variable
    share_action: true
    value_path: /reading
    payload:
      namespace: business
      key: temp
      operation: window_add
      capacity: 300
      window_seconds: 300
      type: number
      ttl_seconds: 600
    next: orders
  - id: orders
    action: collect_variable
    payload:
      key: queue
      operation: queue_push
      capacity: 2
      type: number
      value: 9007199254740993
      ttl_seconds: 600
`
	var imported, exported workflowGraphCommand
	response := graphCommand(t, s, workflowGraphCommand{Operation: "import_yaml", YAML: yaml}, 200)
	if json.Unmarshal(response.Body.Bytes(), &imported) != nil || imported.Graph == nil {
		t.Fatal("import failed")
	}
	graph := imported.Graph
	roundTrip := graphCommand(t, s, workflowGraphCommand{Operation: "export_yaml", Graph: graph}, 200)
	if json.Unmarshal(roundTrip.Body.Bytes(), &exported) != nil || !strings.Contains(exported.YAML, "9007199254740993") {
		t.Fatal("YAML rounded fixed value")
	}
	exported.Operation = "import_yaml"
	if importedAgain := graphCommand(t, s, exported, 200); importedAgain.Body.String() != response.Body.String() {
		t.Fatal("YAML changed the collection parameters")
	}
	graph.Paused = false
	var revision uint64
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: graph, Revision: &revision}, 200)
	revision++
	const sample = `{"reading":23.75,"capacity":1,"operation":"queue_pop","key":"other"}`
	if body := graphCommand(t, s, workflowGraphCommand{Operation: "simulate", Graph: graph, Payload: json.RawMessage(sample)}, 200).Body.String(); !strings.Contains(body, `"valid":true`) {
		t.Fatal("simulation failed")
	}
	post := func(code string, want int) {
		t.Helper()
		req := workflowInputRequest(s, `{"event_id":"http","node_id":"graph.collect","payload":`+sample+`}`)
		req.Header.Set("Authorization", "Bearer "+code)
		resp := httptest.NewRecorder()
		s.ServeHTTP(resp, req)
		if resp.Code != want {
			t.Fatalf("workflow ingress status %d want %d", resp.Code, want)
		}
	}
	post(writer.Code, 403)
	post(reader.Code, 403)
	if r := variableResponse(t, s, http.MethodGet, "/api/variables?key=queue", ""); r.Code != 404 {
		t.Fatal("simulation or rejected ingress committed changes")
	}
	post(both.Code, 200)
	post(both.Code, 409)
	event := mqttclient.WorkflowMessage{ID: "mqtt", GraphID: graph.ID, Payload: []byte(sample)}
	for _, id := range []string{"", writer.ID, reader.ID} {
		event.AccountID = id
		if err := s.mqttWorkflowInput(t.Context(), event); !errors.Is(err, automation.ErrWorkflowNode) {
			t.Fatal("unbound or insufficiently authorized MQTT account", err)
		}
	}
	event.AccountID = both.ID
	if err := s.mqttWorkflowInput(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	if err := s.mqttWorkflowInput(t.Context(), event); !errors.Is(err, automation.ErrWorkflowDuplicate) {
		t.Fatal("duplicate trigger", err)
	}
	if body := graphCommand(t, s, workflowGraphCommand{Operation: "replay", ID: graph.ID, Revision: &revision, EventID: "http"}, 200).Body.String(); !strings.Contains(body, `"side_effects":false`) {
		t.Fatal("missing isolated replay")
	}
	if body := variableResponse(t, s, http.MethodGet, "/api/variables?key=queue", "").Body.String(); !strings.Contains(body, `"value_json":"[9007199254740993,9007199254740993]"`) {
		t.Fatal("queue contents or precision changed")
	}
	if body := variableResponse(t, s, http.MethodGet, "/api/variables?key=temp&namespace=business", "").Body.String(); !strings.Contains(body, `"count":2`) || !strings.Contains(body, `"capacity":300`) || !strings.Contains(body, `"sum":"47.5"`) {
		t.Fatal("wrong sample count or external event altered the parameters")
	}
	reuse := &workflowGraphDefinition{ID: "reuse", Entry: "again", Nodes: []automation.GraphNode{{ID: "again", ActionRef: &automation.GraphActionReference{Workflow: graph.ID, Node: "sample", Action: workflowCollectionAction}}}}
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: reuse, Revision: &revision}, 200)
	event.ID, event.GraphID, event.AccountID = "again", reuse.ID, writer.ID
	if err := s.mqttWorkflowInput(t.Context(), event); !errors.Is(err, automation.ErrWorkflowNode) {
		t.Fatal("shared action bypassed read permission", err)
	}
	event.AccountID = both.ID
	if err := s.mqttWorkflowInput(t.Context(), event); err != nil {
		t.Fatal("shared action", err)
	}
	refs := variableResponse(t, s, http.MethodGet, "/api/variables?view=references&key=temp&namespace=business", "")
	if strings.Count(refs.Body.String(), `"access":"read_write"`) != 2 {
		t.Fatal("missing read/write reference")
	}
}

func TestWorkflowCollectionPackagedExample(t *testing.T) {
	data, err := os.ReadFile("../../configs/workflows.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	s := testEditor(t)
	writeWorkflowDeployment(t, s.path, string(data))
	if err := ValidateWorkflowSetFile(s.path, workflowDeploymentName); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureWorkflowSet(workflowDeploymentName, false); err != nil {
		t.Fatal(err)
	}
	const id = "room-temperature"
	graph := s.workflowGraphs.graphAt(id, 1)
	if graph == nil || !graph.Paused {
		t.Fatal("packaged collection example must start paused")
	}
	revision := uint64(1)
	graphCommand(t, s, workflowGraphCommand{Operation: "resume", ID: id, Revision: &revision}, 200)
	revision++
	graphCommand(t, s, workflowGraphCommand{Operation: "trigger", ID: id, Revision: &revision, EventID: "sample", Payload: json.RawMessage(`{"reading":23.125}`)}, 200)
	if body := variableResponse(t, s, http.MethodGet, "/api/variables?namespace=business&key=temperature", "").Body.String(); !strings.Contains(body, `"average":"23.125"`) {
		t.Fatal("packaged collection example did not update the window")
	}
}

func TestWorkflowCollectionRequiresFixedPolicy(t *testing.T) {
	const valid = `{"key":"queue","type":"string","value":"ok","ttl_seconds":60,"capacity":1,"operation":"queue_push"}`
	for _, bad := range []string{"", "{}", strings.Replace(valid, "queue_push", "queue_pop", 1),
		strings.Replace(valid, "queue_push", "unknown", 1), strings.Replace(valid, "queue_push", "window_add", 1),
		strings.Replace(valid, `"capacity":1`, `"capacity":1,"capacity":2`, 1), strings.Replace(valid, `"key"`, `"Key"`, 1),
		strings.Replace(valid, `"capacity":1`, `"expected_revision":1`, 1)} {
		if err := validateWorkflowDeclaration(automation.GraphNode{Action: workflowCollectionAction, Payload: json.RawMessage(bad)}); err == nil {
			t.Fatal("invalid workflow declaration accepted", bad)
		}
	}
	if validateWorkflowAction("set_variable", []byte(valid)) == nil {
		t.Fatal("ordinary variable action gained collection access")
	}
	node := automation.GraphNode{Action: workflowCollectionAction, Payload: json.RawMessage(valid)}
	permissions := compileWorkflowPermissions([]automation.GraphNode{{When: &automation.GraphCondition{Operator: "exists"}}, node})
	if permissions.permits(&monitorAccount{Write: []string{"web:queue"}}) || !permissions.permits(&monitorAccount{Read: []string{"web:queue"}, Write: []string{"web:queue"}}) {
		t.Fatal("conditional collection permissions were not compiled")
	}
}

func TestVariablesCollectionBrowser(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_TEST_COLLECTION_BROWSER") != "1" {
		t.Skip("set STREAMBRIDGE_TEST_COLLECTION_BROWSER=1 for Chrome integration")
	}
	s := testEditor(t)
	if err := os.WriteFile(s.path, historyYAML(t, historyLocalConfig(t)), 0600); err != nil {
		t.Fatal(err)
	}
	startWorkflowMQTTGateway(t, s)
	out := os.Getenv("STREAMBRIDGE_TEST_ARTIFACTS")
	if out == "" {
		out = t.TempDir()
	} else if err := os.MkdirAll(out, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "../../scripts/variable-collection-smoke.cjs")
	cmd.Env = append(os.Environ(), "STREAMBRIDGE_TEST_COLLECTION_URL="+s.Address(), "STREAMBRIDGE_TEST_COLLECTION_CODE="+s.Code(), "STREAMBRIDGE_TEST_COLLECTION_OUT="+out)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("collection browser: %v\n%s", err, strings.ReplaceAll(string(output), s.Code(), "[redacted]"))
	}
}
