package editor

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"gopkg.in/yaml.v3"

	"streambridge/internal/config"
)

const (
	workflowYAMLLimit    = 64 << 10
	workflowSetYAMLLimit = config.WorkflowSetLimit
	workflowSetSchema    = "streambridge-workflows/v1"
)

var errWorkflowYAML = errors.New("工作流 YAML 格式无效")

func parseWorkflowYAML(text string) (workflowGraphDefinition, error) {
	var graph workflowGraphDefinition
	if err := decodeWorkflowYAML(strings.NewReader(text), workflowYAMLLimit, &graph); err != nil {
		return graph, err
	}
	graph.Paused = true
	return graph, nil
}

func decodeWorkflowYAML(reader io.Reader, limit int, target any) error {
	data, err := readWorkflowYAMLJSON(reader, limit)
	if err != nil || decodeWorkflowPayload(data, target) != nil {
		return errWorkflowYAML
	}
	return nil
}

func readWorkflowYAMLJSON(reader io.Reader, limit int) ([]byte, error) {
	bounded := &io.LimitedReader{R: reader, N: int64(limit + 1)}
	decoder := yaml.NewDecoder(bounded)
	var doc yaml.Node
	if decoder.Decode(&doc) != nil || len(doc.Content) != 1 || decoder.Decode(new(yaml.Node)) != io.EOF || bounded.N == 0 {
		return nil, errWorkflowYAML
	}
	return config.WorkflowYAMLJSON(doc.Content[0], limit)
}

func workflowBlockStyle(node *yaml.Node) {
	if node.Kind == yaml.MappingNode || node.Kind == yaml.SequenceNode {
		node.Style = 0
	}
	if node.ShortTag() == "!!str" && strings.Contains(node.Value, "\n") {
		node.Style = yaml.LiteralStyle
	}
	for _, child := range node.Content {
		workflowBlockStyle(child)
	}
}

func marshalWorkflowYAML(graph workflowGraphDefinition) (string, error) {
	graph.Paused = true
	return encodeWorkflowYAML(graph, workflowYAMLLimit)
}

func encodeWorkflowYAML(value any, limit int) (string, error) {
	data, err := json.Marshal(value)
	var doc yaml.Node
	if err != nil || yaml.Unmarshal(data, &doc) != nil {
		return "", errWorkflowYAML
	}
	workflowBlockStyle(&doc)
	var buf bytes.Buffer
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(2)
	if encoder.Encode(&doc) != nil || encoder.Close() != nil || buf.Len() > limit {
		return "", errWorkflowYAML
	}
	return buf.String(), nil
}

func (s *Server) workflowYAMLPreview(w http.ResponseWriter, command workflowGraphCommand) {
	importing := command.Operation == "import_yaml"
	validInput := importing && command.Graph == nil && command.YAML != "" ||
		!importing && command.Graph != nil && command.YAML == ""
	if !validInput || command.Revision != nil || command.RestoreRevision != 0 ||
		command.ID != "" || command.EventID != "" || command.Payload != nil {
		fail(w, http.StatusBadRequest, "请仅提供一个工作流定义或 YAML 文本")
		return
	}
	graph := command.Graph
	if graph == nil {
		parsed, err := parseWorkflowYAML(command.YAML)
		if err != nil {
			fail(w, http.StatusUnprocessableEntity, "请检查 YAML 字段、格式和 64 KiB 大小限制")
			return
		}
		graph = &parsed
	}
	compiler, err := s.workflowDraftCompiler(graph.Nodes)
	if err != nil {
		fail(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if _, err := compileEditorGraph(compiler, *graph, s.availableScopes()); err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if command.Operation == "import_yaml" {
		respond(w, http.StatusOK, map[string]any{"graph": graph})
		return
	}
	data, err := marshalWorkflowYAML(*graph)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, "工作流无法导出，请检查 64 KiB 大小限制")
		return
	}
	respond(w, http.StatusOK, map[string]string{"yaml": data})
}
