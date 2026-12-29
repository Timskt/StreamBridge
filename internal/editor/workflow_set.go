package editor

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

type workflowYAMLSet struct {
	Schema string                    `json:"schema"`
	Graphs []workflowGraphDefinition `json:"graphs"`
}

type workflowSetPreview struct {
	Revision  string   `json:"revision"`
	File      string   `json:"file"`
	Total     int      `json:"total"`
	Added     []string `json:"added"`
	Updated   []string `json:"updated"`
	Removed   []string `json:"removed"`
	Unchanged []string `json:"unchanged"`
}

// A collection file contains current graphs only. Read the runtime snapshot
// under the same lock as ordinary graph edits, then encode it outside the lock.
func (s *Server) exportWorkflowSet(w http.ResponseWriter) {
	s.workflowMu.Lock()
	state, err := s.graphStateLocked()
	s.workflowMu.Unlock()
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "工作流定义暂不可用")
		return
	}
	collection := workflowYAMLSet{Schema: workflowSetSchema, Graphs: make([]workflowGraphDefinition, 0, len(state.Current.Graphs))}
	for _, graph := range state.Current.Graphs {
		graph.Paused = true
		collection.Graphs = append(collection.Graphs, graph)
	}
	yaml, err := encodeWorkflowYAML(collection, workflowSetYAMLLimit)
	if err != nil {
		fail(w, http.StatusRequestEntityTooLarge, "工作流集合无法导出，请检查 2 MiB 大小限制")
		return
	}
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=streambridge-workflows.yaml")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(yaml))
}

func workflowSetPlan(current workflowGraphRevision, collection workflowYAMLSet, data []byte) workflowSetPreview {
	preview := workflowSetPreview{
		Revision: strconv.FormatUint(current.Revision, 10), Total: len(collection.Graphs),
		Added: []string{}, Updated: []string{}, Removed: []string{}, Unchanged: []string{},
	}
	digest := sha256.Sum256(data)
	preview.File = hex.EncodeToString(digest[:])
	previous := make(map[string][]byte, len(current.Graphs))
	for _, graph := range current.Graphs {
		previous[graph.ID] = canonicalWorkflowGraph(graph)
	}
	for _, graph := range collection.Graphs {
		before, exists := previous[graph.ID]
		delete(previous, graph.ID)
		if !exists {
			preview.Added = append(preview.Added, graph.ID)
			continue
		}
		if bytes.Equal(before, canonicalWorkflowGraph(graph)) {
			preview.Unchanged = append(preview.Unchanged, graph.ID)
		} else {
			preview.Updated = append(preview.Updated, graph.ID)
		}
	}
	for id := range previous {
		preview.Removed = append(preview.Removed, id)
	}
	sort.Strings(preview.Removed)
	return preview
}

// Definitions contain RawMessage payloads. Normalize object key order without
// converting decimal identifiers through floating point.
func canonicalWorkflowGraph(graph workflowGraphDefinition) []byte {
	data, _ := json.Marshal(graph)
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	_ = decoder.Decode(&value)
	canonical, _ := json.Marshal(value)
	return canonical
}

func (s *Server) importWorkflowSet(w http.ResponseWriter, r *http.Request) {
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if !sameOrigin(r) || err != nil || kind != "application/yaml" {
		fail(w, http.StatusForbidden, "仅允许工作台同源上传 YAML 工作流集合")
		return
	}
	mode := r.URL.Query().Get("set")
	if mode != "preview" && mode != "apply" {
		fail(w, http.StatusBadRequest, "工作流集合操作应为 preview 或 apply")
		return
	}
	revision, err := strconv.ParseUint(r.Header.Get("X-Workflow-Revision"), 10, 64)
	if err != nil {
		fail(w, http.StatusBadRequest, "请提供本实例当前的工作流版本")
		return
	}
	upload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, workflowSetYAMLLimit))
	if err != nil {
		fail(w, http.StatusRequestEntityTooLarge, "工作流集合上传上限为 2 MiB")
		return
	}
	var collection workflowYAMLSet
	if decodeWorkflowYAML(bytes.NewReader(upload), workflowSetYAMLLimit, &collection) != nil ||
		collection.Schema != workflowSetSchema || collection.Graphs == nil {
		fail(w, http.StatusUnprocessableEntity, "请检查工作流集合的 schema、graphs 字段、YAML 格式和 2 MiB 上限")
		return
	}
	for i := range collection.Graphs {
		collection.Graphs[i].Paused = true
	}
	programs, err := compileEditorGraphs(collection.Graphs)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	state, ok := s.workflowRevisionLocked(w, revision)
	if !ok {
		return
	}
	preview := workflowSetPlan(state.Current, collection, upload)
	if mode == "apply" && !strings.EqualFold(r.Header.Get("X-Workflow-File"), preview.File) {
		fail(w, http.StatusConflict, "工作流集合内容已变更，请重新校验后应用")
		return
	}
	next, data, ok := prepareWorkflowRevision(w, state, collection.Graphs, programs, true)
	if !ok {
		return
	}
	if mode == "preview" {
		respond(w, http.StatusOK, preview)
		return
	}
	if s.saveWorkflowRevision(w, next, data, "restore", "") {
		respond(w, http.StatusOK, map[string]string{"revision": strconv.FormatUint(next.Current.Revision, 10)})
	}
}
