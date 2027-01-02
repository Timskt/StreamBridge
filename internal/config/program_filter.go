package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// ProgramVariables are literal, item-local values. They never resolve to
// environment, workflow, device or other programs' data.
type ProgramVariables map[string]string

func (v *ProgramVariables) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return errors.New("program variables require a string map")
	}
	for _, field := range node.Content {
		if field.Kind != yaml.ScalarNode || field.ShortTag() != "!!str" {
			return errors.New("quote non-text program variables as strings")
		}
	}
	return node.Decode((*map[string]string)(v))
}

func validProgramVariableName(name string) bool {
	if len(name) < 1 || len(name) > 32 {
		return false
	}
	for i, r := range name {
		if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || i > 0 && (r == '_' || r >= '0' && r <= '9') {
			continue
		}
		return false
	}
	return true
}

func (item VirtualItem) validateProgramVariables() error {
	if len(item.Variables) == 0 {
		return nil
	}
	if item.Source != "" || item.File == "" || item.Filter == "" || len(item.Variables) > 16 {
		return errors.New("variables require a filtered file and at most 16 entries")
	}
	for name, value := range item.Variables {
		if !validProgramVariableName(name) || len(value) == 0 || len(value) > 256 || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return errors.New("program variables require a 1-32 character identifier and 1-256 bytes of UTF-8 text")
		}
	}
	return nil
}

func (v ProgramVariables) expand(text string, used map[string]bool) (string, error) {
	const prefix = "{{program."
	if !strings.Contains(text, prefix) {
		return text, nil
	}
	var out strings.Builder
	for {
		before, rest, found := strings.Cut(text, prefix)
		if len(before) > 1024-out.Len() {
			return "", errors.New("program text exceeds 1024 bytes after substitution")
		}
		out.WriteString(before)
		if !found {
			return out.String(), nil
		}
		name, after, closed := strings.Cut(rest, "}}")
		value, ok := v[name]
		if !closed || !ok {
			return "", errors.New("missing or malformed {{program.name}} variable")
		}
		used[name] = true
		out.WriteString(value)
		if out.Len() > 1024 {
			return "", errors.New("program text exceeds 1024 bytes after substitution")
		}
		text = after
	}
}

// ProgramFilter resolves just the visual layers and mute policy. The channel
// owns the encoder, frame rate, output dimensions and audio clock. Reject
// unsupported actions instead of discarding layers in a protected template.
func (item VirtualItem) ProgramFilter(template Filter) (Filter, error) {
	if item.Source != "" || item.File == "" || item.Filter == "" || template.ID != item.Filter {
		return Filter{}, errors.New("unknown file program filter")
	}
	if err := item.validateProgramVariables(); err != nil {
		return Filter{}, err
	}
	if template.Appearance != nil || len(template.Scenes) > 0 || len(template.DirectorScenes) > 0 ||
		len(template.OutputMotions) > 0 || template.Motion != nil || template.Enhancement != nil {
		return Filter{}, errors.New("file programs require a permanent layer template without scenes, output motion or enhancement")
	}
	spec := Filter{ID: template.ID, Mute: template.Mute, Layers: slices.Clone(template.Layers)}
	used := make(map[string]bool)
	for i := range spec.Layers {
		layer := &spec.Layers[i]
		if layer.Disabled {
			continue
		}
		if layer.Appearance != nil || layer.Type == "video" || layer.Type == "widget" && !layer.Widget.FixedQR() {
			return Filter{}, fmt.Errorf("file program layer %d cannot use appearance rules, video or dynamic widgets", i+1)
		}
		if layer.Type == "text" && layer.Text != "" {
			value, err := item.Variables.expand(layer.Text, used)
			if err != nil {
				return Filter{}, fmt.Errorf("file program layer %d: %w", i+1, err)
			}
			layer.Text = value
		}
	}
	if len(used) != len(item.Variables) {
		return Filter{}, errors.New("unused program variables")
	}
	return spec, ValidateFilter(spec)
}
