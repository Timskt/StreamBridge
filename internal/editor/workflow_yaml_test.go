package editor

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"

	"streambridge/internal/app"
)

const workflowYAMLExample = `id: monitor
name: "温度看板"
paused: false
entry: check
positions:
  check: {x: 0, y: 12}
  counter: {x: 212, y: 4096}
nodes:
  - id: check
    when: {operator: eq, path: /sensor, value: 9007199254740993}
    next: counter
  - id: counter
    action: set_variable
    payload:
      key: readout
      type: number
      value: 9007199254740995
      ttl_seconds: 20
`

func TestWorkflowYAMLPreview(t *testing.T) {
	s := testEditor(t)
	command := workflowGraphCommand{Operation: "import_yaml", YAML: workflowYAMLExample}
	if app.Lite {
		graphCommand(t, s, command, http.StatusNotImplemented)
		return
	}
	decoded := graphCommand(t, s, command, 200)
	var result workflowGraphCommand
	if err := json.Unmarshal(decoded.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	graph := result.Graph
	if graph == nil || !graph.Paused || graph.Name != "温度看板" || len(graph.Nodes) != 2 || string(graph.Nodes[0].When.Value) != "9007199254740993" || !strings.Contains(string(graph.Nodes[1].Payload), "9007199254740995") {
		t.Fatal("YAML import lost state or rounded a value")
	}
	if len(graph.Positions) != 2 || graph.Positions["check"] != (workflowNodePosition{X: 0, Y: 12}) || graph.Positions["counter"] != (workflowNodePosition{X: 212, Y: 4096}) {
		t.Fatal("YAML import lost canvas positions")
	}
	graph.Paused = false
	exported := graphCommand(t, s, workflowGraphCommand{Operation: "export_yaml", Graph: graph}, 200)
	var file workflowGraphCommand
	if err := json.Unmarshal(exported.Body.Bytes(), &file); err != nil {
		t.Fatal(err)
	}
	file.Operation = "import_yaml"
	if roundtrip := graphCommand(t, s, file, 200); roundtrip.Body.String() != decoded.Body.String() {
		t.Fatal("YAML round trip changed the graph")
	}
	if _, err := os.Stat(s.path + workflowGraphSuffix); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preview wrote workflow state")
	}
	for _, invalid := range []string{
		workflowYAMLExample + "id: duplicate\n", workflowYAMLExample + "unknown: item\n", workflowYAMLExample + "---\n{}\n",
		strings.Replace(workflowYAMLExample, "monitor", "&id monitor", 1), strings.Replace(workflowYAMLExample, "monitor", "!!str monitor", 1),
		strings.Replace(workflowYAMLExample, "monitor", "*missing", 1), strings.Replace(workflowYAMLExample, "counter", "check", 1),
		strings.Replace(workflowYAMLExample, "9007199254740993", ".nan", 1), strings.Repeat(" ", workflowYAMLLimit) + workflowYAMLExample,
		strings.Replace(workflowYAMLExample, "  counter:", "  unknown:", 1),
		strings.Replace(workflowYAMLExample, "y: 4096", "y: 4097", 1),
		strings.Replace(workflowYAMLExample, "x: 0", "x: -1", 1),
		strings.Replace(workflowYAMLExample, "x: 0", "x: 0.5", 1),
		strings.Repeat("[", 26) + "0" + strings.Repeat("]", 26),
	} {
		graphCommand(t, s, workflowGraphCommand{Operation: "import_yaml", YAML: invalid}, 422)
	}
	rev := uint64(0)
	for _, invalid := range []workflowGraphCommand{
		{Operation: "import_yaml"}, {Operation: "export_yaml"}, {Operation: "import_yaml", Graph: graph, YAML: file.YAML},
		{Operation: "save", Graph: graph, YAML: file.YAML, Revision: &rev}, {Operation: "import_yaml", YAML: file.YAML, Revision: &rev},
		{Operation: "export_yaml", Graph: graph, ID: graph.ID},
	} {
		graphCommand(t, s, invalid, 400)
	}
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: graph, Revision: &rev}, 200)
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: graph, Revision: &rev}, 409)
}
