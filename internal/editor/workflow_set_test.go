package editor

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"streambridge/internal/app"
	"streambridge/internal/automation"
)

func TestWorkflowRestorePreviewIsReadOnlyAndMatchesRestore(t *testing.T) {
	if app.Lite {
		t.Skip("Standard workflow graph")
	}
	s := testEditor(t)
	s.readOnlyCode = rand.Text()
	var revision uint64
	mutate := func(command workflowGraphCommand) {
		t.Helper()
		command.Revision = &revision
		graphCommand(t, s, command, http.StatusOK)
		revision++
	}
	provider := workflowGraphDefinition{ID: "provider", Paused: true, Entry: "write", Nodes: []automation.GraphNode{
		{ID: "write", Script: `result = "archived-content"`},
	}}
	caller := workflowGraphDefinition{ID: "caller", Entry: "use", Nodes: []automation.GraphNode{
		{ID: "use", ScriptRef: &automation.GraphScriptReference{Workflow: provider.ID, Node: "write"}},
	}}
	pausedLater := provider
	pausedLater.ID, pausedLater.Paused = "activate", false
	for _, graph := range []*workflowGraphDefinition{&provider, &caller, &pausedLater} {
		mutate(workflowGraphCommand{Operation: "save", Graph: graph})
	}
	archived := revision
	provider.Nodes = []automation.GraphNode{{ID: "write", Script: `result = "active-content"`}}
	mutate(workflowGraphCommand{Operation: "save", Graph: &provider})
	mutate(workflowGraphCommand{Operation: "pause", ID: pausedLater.ID})
	extra := provider
	extra.ID = "remove"
	mutate(workflowGraphCommand{Operation: "save", Graph: &extra})
	const fileContent = "archived-content"
	filePath := s.path + workflowGraphSuffix
	before, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	baseline := revision
	request := workflowGraphCommand{Operation: "restore_preview", Revision: &baseline, RestoreRevision: archived}
	response := graphCommand(t, s, request, http.StatusOK)
	var plan workflowRestorePreview
	if err := json.Unmarshal(response.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Revision != strconv.FormatUint(baseline, 10) || plan.Restore != strconv.FormatUint(archived, 10) ||
		!reflect.DeepEqual(plan.Activated, []string{"activate"}) || !reflect.DeepEqual(plan.Paused, []string{"provider"}) ||
		!reflect.DeepEqual(plan.ScriptChanged, []string{"caller"}) || !reflect.DeepEqual(plan.Unchanged, []string{"caller"}) ||
		!reflect.DeepEqual(plan.Updated, []string{"provider", "activate"}) || !reflect.DeepEqual(plan.Removed, []string{"remove"}) || len(plan.Added) != 0 {
		t.Fatalf("unexpected rollback plan %+v", plan)
	}
	if strings.Contains(response.Body.String(), fileContent) || strings.Contains(response.Body.String(), "active-content") {
		t.Fatal("preflight exposed graph payload")
	}
	for _, tc := range []struct {
		name, header, value string
		status              int
	}{
		{"cross origin", "Origin", "http://foreign.invalid", http.StatusForbidden},
		{"read only", "Authorization", "Bearer " + s.readOnlyCode, http.StatusForbidden},
		{"anonymous", "Authorization", "", http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			req := workflowRequest(s, http.MethodPost, string(body))
			req.URL.Path = "/api/workflow/graphs"
			req.Header.Set(tc.header, tc.value)
			res := httptest.NewRecorder()
			s.ServeHTTP(res, req)
			if res.Code != tc.status {
				t.Fatalf("status %d want %d", res.Code, tc.status)
			}
		})
	}
	graphCommand(t, s, workflowGraphCommand{Operation: "restore_preview", Revision: &baseline, RestoreRevision: baseline}, http.StatusNotFound)
	graphCommand(t, s, workflowGraphCommand{Operation: "restore_preview", Revision: &baseline}, http.StatusBadRequest)
	if after, err := os.ReadFile(filePath); err != nil || !reflect.DeepEqual(before, after) || s.workflowGraphs.Current.Revision != baseline || s.workflow != nil {
		t.Fatal("preflight wrote state or started a workflow")
	}
	extra.Name = "updated by another editor"
	mutate(workflowGraphCommand{Operation: "save", Graph: &extra})
	graphCommand(t, s, request, http.StatusConflict)
	request.Operation = "restore"
	graphCommand(t, s, request, http.StatusConflict)
	mutate(workflowGraphCommand{Operation: "restore", RestoreRevision: archived})
	restored := s.workflowGraphs.Current.Graphs
	if len(restored) != 3 || !findWorkflowGraph(restored, "provider").Paused || findWorkflowGraph(restored, "activate").Paused ||
		inlineWorkflowScript(findWorkflowGraph(restored, "provider"), "write") != `result = "archived-content"` {
		t.Fatal("restored graph state differs from the preview")
	}
}

func serveWorkflowSet(t *testing.T, s *Server, method, mode, body string, revision uint64, digest string, status int, edit func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	request := workflowRequest(s, method, body)
	request.URL.Path = "/api/workflow/graphs"
	request.URL.RawQuery = "set=" + mode
	request.Header.Set("Content-Type", "application/yaml")
	request.Header.Set("X-Workflow-Revision", strconv.FormatUint(revision, 10))
	if digest != "" {
		request.Header.Set("X-Workflow-File", digest)
	}
	if edit != nil {
		edit(request)
	}
	response := httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != status {
		t.Fatalf("workflow set %s: status %d want %d. %s", mode, response.Code, status, response.Body.String())
	}
	return response
}

func TestWorkflowSetYAMLRoundTrip(t *testing.T) {
	s := testEditor(t)
	if app.Lite {
		serveWorkflowSet(t, s, http.MethodGet, "export", "", 0, "", 501, nil)
		return
	}
	graph, err := parseWorkflowYAML(workflowYAMLExample)
	if err != nil {
		t.Fatal(err)
	}
	graph.Paused = false
	other := graph
	other.ID, other.Paused = "remove", true
	unchanged := graph
	unchanged.ID, unchanged.Paused = "keep", true
	for i, item := range []*workflowGraphDefinition{&graph, &other, &unchanged} {
		revision := uint64(i)
		graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &revision, Graph: item}, 200)
	}
	response := serveWorkflowSet(t, s, http.MethodGet, "export", "", 0, "", 200, nil)
	if response.Header().Get("Content-Type") != "application/yaml; charset=utf-8" ||
		!strings.Contains(response.Header().Get("Content-Disposition"), "streambridge-workflows.yaml") ||
		response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("download headers missing")
	}
	var exported workflowYAMLSet
	if err := decodeWorkflowYAML(response.Body, workflowSetYAMLLimit, &exported); err != nil {
		t.Fatal(err)
	}
	if exported.Schema != workflowSetSchema || len(exported.Graphs) != 3 || !exported.Graphs[0].Paused || s.workflowGraphs.Current.Graphs[0].Paused {
		t.Fatal("export did not produce a paused copy")
	}
	newGraph := graph
	newGraph.ID = "new"
	exported.Graphs = []workflowGraphDefinition{exported.Graphs[0], exported.Graphs[2], newGraph}
	exported.Graphs[0].Nodes = append([]automation.GraphNode(nil), exported.Graphs[0].Nodes...)
	// adjacent integers above 2^53 must remain distinct during diff and storage
	condition := *exported.Graphs[0].Nodes[0].When
	condition.Value = json.RawMessage("9007199254740992")
	exported.Graphs[0].Nodes[0].When = &condition
	yaml, err := encodeWorkflowYAML(exported, workflowSetYAMLLimit)
	if err != nil {
		t.Fatal(err)
	}
	path := s.path + workflowGraphSuffix
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	preview := serveWorkflowSet(t, s, http.MethodPost, "preview", yaml, 3, "", 200, nil)
	var plan workflowSetPreview
	if err := json.Unmarshal(preview.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Revision != "3" || plan.Total != 3 || len(plan.File) != 64 ||
		!reflect.DeepEqual(plan.Added, []string{"new"}) || !reflect.DeepEqual(plan.Updated, []string{"monitor"}) ||
		!reflect.DeepEqual(plan.Removed, []string{"remove"}) || !reflect.DeepEqual(plan.Unchanged, []string{"keep"}) {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	serveWorkflowSet(t, s, http.MethodPost, "apply", yaml, 2, plan.File, 409, nil)
	serveWorkflowSet(t, s, http.MethodPost, "apply", yaml+"# changed\n", 3, plan.File, 409, nil)
	serveWorkflowSet(t, s, http.MethodPost, "apply", yaml, 3, "", 409, nil)
	if after, err := os.ReadFile(path); err != nil || string(before) != string(after) || s.workflowGraphs.Current.Revision != 3 {
		t.Fatal("preflight or rejected apply wrote state")
	}
	serveWorkflowSet(t, s, http.MethodPost, "apply", yaml, 3, plan.File, 200, nil)
	serveWorkflowSet(t, s, http.MethodPost, "apply", yaml, 3, plan.File, 409, nil)
	reopened, err := Listen(s.path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	state, err := reopened.graphStateLocked()
	if err != nil {
		t.Fatal(err)
	}
	if state.Current.Revision != 4 || len(state.Current.Graphs) != 3 || state.Current.Graphs[2].ID != "new" ||
		state.Current.Graphs[2].Positions["counter"].X != 212 || state.History[0].Revision != 3 ||
		string(state.Current.Graphs[0].Nodes[0].When.Value) != "9007199254740992" {
		t.Fatal("import did not persist definitions, precision, positions, and rollback revision")
	}
	for _, item := range state.Current.Graphs {
		if !item.Paused {
			t.Fatal("import enabled an automatic workflow")
		}
	}
	revision := uint64(4)
	graphCommand(t, reopened, workflowGraphCommand{Operation: "restore", Revision: &revision, RestoreRevision: 3}, 200)
	if restored := reopened.workflowGraphs.Current; restored.Revision != 5 || restored.Graphs[0].Paused || restored.Graphs[1].ID != "remove" {
		t.Fatal("restore did not recover the complete prior definition")
	}
}

func TestWorkflowSetYAMLChecksAccessAndInvalidPayload(t *testing.T) {
	if app.Lite {
		t.Skip("Standard workflow graph")
	}
	s := testEditor(t)
	s.readOnlyCode = "readonly-test-authentication"
	valid := "schema: streambridge-workflows/v1\ngraphs: []\n"
	for _, payload := range []string{
		"schema: streambridge-workflows/v2\ngraphs: []", "schema: streambridge-workflows/v1\ngraphs: null",
		valid + "graphs: []\n", valid + "other: 1\n", valid + "---\ngraphs: []\n",
		strings.Replace(valid, "[]", "&data []", 1), strings.Replace(valid, "[]", "[{id: a, unknown: 1}]", 1),
		strings.Replace(valid, "[]", "[{id: a}, {id: a}]", 1),
	} {
		serveWorkflowSet(t, s, http.MethodPost, "preview", payload, 0, "", 422, nil)
	}
	serveWorkflowSet(t, s, http.MethodPost, "preview", valid+strings.Repeat(" ", workflowSetYAMLLimit), 0, "", 413, nil)
	serveWorkflowSet(t, s, http.MethodGet, "export", "", 0, "", 401, func(r *http.Request) { r.Header.Del("Authorization") })
	serveWorkflowSet(t, s, http.MethodGet, "export", "", 0, "", 403, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+s.readOnlyCode) })
	serveWorkflowSet(t, s, http.MethodPost, "preview", valid, 0, "", 403, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+s.readOnlyCode) })
	serveWorkflowSet(t, s, http.MethodGet, "export", "", 0, "", 403, func(r *http.Request) { r.Header.Set("Origin", "http://outside.invalid") })
	serveWorkflowSet(t, s, http.MethodPost, "preview", valid, 0, "", 403, func(r *http.Request) { r.Header.Set("Origin", "http://outside.invalid") })
	serveWorkflowSet(t, s, http.MethodPost, "preview", valid, 0, "", 403, func(r *http.Request) { r.Header.Set("Content-Type", "application/json") })
	serveWorkflowSet(t, s, http.MethodPost, "preview", valid, 0, "", 400, func(r *http.Request) { r.Header.Del("X-Workflow-Revision") })
	preview := serveWorkflowSet(t, s, http.MethodPost, "preview", valid, 0, "", 200, nil)
	var plan workflowSetPreview
	if err := json.Unmarshal(preview.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.Added)+len(plan.Updated)+len(plan.Removed)+len(plan.Unchanged) != 0 || plan.Added == nil || plan.Total != 0 {
		t.Fatal("empty collection did not produce an empty plan")
	}
	if _, err := os.Stat(s.path + workflowGraphSuffix); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("empty collection preflight wrote a file")
	}
	serveWorkflowSet(t, s, http.MethodPost, "apply", valid, 0, plan.File, 200, nil)
}
