package editor

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"

	"streambridge/internal/config"
)

type configChange struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
}

type configPreview struct {
	Changes []configChange `json:"changes"`
	Restart bool           `json:"restart"`
	Valid   bool           `json:"valid"`
}

func previewConfig(old, next config.Config) configPreview {
	left, _ := json.Marshal(old)
	right, _ := json.Marshal(next)
	var a, b any
	_ = json.Unmarshal(left, &a)
	_ = json.Unmarshal(right, &b)
	valuesA, valuesB := make(map[string]string), make(map[string]string)
	flattenConfig(valuesA, "", a)
	flattenConfig(valuesB, "", b)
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
	restart := !reflect.DeepEqual(old.SIP, next.SIP) || old.RTSPListen != next.RTSPListen || old.HasGB() != next.HasGB() || old.FilterMaxWorkers != next.FilterMaxWorkers || !reflect.DeepEqual(old.MQTT, next.MQTT) || !reflect.DeepEqual(old.Webhook, next.Webhook)
	previousSources := make(map[string]config.Source, len(old.Sources))
	for _, source := range old.Sources {
		previousSources[source.ID] = source
	}
	for _, source := range next.Sources {
		previous, exists := previousSources[source.ID]
		if !exists {
			continue
		}
		if previous.Recording != source.Recording {
			restart = true
			continue
		}
		if previous.Recording.Enabled() {
			previous.Targets, source.Targets = nil, nil
			previous.RTSPOutputs, source.RTSPOutputs = nil, nil
			previous.SRTOutputs, source.SRTOutputs = nil, nil
			if !reflect.DeepEqual(previous, source) {
				restart = true
			}
		}
	}
	return configPreview{Changes: changes, Restart: restart, Valid: true}
}

func flattenConfig(out map[string]string, path string, value any) {
	switch current := value.(type) {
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

func (s *Server) buildPreview(input document) (configPreview, error) {
	old, revision, err := s.read()
	if err != nil {
		return configPreview{}, err
	}
	if revision != input.Revision {
		return configPreview{}, fmt.Errorf("磁盘配置已更改，请重新加载")
	}
	next, err := input.Config.restore(old)
	if err != nil {
		return configPreview{}, err
	}
	return previewConfig(old, next), nil
}
