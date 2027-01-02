package editor

import (
	"encoding/json"
	"fmt"
	"sort"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

type configChange struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
}

type configPreview struct {
	RequiresStandard bool           `json:"requires_standard,omitempty"`
	Changes          []configChange `json:"changes"`
	Restart          bool           `json:"restart"`
	Valid            bool           `json:"valid"`
}

func previewConfig(old, next config.Config) configPreview {
	old, next = old.WithDefaults(), next.WithDefaults()
	left, _ := json.Marshal(old)
	right, _ := json.Marshal(next)
	var a, b any
	_ = json.Unmarshal(left, &a)
	_ = json.Unmarshal(right, &b)
	valuesA, valuesB := make(map[string]string), make(map[string]string)
	flattenConfig(valuesA, "", a)
	flattenConfig(valuesB, "", b)
	// Compare canonically while reporting only the top-level path. DAG keys
	// can be business data and JSON floats could round large identifiers.
	if old.WorkflowSet != nil {
		valuesA["workflow_set"] = old.WorkflowSet.JSON()
	}
	if next.WorkflowSet != nil {
		valuesB["workflow_set"] = next.WorkflowSet.JSON()
	}
	keys := make(map[string]struct{}, len(valuesA)+len(valuesB))
	for key := range valuesA {
		keys[key] = struct{}{}
	}
	for key := range valuesB {
		keys[key] = struct{}{}
	}
	paths := make([]string, 0, len(keys))
	for key := range keys {
		paths = append(paths, key)
	}
	sort.Strings(paths)
	changes := make([]configChange, 0)
	for _, path := range paths {
		oldValue, oldOK := valuesA[path]
		newValue, newOK := valuesB[path]
		if oldOK && newOK && oldValue == newValue {
			continue
		}
		kind := "changed"
		if !oldOK {
			kind = "added"
		}
		if !newOK {
			kind = "removed"
		}
		changes = append(changes, configChange{Path: path, Kind: kind})
	}
	restart := app.RequiresRestart(&old, &next)
	return configPreview{Changes: changes, Restart: restart, Valid: true, RequiresStandard: requiresStandard(&next)}
}

func flattenConfig(out map[string]string, path string, value any) {
	switch current := value.(type) {
	case nil:
		// YAML empty lists and omitted optional sections have the same
		// meaning. Only report concrete fields added or removed.
		return
	case map[string]any:
		keys := make([]string, 0, len(current))
		for key := range current {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			next := key
			if path != "" {
				next = path + "." + key
			}
			flattenConfig(out, next, current[key])
		}
	case []any:
		for i, item := range current {
			flattenConfig(out, fmt.Sprintf("%s[%d]", path, i), item)
		}
	default:
		data, _ := json.Marshal(current)
		out[path] = string(data)
	}
}
