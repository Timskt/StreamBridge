//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

const inlineWorkflowGateway = `rtsp_listen: 127.0.0.1:8554
sources:
  - id: inline-local
    url: rtsp://127.0.0.1:1/idle
    on_demand: true
    rtsp_outputs:
      - path: /inline
        username: ${LOCAL_USER}
        password: ${LOCAL_PASSWORD}
`

func inlineWorkflowConfig(collection string) []byte {
	return []byte(inlineWorkflowGateway + "workflow_set:\n  " + strings.ReplaceAll(strings.TrimSpace(collection), "\n", "\n  ") + "\n")
}

func readInlineWorkflowState(t *testing.T, s *Server) (workflowGraphRevision, workflowDeploymentStatus) {
	t.Helper()
	req := workflowRequest(s, http.MethodGet, "")
	req.URL.Path = "/api/workflow/graphs"
	result := httptest.NewRecorder()
	s.ServeHTTP(result, req)
	var response struct {
		Current    workflowGraphRevision
		Deployment workflowDeploymentStatus
	}
	if result.Code != http.StatusOK || json.Unmarshal(result.Body.Bytes(), &response) != nil || strings.Contains(result.Body.String(), "digest") {
		t.Fatalf("invalid workflow state response: HTTP %d", result.Code)
	}
	return response.Current, response.Deployment
}

func TestWorkflowInlinePreservesGatewayReferencesAndGraphRevision(t *testing.T) {
	s := testEditor(t)
	raw := inlineWorkflowConfig(workflowDeploymentYAML("monitor"))
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.ParseTemplate(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateWorkflowDeployment(s.path, &cfg); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureWorkflowDeployment(&cfg, false); err != nil {
		t.Fatal(err)
	}
	revision, deployment := readInlineWorkflowState(t, s)
	if revision.Revision != 1 || len(revision.Graphs) != 1 || !deployment.Inline || deployment.ImportedRevision != 1 || deployment.Rejected {
		t.Fatalf("invalid initial inline state: revision %d, %+v", revision.Revision, deployment)
	}
	if node := revision.Graphs[0].Nodes[0]; string(node.When.Value) != "9007199254740993" || revision.Graphs[0].Paused {
		t.Fatal("inline YAML rounded the condition or lost its enabled state")
	}
	previous := uint64(1)
	graphCommand(t, s, workflowGraphCommand{Operation: "pause", Revision: &previous, ID: "monitor"}, http.StatusOK)
	doc := current(t, s)
	if !doc.Config.WorkflowSetInline {
		t.Fatal("configuration did not disclose its inline source type")
	}
	for name, input := range map[string]*document{"config": nil, "export": &doc} {
		result := api(t, s, name, input, http.StatusOK)
		if bytes.Contains(result, []byte("9007199254740993")) || bytes.Contains(result, []byte("workflow_set:")) {
			t.Fatalf("%s returned the embedded workflow definition", name)
		}
	}
	api(t, s, "save", &doc, http.StatusOK)
	written, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(written, []byte("${LOCAL_USER}")) || !bytes.Contains(written, []byte("${LOCAL_PASSWORD}")) {
		t.Fatal("saving an unrelated change lost environment references")
	}
	if !bytes.Contains(written, []byte("workflow_set:\n")) {
		t.Fatal("web save flattened the workflow to a single line")
	}
	readback, err := config.ParseTemplate(written)
	if err != nil || readback.WorkflowSet.JSON() != cfg.WorkflowSet.JSON() {
		t.Fatal("web save changed the embedded canonical declaration", err)
	}
	restarted, err := Listen(s.path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if err := restarted.ConfigureWorkflowDeployment(&readback, false); err != nil {
		t.Fatal(err)
	}
	revision, deployment = readInlineWorkflowState(t, restarted)
	if revision.Revision != 2 || deployment.ImportedRevision != 1 || len(revision.Graphs) != 1 || !revision.Graphs[0].Paused {
		t.Fatal("same inline declaration erased the web revision during restart")
	}
	if err := restarted.applyInlineWorkflowDeployment(nil); err != nil {
		t.Fatal(err)
	}
	revision, deployment = readInlineWorkflowState(t, restarted)
	if revision.Revision != 2 || deployment.Inline {
		t.Fatal("removing the declaration changed the working graph")
	}
	empty, err := config.ParseTemplate(inlineWorkflowConfig("schema: streambridge-workflows/v1\ngraphs: []"))
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.applyInlineWorkflowDeployment(empty.WorkflowSet); err != nil {
		t.Fatal(err)
	}
	revision, deployment = readInlineWorkflowState(t, restarted)
	if revision.Revision != 3 || len(revision.Graphs) != 0 || deployment.ImportedRevision != 3 {
		t.Fatal("explicit empty deployment did not clear current graphs")
	}
}

func TestWorkflowInlineRejectsInvalidDefinition(t *testing.T) {
	s := testEditor(t)
	valid := workflowDeploymentYAML("monitor")
	for _, tc := range []struct{ name, collection string }{
		{"schema", strings.Replace(valid, "workflows/v1", "workflows/v2", 1)},
		{"unknown", valid + "unrecognized: true\n"},
		{"dangling edge", strings.Replace(valid, "next: counter", "next: missing", 1)},
		{"credential text", strings.Replace(valid, "温度看板", "authorization: example-value", 1)},
		{"anchor", strings.Replace(valid, "id: monitor", "id: &m monitor", 1)},
		{"duplicate", valid + "graphs: []\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.ParseTemplate(inlineWorkflowConfig(tc.collection))
			if err == nil && ValidateWorkflowDeployment(s.path, &cfg) == nil {
				t.Fatal("accepted invalid inline deployment")
			}
		})
	}
	both, err := config.ParseTemplate(append(inlineWorkflowConfig(valid), []byte("workflow_set_file: production.yaml\n")...))
	if err != nil {
		t.Fatal(err)
	}
	if both.ValidateTemplate() == nil || ValidateWorkflowDeployment(s.path, &both) == nil {
		t.Fatal("accepted concurrent file and inline declarations")
	}
	if _, err := os.Stat(s.path + workflowGraphSuffix); !os.IsNotExist(err) {
		t.Fatal("validation modified workflow persistence", err)
	}
}

func TestWorkflowInlineConversionRequiresRestartForFileSource(t *testing.T) {
	inline, err := config.ParseTemplate(inlineWorkflowConfig(workflowDeploymentYAML("monitor")))
	if err != nil {
		t.Fatal(err)
	}
	empty, err := config.ParseTemplate([]byte(inlineWorkflowGateway))
	if err != nil {
		t.Fatal(err)
	}
	file := empty
	file.WorkflowSetFile = workflowDeploymentName
	for _, transition := range []struct {
		from, to config.Config
		restart  bool
	}{
		{empty, inline, false}, {inline, empty, false}, {file, inline, true}, {inline, file, true},
	} {
		if got := app.RequiresRestart(&transition.from, &transition.to); got != transition.restart {
			t.Fatalf("file source %q -> %q: restart = %v", transition.from.WorkflowSetFile, transition.to.WorkflowSetFile, got)
		}
	}
	if diff := previewConfig(empty, inline); len(diff.Changes) != 1 || diff.Changes[0] != (configChange{Path: "workflow_set", Kind: "added"}) {
		t.Fatal("diff returned fields inside the workflow or missed the declaration")
	}
}
