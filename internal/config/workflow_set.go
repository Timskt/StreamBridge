package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

const WorkflowSetLimit = 2 << 20

var workflowSetFileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,90}[.]ya?ml$`)

// ValidWorkflowSetFile accepts only a basename within the deployment folder.
func ValidWorkflowSetFile(name string) bool {
	return filepath.IsLocal(name) && workflowSetFileName.MatchString(name)
}

// WorkflowSet retains canonical, immutable JSON for the editor's workflow
// validator. The media configuration does not interpret workflow definitions.
type WorkflowSet struct {
	data string
}

func (w *WorkflowSet) JSON() string {
	if w == nil {
		return ""
	}
	return w.data
}

func (w *WorkflowSet) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return errWorkflowYAML
	}
	data, err := WorkflowYAMLJSON(node, WorkflowSetLimit)
	if err != nil {
		return err
	}
	w.data = string(data)
	return nil
}

func (w WorkflowSet) MarshalYAML() (any, error) {
	var node yaml.Node
	if err := yaml.Unmarshal([]byte(w.data), &node); err != nil || len(node.Content) != 1 {
		return nil, errWorkflowYAML
	}
	workflowYAMLBlockStyle(node.Content[0])
	return node.Content[0], nil
}

func workflowYAMLBlockStyle(node *yaml.Node) {
	node.Style &^= yaml.FlowStyle
	for _, child := range node.Content {
		workflowYAMLBlockStyle(child)
	}
}

func (c *Config) HasWorkflowDeployment() bool {
	return c.WorkflowSetFile != "" || c.WorkflowSet != nil
}

func (c *Config) validateWorkflowDeployment() error {
	if c.WorkflowSet != nil && (c.WorkflowSetFile != "" || c.WorkflowSet.JSON() == "") {
		return fmt.Errorf("workflow_set requires a mapping and cannot be combined with workflow_set_file")
	}
	if c.WorkflowSetFile != "" && !ValidWorkflowSetFile(c.WorkflowSetFile) {
		return fmt.Errorf("workflow_set_file must be a plain YAML filename of at most 96 ASCII characters")
	}
	return nil
}

var errWorkflowYAML = errors.New("工作流 YAML 格式无效")

// WorkflowYAMLJSON preserves JSON number lexemes and rejects constructs that
// cannot round-trip as plain JSON, including aliases and duplicate keys.
func WorkflowYAMLJSON(node *yaml.Node, limit int) ([]byte, error) {
	value, err := workflowYAMLValue(node, 0)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(value)
	if err != nil || len(data) > limit {
		return nil, errWorkflowYAML
	}
	return data, nil
}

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
