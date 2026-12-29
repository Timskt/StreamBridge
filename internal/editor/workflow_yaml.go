package editor

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	workflowYAMLLimit    = 64 << 10
	workflowSetYAMLLimit = 2 * workflowGraphDiskLimit
	workflowSetSchema    = "streambridge-workflows/v1"
)

var errWorkflowYAML = errors.New("工作流 YAML 格式无效")

// Keep the JSON number lexeme intact, including identifiers larger than 2^53.
// Resolve neither aliases nor custom tags. Every map key must be unique.
func workflowYAMLValue(node *yaml.Node, depth int) (any, error) {
	if depth > 24 || node.Anchor != "" || node.Style&yaml.TaggedStyle != 0 {
		return nil, errWorkflowYAML
	}
	switch node.Kind {
	case yaml.MappingNode:
		fields := make(map[string]any, len(node.Content)/2)
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			if key.Kind != yaml.ScalarNode || key.ShortTag() != "!!str" || key.Anchor != "" || key.Style&yaml.TaggedStyle != 0 {
				return nil, errWorkflowYAML
			}
			if _, exists := fields[key.Value]; exists {
				return nil, errWorkflowYAML
			}
			v, err := workflowYAMLValue(node.Content[i+1], depth+1)
			if err != nil {
				return nil, err
			}
			fields[key.Value] = v
		}
		return fields, nil
	case yaml.SequenceNode:
		values := make([]any, len(node.Content))
		for i, child := range node.Content {
			value, err := workflowYAMLValue(child, depth+1)
			if err != nil {
				return nil, err
			}
			values[i] = value
		}
		return values, nil
	case yaml.ScalarNode:
		switch node.ShortTag() {
		case "!!str", "!!timestamp":
			return node.Value, nil
		case "!!bool":
			return strings.EqualFold(node.Value, "true"), nil
		case "!!null":
			return nil, nil
		case "!!int", "!!float":
			return json.Number(node.Value), nil
		}
	}
	return nil, errWorkflowYAML
}

func parseWorkflowYAML(text string) (workflowGraphDefinition, error) {
	var graph workflowGraphDefinition
	if err := decodeWorkflowYAML(strings.NewReader(text), workflowYAMLLimit, &graph); err != nil {
		return graph, err
	}
	graph.Paused = true
	return graph, nil
}

func decodeWorkflowYAML(reader io.Reader, limit int, target any) error {
	bounded := &io.LimitedReader{R: reader, N: int64(limit + 1)}
	decoder := yaml.NewDecoder(bounded)
	var doc yaml.Node
	if decoder.Decode(&doc) != nil || len(doc.Content) != 1 || decoder.Decode(new(yaml.Node)) != io.EOF || bounded.N == 0 {
		return errWorkflowYAML
	}
	value, err := workflowYAMLValue(doc.Content[0], 0)
	if err != nil {
		return err
	}
	data, err := json.Marshal(value)
	if err != nil || len(data) > limit || decodeWorkflowPayload(data, target) != nil {
		return errWorkflowYAML
	}
	return nil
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

func workflowYAMLPreview(w http.ResponseWriter, command workflowGraphCommand) {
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
	if _, err := compileEditorGraphs([]workflowGraphDefinition{*graph}); err != nil {
		fail(w, http.StatusUnprocessableEntity, "工作流校验失败，请检查触发条件、步骤及连线")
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
